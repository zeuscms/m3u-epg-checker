package checker

import (
	"bufio"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
)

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
	HasHeader          bool      `json:"has_header"`
	TotalChannels      int       `json:"total_channels"`
	Groups             int       `json:"groups"`
	MissingTvgID       int       `json:"missing_tvg_id"`
	MissingGroupTitle  int       `json:"missing_group_title"`
	DuplicateURLs      []string  `json:"duplicate_urls,omitempty"`
	DuplicateTvgIDs    []string  `json:"duplicate_tvg_ids,omitempty"`
	InvalidURLs        []string  `json:"invalid_urls,omitempty"`
	Warnings           []string  `json:"warnings,omitempty"`
	Channels           []Channel `json:"-"`
}

var attrPattern = regexp.MustCompile(`([a-zA-Z0-9_-]+)="([^"]*)"`)

// ParseM3U parses an M3U / m3u_plus stream and validates channel metadata and URLs.
func ParseM3U(r io.Reader) (M3UReport, error) {
	rep := M3UReport{}
	scanner := bufio.NewScanner(r)
	// Allow long playlist lines (e.g. long signed URLs or base64 tokens).
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	var pending *Channel
	lineNo := 0
	urlSeen := map[string]bool{}
	dupURL := map[string]bool{}
	tvgSeen := map[string]bool{}
	dupTvg := map[string]bool{}
	groups := map[string]bool{}

	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(strings.TrimPrefix(scanner.Text(), "\xef\xbb\xbf"))
		if line == "" {
			continue
		}

		if lineNo == 1 || (!rep.HasHeader && strings.HasPrefix(line, "#EXTM3U")) {
			if strings.HasPrefix(line, "#EXTM3U") {
				rep.HasHeader = true
				continue
			}
		}

		if strings.HasPrefix(line, "#EXTINF:") {
			if pending != nil {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("line %d: #EXTINF without stream URL", pending.Line))
			}
			ch := parseExtInf(line, lineNo)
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
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("line %d: stream URL without preceding #EXTINF", lineNo))
		}

		if !isValidStreamURL(ch.URL) {
			rep.InvalidURLs = append(rep.InvalidURLs, fmt.Sprintf("line %d: %s", lineNo, ch.URL))
		}

		if urlSeen[ch.URL] {
			if !dupURL[ch.URL] {
				dupURL[ch.URL] = true
				rep.DuplicateURLs = append(rep.DuplicateURLs, ch.URL)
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
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("line %d: trailing #EXTINF without stream URL", pending.Line))
	}
	if !rep.HasHeader {
		rep.Warnings = append(rep.Warnings, "missing #EXTM3U header on first line")
	}

	rep.TotalChannels = len(rep.Channels)
	rep.Groups = len(groups)
	return rep, nil
}

func parseExtInf(line string, lineNo int) Channel {
	ch := Channel{
		Line:  lineNo,
		Attrs: map[string]string{},
	}

	// Find the comma outside quoted attribute values that separates metadata from channel name.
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
	}

	meta := line
	if splitIdx >= 0 {
		meta = line[:splitIdx]
		ch.Name = strings.TrimSpace(line[splitIdx+1:])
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
	return ch
}

func isValidStreamURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "rtmp", "rtmps", "rtsp", "srt", "udp", "rtp":
		return u.Host != ""
	default:
		return false
	}
}
