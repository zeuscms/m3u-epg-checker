package checker

import (
	"bufio"
	"compress/gzip"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strings"
	"time"
)

const (
	DefaultMaxEPGBytes    int64 = 256 * 1024 * 1024
	DefaultMaxEPGChannels int   = 500_000
)

// XMLTVOptions configures XMLTV streaming size and cardinality caps.
type XMLTVOptions struct {
	MaxBytes    int64
	MaxChannels int
}

// EPGReport summarizes an XMLTV EPG feed and its coverage against an M3U playlist.
type EPGReport struct {
	TotalEPGChannels       int      `json:"total_epg_channels"`
	TotalProgrammes        int      `json:"total_programmes"`
	UpcomingProgrammes     int      `json:"upcoming_programmes"`
	InvalidTimestamps      int      `json:"invalid_timestamps"`
	EarliestStart          string   `json:"earliest_start,omitempty"`
	LatestStop             string   `json:"latest_stop,omitempty"`
	MatchedTvgIDs          int      `json:"matched_tvg_ids,omitempty"`
	MatchedWithUpcoming    int      `json:"matched_with_upcoming,omitempty"`
	UnmatchedTvgIDs        []string `json:"unmatched_tvg_ids,omitempty"`
	MatchedNoProgrammes    []string `json:"matched_no_programmes,omitempty"`
	MatchedStaleProgrammes []string `json:"matched_stale_programmes,omitempty"`
	CoveragePct            *float64 `json:"coverage_pct,omitempty"`
	UpcomingCoveragePct    *float64 `json:"upcoming_coverage_pct,omitempty"`
}

// ParseXMLTV streams an XMLTV feed (plain XML or gzip-compressed) with safe default limits.
func ParseXMLTV(r io.Reader, now time.Time, channels []Channel) (EPGReport, error) {
	return ParseXMLTVWithOptions(r, now, channels, XMLTVOptions{})
}

// ParseXMLTVWithOptions streams an XMLTV feed with explicit decompressed byte and channel caps.
func ParseXMLTVWithOptions(r io.Reader, now time.Time, channels []Channel, opts XMLTVOptions) (EPGReport, error) {
	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxEPGBytes
	}
	maxChannels := opts.MaxChannels
	if maxChannels <= 0 {
		maxChannels = DefaultMaxEPGChannels
	}

	br := bufio.NewReader(r)
	peek, err := br.Peek(2)
	if err != nil && err != io.EOF {
		return EPGReport{}, err
	}
	if len(peek) == 0 {
		return EPGReport{}, errors.New("empty XMLTV input")
	}

	var xmlReader io.Reader = &strictLimitReader{r: br, limit: maxBytes}
	var gz *gzip.Reader
	if len(peek) == 2 && peek[0] == 0x1f && peek[1] == 0x8b {
		gz, err = gzip.NewReader(br)
		if err != nil {
			return EPGReport{}, fmt.Errorf("open gzip XMLTV: %w", err)
		}
		defer gz.Close()
		xmlReader = &strictLimitReader{r: gz, limit: maxBytes}
	}

	dec := xml.NewDecoder(xmlReader)
	epgChannels := map[string]bool{}
	progCount := map[string]int{}
	upcomingCount := map[string]int{}

	var (
		rep       EPGReport
		earliest  time.Time
		latest    time.Time
		rootFound bool
		rootDepth int
	)

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return rep, err
		}

		switch t := tok.(type) {
		case xml.StartElement:
			if !rootFound {
				if t.Name.Local != "tv" {
					return rep, fmt.Errorf("invalid XMLTV root element <%s>, expected <tv>", t.Name.Local)
				}
				rootFound = true
				rootDepth = 1
				continue
			}

			if rootDepth != 1 {
				rootDepth++
				continue
			}

			switch t.Name.Local {
			case "channel":
				id := attrVal(t.Attr, "id")
				if id != "" {
					key := strings.ToLower(id)
					if !epgChannels[key] {
						if len(epgChannels) >= maxChannels {
							return rep, fmt.Errorf("XMLTV channel count exceeds limit (%d)", maxChannels)
						}
						epgChannels[key] = true
					}
				}
				if skipErr := dec.Skip(); skipErr != nil {
					return rep, fmt.Errorf("skip <channel id=%q>: %w", id, skipErr)
				}

			case "programme":
				rep.TotalProgrammes++
				chID := strings.ToLower(attrVal(t.Attr, "channel"))

				startStr := attrVal(t.Attr, "start")
				stopStr := attrVal(t.Attr, "stop")

				startTime, okStart := parseXMLTVTime(startStr)
				stopTime, okStop := parseXMLTVTime(stopStr)

				validInterval := okStart && (stopStr == "" || (okStop && stopTime.After(startTime)))
				if !validInterval {
					rep.InvalidTimestamps++
				} else {
					if chID != "" && (epgChannels[chID] || len(progCount) < maxChannels) {
						progCount[chID]++
					}
					if earliest.IsZero() || startTime.Before(earliest) {
						earliest = startTime
					}
					if okStop {
						if latest.IsZero() || stopTime.After(latest) {
							latest = stopTime
						}
						if stopTime.After(now) {
							rep.UpcomingProgrammes++
							if chID != "" && (epgChannels[chID] || len(upcomingCount) < maxChannels) {
								upcomingCount[chID]++
							}
						}
					} else if startTime.After(now) {
						rep.UpcomingProgrammes++
						if chID != "" && (epgChannels[chID] || len(upcomingCount) < maxChannels) {
							upcomingCount[chID]++
						}
					}
				}

				if skipErr := dec.Skip(); skipErr != nil {
					return rep, fmt.Errorf("skip <programme channel=%q>: %w", chID, skipErr)
				}

			default:
				if skipErr := dec.Skip(); skipErr != nil {
					return rep, fmt.Errorf("skip <%s>: %w", t.Name.Local, skipErr)
				}
			}

		case xml.EndElement:
			if rootDepth > 0 {
				rootDepth--
			}
		}
	}

	if !rootFound {
		return rep, errors.New("missing <tv> root element in XMLTV input")
	}
	if gz != nil {
		if closeErr := gz.Close(); closeErr != nil {
			return rep, fmt.Errorf("verify gzip XMLTV trailer: %w", closeErr)
		}
	}

	rep.TotalEPGChannels = len(epgChannels)
	if !earliest.IsZero() {
		rep.EarliestStart = earliest.UTC().Format(time.RFC3339)
	}
	if !latest.IsZero() {
		rep.LatestStop = latest.UTC().Format(time.RFC3339)
	}

	if len(channels) > 0 {
		checkedIDs := map[string]bool{}
		withTvgID := 0
		for _, ch := range channels {
			if ch.TvgID == "" {
				continue
			}
			key := strings.ToLower(ch.TvgID)
			if checkedIDs[key] {
				continue
			}
			checkedIDs[key] = true
			withTvgID++

			if epgChannels[key] {
				rep.MatchedTvgIDs++
				if progCount[key] == 0 {
					rep.MatchedNoProgrammes = append(rep.MatchedNoProgrammes, ch.TvgID)
				} else if upcomingCount[key] == 0 {
					rep.MatchedStaleProgrammes = append(rep.MatchedStaleProgrammes, ch.TvgID)
				} else {
					rep.MatchedWithUpcoming++
				}
			} else {
				rep.UnmatchedTvgIDs = append(rep.UnmatchedTvgIDs, ch.TvgID)
			}
		}
		sort.Strings(rep.UnmatchedTvgIDs)
		sort.Strings(rep.MatchedNoProgrammes)
		sort.Strings(rep.MatchedStaleProgrammes)
		if withTvgID > 0 {
			idPct := math.Round((float64(rep.MatchedTvgIDs)/float64(withTvgID))*10000) / 100
			upPct := math.Round((float64(rep.MatchedWithUpcoming)/float64(withTvgID))*10000) / 100
			rep.CoveragePct = &idPct
			rep.UpcomingCoveragePct = &upPct
		}
	}

	return rep, nil
}

func attrVal(attrs []xml.Attr, name string) string {
	for _, a := range attrs {
		if a.Name.Local == name {
			return strings.TrimSpace(a.Value)
		}
	}
	return ""
}

// Known unambiguous XMLTV timezone abbreviations mapped to fixed UTC offsets in seconds.
var knownXMLTVZones = map[string]int{
	"UTC":  0,
	"GMT":  0,
	"Z":    0,
	"BST":  +1 * 3600,
	"WET":  0,
	"WEST": +1 * 3600,
	"CET":  +1 * 3600,
	"CEST": +2 * 3600,
	"EET":  +2 * 3600,
	"EEST": +3 * 3600,
	"TRT":  +3 * 3600,
	"MSK":  +3 * 3600,
	"EST":  -5 * 3600,
	"EDT":  -4 * 3600,
	"CST":  -6 * 3600,
	"CDT":  -5 * 3600,
	"MST":  -7 * 3600,
	"MDT":  -6 * 3600,
	"PST":  -8 * 3600,
	"PDT":  -7 * 3600,
}

func parseXMLTVTime(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}

	numericLayouts := []string{
		"20060102150405 -0700",
		"20060102150405-0700",
		"200601021504 -0700",
		"200601021504-0700",
		"20060102150405",
		"200601021504",
	}
	for _, layout := range numericLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}

	// Handle explicit whitespace-separated timezone abbreviation (e.g. "20260701120000 BST").
	if tsPart, zonePart, ok := strings.Cut(s, " "); ok {
		zone := strings.ToUpper(strings.TrimSpace(zonePart))
		offsetSec, known := knownXMLTVZones[zone]
		if !known {
			return time.Time{}, false
		}
		loc := time.FixedZone(zone, offsetSec)
		for _, baseLayout := range []string{"20060102150405", "200601021504"} {
			if t, err := time.ParseInLocation(baseLayout, strings.TrimSpace(tsPart), loc); err == nil {
				return t.UTC(), true
			}
		}
	}

	return time.Time{}, false
}
