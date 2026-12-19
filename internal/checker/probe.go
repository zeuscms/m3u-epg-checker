package checker

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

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

// OpenSource opens either a local file path or an http(s):// URL.
func OpenSource(ctx context.Context, source string, timeout time.Duration, insecure bool, userAgent string) (io.ReadCloser, error) {
	if strings.HasPrefix(source, "http://") || strings.HasPrefix(source, "https://") {
		client := &http.Client{
			Timeout: timeout,
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{InsecureSkipVerify: insecure}, //nolint:gosec
			},
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
		if err != nil {
			return nil, err
		}
		if userAgent != "" {
			req.Header.Set("User-Agent", userAgent)
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return nil, fmt.Errorf("fetch %s: HTTP %d", source, resp.StatusCode)
		}
		return resp.Body, nil
	}
	return os.Open(source)
}

// ProbeChannels tests HTTP reachability of channels concurrently (reading only a small initial slice).
func ProbeChannels(ctx context.Context, channels []Channel, concurrency int, timeout time.Duration, insecure bool, userAgent string, limit int) ProbeReport {
	if concurrency <= 0 {
		concurrency = 16
	}
	if timeout <= 0 {
		timeout = 8 * time.Second
	}
	if userAgent == "" {
		userAgent = "m3u-epg-checker/1.0"
	}

	target := channels
	if limit > 0 && limit < len(target) {
		target = target[:limit]
	}

	client := &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			TLSClientConfig:     &tls.Config{InsecureSkipVerify: insecure}, //nolint:gosec
			MaxIdleConns:        concurrency,
			MaxIdleConnsPerHost: concurrency,
			DisableCompression:  true,
		},
	}

	jobs := make(chan Channel)
	results := make(chan ProbeResult, len(target))

	var wg sync.WaitGroup
	for w := 0; w < concurrency; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, 2048)
			for ch := range jobs {
				results <- probeOne(ctx, client, ch, userAgent, buf)
			}
		}()
	}

	go func() {
		for _, ch := range target {
			if !strings.HasPrefix(ch.URL, "http://") && !strings.HasPrefix(ch.URL, "https://") {
				continue
			}
			select {
			case <-ctx.Done():
				break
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

func probeOne(ctx context.Context, client *http.Client, ch Channel, userAgent string, buf []byte) ProbeResult {
	start := time.Now()
	res := ProbeResult{Name: ch.Name, URL: ch.URL}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ch.URL, nil)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	req.Header.Set("User-Agent", userAgent)

	resp, err := client.Do(req)
	if err != nil {
		res.Error = err.Error()
		res.TTFBMs = time.Since(start).Milliseconds()
		return res
	}
	defer resp.Body.Close()

	res.StatusCode = resp.StatusCode
	res.ContentType = resp.Header.Get("Content-Type")
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		n, readErr := resp.Body.Read(buf)
		res.TTFBMs = time.Since(start).Milliseconds()
		if n > 0 || readErr == nil || readErr == io.EOF {
			res.OK = true
			return res
		}
		res.Error = readErr.Error()
		return res
	}

	res.TTFBMs = time.Since(start).Milliseconds()
	res.Error = fmt.Sprintf("HTTP %d", resp.StatusCode)
	return res
}
