package checker

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

const maxProbeConcurrency = 128

// NetworkOptions controls SSRF protection and credential redaction for HTTP calls.
type NetworkOptions struct {
	AllowPrivate bool
	ShowSecrets  bool
}

// ProbeResult captures live HTTP availability for one channel URL.
type ProbeResult struct {
	Name        string `json:"name"`
	URL         string `json:"url"`
	OK          bool   `json:"ok"`
	StatusCode  int    `json:"status_code,omitempty"`
	ContentType string `json:"content_type,omitempty"`
	TTFBMs      int64  `json:"ttfb_ms"`
	Error       string `json:"error,omitempty"`
}

// ProbeReport aggregates stream availability checks.
type ProbeReport struct {
	Probed  int           `json:"probed"`
	Online  int           `json:"online"`
	Offline int           `json:"offline"`
	Failed  []ProbeResult `json:"failed,omitempty"`
}

// OpenSource opens either a local file path or an http(s):// URL with SSRF protection enabled.
func OpenSource(ctx context.Context, source string, timeout time.Duration, insecure bool, userAgent string) (io.ReadCloser, error) {
	return OpenSourceWithOptions(ctx, source, timeout, insecure, userAgent, NetworkOptions{})
}

// OpenSourceWithOptions opens a local file path or an http(s):// URL with explicit network policy.
func OpenSourceWithOptions(ctx context.Context, source string, timeout time.Duration, insecure bool, userAgent string, opts NetworkOptions) (io.ReadCloser, error) {
	if isHTTPStreamURL(source) {
		if timeout <= 0 {
			timeout = 60 * time.Second
		}
		transport := newSafeTransport(timeout, insecure, 4, opts.AllowPrivate)
		client := &http.Client{
			Timeout:   timeout,
			Transport: transport,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 10 {
					return errors.New("stopped after 10 redirects")
				}
				return validateTargetScheme(req.URL)
			},
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
		if err != nil {
			transport.CloseIdleConnections()
			return nil, err
		}
		if userAgent != "" {
			req.Header.Set("User-Agent", userAgent)
		}
		resp, err := client.Do(req)
		if err != nil {
			transport.CloseIdleConnections()
			return nil, fmt.Errorf("fetch %s: %w", safeURL(source, opts.ShowSecrets), sanitizeErr(err, source, opts.ShowSecrets))
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			transport.CloseIdleConnections()
			return nil, fmt.Errorf("fetch %s: HTTP %d", safeURL(source, opts.ShowSecrets), resp.StatusCode)
		}
		return &transportClosingReadCloser{
			ReadCloser: resp.Body,
			transport:  transport,
		}, nil
	}
	return os.Open(source)
}

type transportClosingReadCloser struct {
	io.ReadCloser
	transport *http.Transport
}

func (t *transportClosingReadCloser) Close() error {
	err := t.ReadCloser.Close()
	t.transport.CloseIdleConnections()
	return err
}

// ProbeChannels tests HTTP reachability of channels concurrently with default SSRF protection.
func ProbeChannels(ctx context.Context, channels []Channel, concurrency int, timeout time.Duration, insecure bool, userAgent string, limit int) ProbeReport {
	return ProbeChannelsWithOptions(ctx, channels, concurrency, timeout, insecure, userAgent, limit, NetworkOptions{})
}

// ProbeChannelsWithOptions tests HTTP reachability of channels concurrently with explicit network policy.
func ProbeChannelsWithOptions(ctx context.Context, channels []Channel, concurrency int, timeout time.Duration, insecure bool, userAgent string, limit int, opts NetworkOptions) ProbeReport {
	if concurrency <= 0 {
		concurrency = 16
	}
	if concurrency > maxProbeConcurrency {
		concurrency = maxProbeConcurrency
	}
	if timeout <= 0 {
		timeout = 8 * time.Second
	}
	if userAgent == "" {
		userAgent = "m3u-epg-checker/1.0"
	}

	// Filter HTTP(S) channels BEFORE applying --probe-limit so leading UDP/RTMP entries do not consume the budget.
	targets := make([]Channel, 0, len(channels))
	for _, ch := range channels {
		if !isHTTPStreamURL(ch.URL) {
			continue
		}
		targets = append(targets, ch)
		if limit > 0 && len(targets) >= limit {
			break
		}
	}
	if len(targets) == 0 {
		return ProbeReport{}
	}
	if concurrency > len(targets) {
		concurrency = len(targets)
	}

	transport := newSafeTransport(timeout, insecure, concurrency, opts.AllowPrivate)
	defer transport.CloseIdleConnections()

	client := &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			return validateTargetScheme(req.URL)
		},
	}

	jobs := make(chan Channel)
	bufCap := concurrency * 2
	if bufCap > len(targets) {
		bufCap = len(targets)
	}
	results := make(chan ProbeResult, bufCap)

	var wg sync.WaitGroup
	for w := 0; w < concurrency; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, 2048)
			for ch := range jobs {
				results <- probeOne(ctx, client, ch, userAgent, buf, opts.ShowSecrets)
			}
		}()
	}

	go func() {
	dispatch:
		for _, ch := range targets {
			select {
			case <-ctx.Done():
				break dispatch
			case jobs <- ch:
			}
		}
		close(jobs)
		wg.Wait()
		close(results)
	}()

	rep := ProbeReport{}
	for r := range results {
		rep.Probed++
		if r.OK {
			rep.Online++
		} else {
			rep.Offline++
			rep.Failed = append(rep.Failed, r)
		}
	}
	return rep
}

func probeOne(ctx context.Context, client *http.Client, ch Channel, userAgent string, buf []byte, showSecrets bool) ProbeResult {
	start := time.Now()
	display := safeURL(ch.URL, showSecrets)
	res := ProbeResult{Name: ch.Name, URL: display}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ch.URL, nil)
	if err != nil {
		res.Error = sanitizeErr(err, ch.URL, showSecrets).Error()
		return res
	}
	req.Header.Set("User-Agent", userAgent)

	resp, err := client.Do(req)
	if err != nil {
		res.Error = sanitizeErr(err, ch.URL, showSecrets).Error()
		res.TTFBMs = time.Since(start).Milliseconds()
		return res
	}
	defer resp.Body.Close()

	res.TTFBMs = time.Since(start).Milliseconds()
	res.StatusCode = resp.StatusCode
	res.ContentType = resp.Header.Get("Content-Type")

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		res.Error = fmt.Sprintf("HTTP %d", resp.StatusCode)
		return res
	}

	// Read at least 1 byte of payload; empty 200/204 responses or HTML error pages are NOT healthy streams.
	n, readErr := readAtLeastOne(resp.Body, buf)
	if n == 0 {
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			res.Error = sanitizeErr(readErr, ch.URL, showSecrets).Error()
		} else {
			res.Error = "empty response body"
		}
		return res
	}

	if looksLikeHTML(res.ContentType, buf[:n]) {
		res.Error = "unexpected HTML response"
		return res
	}

	res.OK = true
	return res
}

func readAtLeastOne(r io.Reader, buf []byte) (int, error) {
	for i := 0; i < 4; i++ {
		n, err := r.Read(buf)
		if n > 0 || err != nil {
			return n, err
		}
	}
	return 0, nil
}

func looksLikeHTML(contentType string, sample []byte) bool {
	ct := strings.ToLower(contentType)
	if strings.Contains(ct, "text/html") {
		return true
	}
	trimmed := bytes.TrimSpace(sample)
	if len(trimmed) > 64 {
		trimmed = trimmed[:64]
	}
	lower := strings.ToLower(string(trimmed))
	return strings.HasPrefix(lower, "<!doctype html") || strings.HasPrefix(lower, "<html")
}

func newSafeTransport(timeout time.Duration, insecure bool, concurrency int, allowPrivate bool) *http.Transport {
	dialer := &net.Dialer{
		Timeout:   timeout,
		KeepAlive: 30 * time.Second,
	}

	dialCtx := dialer.DialContext
	if !allowPrivate {
		dialCtx = func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, err
			}
			if len(ips) == 0 {
				return nil, fmt.Errorf("no IP addresses resolved for %s", host)
			}
			for _, ipAddr := range ips {
				if isBlockedIP(ipAddr.IP) {
					return nil, fmt.Errorf("blocked private/internal address %s (pass --allow-private to override)", ipAddr.IP.String())
				}
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].IP.String(), port))
		}
	}

	return &http.Transport{
		DialContext:           dialCtx,
		TLSClientConfig:       &tls.Config{InsecureSkipVerify: insecure}, //nolint:gosec
		TLSHandshakeTimeout:   timeout,
		ResponseHeaderTimeout: timeout,
		IdleConnTimeout:       30 * time.Second,
		MaxIdleConns:          concurrency,
		MaxIdleConnsPerHost:   concurrency,
		MaxConnsPerHost:       concurrency,
		DisableCompression:    true,
	}
}

func validateTargetScheme(u *url.URL) error {
	if u == nil {
		return errors.New("empty redirect URL")
	}
	s := strings.ToLower(u.Scheme)
	if s != "http" && s != "https" {
		return fmt.Errorf("blocked unsupported redirect scheme %q", u.Scheme)
	}
	return nil
}

func isBlockedIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return true
	}
	// Block RFC 6598 CGNAT (100.64.0.0/10) and IPv4 benchmark/reserved ranges.
	cgnat := netip.MustParsePrefix("100.64.0.0/10")
	if addr.Is4() && cgnat.Contains(addr) {
		return true
	}
	return false
}

func safeURL(raw string, showSecrets bool) string {
	if showSecrets {
		return raw
	}
	return RedactURL(raw)
}

func sanitizeErr(err error, rawURL string, showSecrets bool) error {
	if err == nil || showSecrets || rawURL == "" {
		return err
	}
	redacted := RedactURL(rawURL)
	if redacted == rawURL {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), rawURL, redacted))
}
