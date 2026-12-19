package checker

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
)

const DefaultMaxM3UBytes int64 = 64 * 1024 * 1024

var errInputTooLarge = errors.New("input exceeds maximum allowed size")

// M3UOptions configures M3U parsing limits and output redaction.
type M3UOptions struct {
	MaxBytes    int64
	ShowSecrets bool
}

// Channel represents one entry parsed from an M3U / m3u_plus playlist.
type Channel struct {
	Line       int               `json:"line"`
	Name       string            `json:"name"`
	URL        string            `json:"url"`
	TvgID      string            `json:"tvg_id,omitempty"`
	TvgName    string            `json:"tvg_name,omitempty"`
	TvgLogo    string            `json:"tvg_logo,omitempty"`
	GroupTitle string            `json:"group_title,omitempty"`
	Attrs      map[string]string `json:"-"`
}

// M3UReport summarizes M3U playlist quality and structural findings.
type M3UReport struct {
	HasHeader         bool      `json:"has_header"`
	TotalChannels     int       `json:"total_channels"`
	Groups            int       `json:"groups"`
	MissingTvgID      int       `json:"missing_tvg_id"`
	MissingGroupTitle int       `json:"missing_group_title"`
	DuplicateURLs     []string  `json:"duplicate_urls,omitempty"`
	DuplicateTvgIDs   []string  `json:"duplicate_tvg_ids,omitempty"`
	InvalidURLs       []string  `json:"invalid_urls,omitempty"`
	StructuralErrors  []string  `json:"structural_errors,omitempty"`
	Warnings          []string  `json:"warnings,omitempty"`
	Channels          []Channel `json:"-"`
}

var attrPattern = regexp.MustCompile(`([a-zA-Z0-9_-]+)="([^"]*)"`)

// ParseM3U parses an M3U / m3u_plus stream with safe default limits and URL redaction.
func ParseM3U(r io.Reader) (M3UReport, error) {
	return ParseM3UWithOptions(r, M3UOptions{})
}

// ParseM3UWithOptions parses an M3U / m3u_plus stream with explicit size limits and redaction settings.
func ParseM3UWithOptions(r io.Reader, opts M3UOptions) (M3UReport, error) {
	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxM3UBytes
	}

	limited := &strictLimitReader{r: r, limit: maxBytes}
	rep := M3UReport{}
	scanner := bufio.NewScanner(limited)
	// Allow long playlist lines (e.g. long signed URLs or base64 tokens).
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	var pending *Channel
	lineNo := 0
	firstNonEmptySeen := false
	urlSeen := map[string]bool{}
	dupURL := map[string]bool{}
	tvgSeen := map[string]bool{}
	dupTvg := map[string]bool{}
	groups := map[string]bool{}

	displayURL := func(raw string) string {
		if opts.ShowSecrets {
			return raw
		}
		return RedactURL(raw)
	}

	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(strings.TrimPrefix(scanner.Text(), "\xef\xbb\xbf"))
		if line == "" {
			continue
		}

		if !firstNonEmptySeen {
			firstNonEmptySeen = true
			if isValidEXTM3UHeader(line) {
				rep.HasHeader = true
				continue
			}
			rep.StructuralErrors = append(rep.StructuralErrors, fmt.Sprintf("line %d: expected #EXTM3U header on first non-empty line", lineNo))
		}

		if strings.HasPrefix(line, "#EXTINF:") {
			if pending != nil {
				msg := fmt.Sprintf("line %d: #EXTINF without stream URL", pending.Line)
				rep.StructuralErrors = append(rep.StructuralErrors, msg)
				rep.Warnings = append(rep.Warnings, msg)
			}
			ch, parseWarnings := parseExtInf(line, lineNo)
			for _, w := range parseWarnings {
				rep.StructuralErrors = append(rep.StructuralErrors, w)
				rep.Warnings = append(rep.Warnings, w)
			}
			pending = &ch
			continue
		}

		if strings.HasPrefix(line, "#") {
			continue
		}

		ch := Channel{Line: lineNo, URL: line}
		if pending != nil {
			ch = *pending
			ch.URL = line
			pending = nil
		} else {
			msg := fmt.Sprintf("line %d: stream URL without preceding #EXTINF", lineNo)
			rep.StructuralErrors = append(rep.StructuralErrors, msg)
			rep.Warnings = append(rep.Warnings, msg)
		}

		if !isValidStreamURL(ch.URL) {
			rep.InvalidURLs = append(rep.InvalidURLs, fmt.Sprintf("line %d: %s", lineNo, displayURL(ch.URL)))
		}

		if urlSeen[ch.URL] {
			if !dupURL[ch.URL] {
				dupURL[ch.URL] = true
				rep.DuplicateURLs = append(rep.DuplicateURLs, displayURL(ch.URL))
			}
		} else {
			urlSeen[ch.URL] = true
		}

		if ch.TvgID == "" {
			rep.MissingTvgID++
		} else {
			key := strings.ToLower(ch.TvgID)
			if tvgSeen[key] {
				if !dupTvg[key] {
					dupTvg[key] = true
					rep.DuplicateTvgIDs = append(rep.DuplicateTvgIDs, ch.TvgID)
				}
			} else {
				tvgSeen[key] = true
			}
		}

		if ch.GroupTitle == "" {
			rep.MissingGroupTitle++
		} else {
			groups[ch.GroupTitle] = true
		}

		rep.Channels = append(rep.Channels, ch)
	}

	if err := scanner.Err(); err != nil {
		return rep, err
	}

	if pending != nil {
		msg := fmt.Sprintf("line %d: trailing #EXTINF without stream URL", pending.Line)
		rep.StructuralErrors = append(rep.StructuralErrors, msg)
		rep.Warnings = append(rep.Warnings, msg)
	}
	if !rep.HasHeader && len(rep.StructuralErrors) == 0 {
		msg := "missing #EXTM3U header on first line"
		rep.StructuralErrors = append(rep.StructuralErrors, msg)
		rep.Warnings = append(rep.Warnings, msg)
	}

	rep.TotalChannels = len(rep.Channels)
	rep.Groups = len(groups)
	if rep.TotalChannels == 0 {
		rep.StructuralErrors = append(rep.StructuralErrors, "playlist contains zero channels")
	}
	return rep, nil
}

func isValidEXTM3UHeader(line string) bool {
	if line == "#EXTM3U" {
		return true
	}
	if strings.HasPrefix(line, "#EXTM3U") && len(line) > len("#EXTM3U") {
		next := line[len("#EXTM3U")]
		return next == ' ' || next == '\t'
	}
	return false
}

func parseExtInf(line string, lineNo int) (Channel, []string) {
	ch := Channel{
		Line:  lineNo,
		Attrs: map[string]string{},
	}
	var warnings []string

	// Break at the FIRST comma outside double-quoted attribute values so commas in channel names are preserved.
	inQuotes := false
	splitIdx := -1
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '"':
			inQuotes = !inQuotes
		case ',':
			if !inQuotes {
				splitIdx = i
			}
		}
		if splitIdx >= 0 {
			break
		}
	}

	if inQuotes {
		warnings = append(warnings, fmt.Sprintf("line %d: unclosed quote in #EXTINF metadata", lineNo))
	}

	meta := line
	if splitIdx >= 0 {
		meta = line[:splitIdx]
		ch.Name = strings.TrimSpace(line[splitIdx+1:])
	} else {
		warnings = append(warnings, fmt.Sprintf("line %d: #EXTINF missing comma separator before channel name", lineNo))
	}

	for _, m := range attrPattern.FindAllStringSubmatch(meta, -1) {
		k := strings.ToLower(m[1])
		v := strings.TrimSpace(m[2])
		ch.Attrs[k] = v
		switch k {
		case "tvg-id":
			ch.TvgID = v
		case "tvg-name":
			ch.TvgName = v
		case "tvg-logo":
			ch.TvgLogo = v
		case "group-title":
			ch.GroupTitle = v
		}
	}

	if ch.Name == "" {
		ch.Name = ch.TvgName
	}
	return ch, warnings
}

func isValidStreamURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "rtmp", "rtmps", "rtsp", "srt", "udp", "rtp":
		return u.Hostname() != ""
	default:
		return false
	}
}

func isHTTPStreamURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	s := strings.ToLower(u.Scheme)
	return (s == "http" || s == "https") && u.Hostname() != ""
}

// RedactURL masks credentials in userinfo and common IPTV query parameters.
func RedactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return raw
	}
	if u.User != nil {
		u.User = url.UserPassword("REDACTED", "REDACTED")
	}
	if u.RawQuery != "" {
		q := u.Query()
		changed := false
		for key := range q {
			lower := strings.ToLower(key)
			if strings.Contains(lower, "pass") ||
				strings.Contains(lower, "token") ||
				strings.Contains(lower, "key") ||
				strings.Contains(lower, "auth") ||
				strings.Contains(lower, "sig") ||
				lower == "username" || lower == "user" {
				q.Set(key, "REDACTED")
				changed = true
			}
		}
		if changed {
			u.RawQuery = q.Encode()
		}
	}
	return u.String()
}

type strictLimitReader struct {
	r     io.Reader
	limit int64
	read  int64
}

func (s *strictLimitReader) Read(p []byte) (int, error) {
	if s.read > s.limit {
		return 0, errInputTooLarge
	}
	maxRead := s.limit - s.read + 1
	if int64(len(p)) > maxRead {
		p = p[:maxRead]
	}
	n, err := s.r.Read(p)
	s.read += int64(n)
	if s.read > s.limit {
		return n, errInputTooLarge
	}
	return n, err
}
