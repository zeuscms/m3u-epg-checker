package checker

import (
	"bufio"
	"compress/gzip"
	"encoding/xml"
	"io"
	"math"
	"sort"
	"strings"
	"time"
)

// EPGReport summarizes an XMLTV EPG feed and its coverage against an M3U playlist.
type EPGReport struct {
	TotalEPGChannels    int      `json:"total_epg_channels"`
	TotalProgrammes     int      `json:"total_programmes"`
	UpcomingProgrammes  int      `json:"upcoming_programmes"`
	InvalidTimestamps   int      `json:"invalid_timestamps"`
	EarliestStart       string   `json:"earliest_start,omitempty"`
	LatestStop          string   `json:"latest_stop,omitempty"`
	MatchedTvgIDs       int      `json:"matched_tvg_ids,omitempty"`
	UnmatchedTvgIDs     []string `json:"unmatched_tvg_ids,omitempty"`
	MatchedNoProgrammes []string `json:"matched_no_programmes,omitempty"`
	CoveragePct         float64  `json:"coverage_pct,omitempty"`
}

// ParseXMLTV streams an XMLTV feed (plain XML or gzip-compressed) and optionally cross-checks M3U channels.
func ParseXMLTV(r io.Reader, now time.Time, channels []Channel) (EPGReport, error) {
	br := bufio.NewReader(r)
	peek, err := br.Peek(2)
	if err != nil && err != io.EOF {
		return EPGReport{}, err
	}

	var xmlReader io.Reader = br
	if len(peek) == 2 && peek[0] == 0x1f && peek[1] == 0x8b {
		gz, err := gzip.NewReader(br)
		if err != nil {
			return EPGReport{}, err
		}
		defer gz.Close()
		xmlReader = gz
	}

	dec := xml.NewDecoder(xmlReader)
	epgChannels := map[string]bool{}
	progCount := map[string]int{}
	upcomingCount := map[string]int{}

	var (
		rep      EPGReport
		earliest time.Time
		latest   time.Time
	)

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return rep, err
		}

		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}

		switch se.Name.Local {
		case "channel":
			id := attrVal(se.Attr, "id")
			if id != "" {
				epgChannels[strings.ToLower(id)] = true
			}
			_ = dec.Skip()

		case "programme":
			rep.TotalProgrammes++
			chID := strings.ToLower(attrVal(se.Attr, "channel"))
			if chID != "" {
				progCount[chID]++
			}

			startStr := attrVal(se.Attr, "start")
			stopStr := attrVal(se.Attr, "stop")

			startTime, okStart := parseXMLTVTime(startStr)
			stopTime, okStop := parseXMLTVTime(stopStr)

			if !okStart || (stopStr != "" && !okStop) {
				rep.InvalidTimestamps++
			}
			if okStart {
				if earliest.IsZero() || startTime.Before(earliest) {
					earliest = startTime
				}
			}
			if okStop {
				if latest.IsZero() || stopTime.After(latest) {
					latest = stopTime
				}
				if stopTime.After(now) {
					rep.UpcomingProgrammes++
					if chID != "" {
						upcomingCount[chID]++
					}
				}
			} else if okStart && startTime.After(now) {
				rep.UpcomingProgrammes++
				if chID != "" {
					upcomingCount[chID]++
				}
			}

			_ = dec.Skip()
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
				if upcomingCount[key] == 0 && progCount[key] == 0 {
					rep.MatchedNoProgrammes = append(rep.MatchedNoProgrammes, ch.TvgID)
				}
			} else {
				rep.UnmatchedTvgIDs = append(rep.UnmatchedTvgIDs, ch.TvgID)
			}
		}
		sort.Strings(rep.UnmatchedTvgIDs)
		sort.Strings(rep.MatchedNoProgrammes)
		if withTvgID > 0 {
			rep.CoveragePct = math.Round((float64(rep.MatchedTvgIDs)/float64(withTvgID))*10000) / 100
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

func parseXMLTVTime(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	layouts := []string{
		"20060102150405 -0700",
		"20060102150405-0700",
		"20060102150405 MST",
		"20060102150405",
		"200601021504 -0700",
		"200601021504",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}
