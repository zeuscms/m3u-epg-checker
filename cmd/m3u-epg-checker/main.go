package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/zeuscms/m3u-epg-checker/internal/checker"
)

type fullReport struct {
	M3U   *checker.M3UReport   `json:"m3u,omitempty"`
	EPG   *checker.EPGReport   `json:"epg,omitempty"`
	Probe *checker.ProbeReport `json:"probe,omitempty"`
}

func main() {
	var (
		m3uSource   string
		epgSource   string
		probe       bool
		probeLimit  int
		concurrency int
		timeout     time.Duration
		insecure    bool
		userAgent   string
		jsonOut     bool
		strict      bool
	)

	flag.StringVar(&m3uSource, "m3u", "", "Path or URL to M3U / m3u_plus playlist")
	flag.StringVar(&epgSource, "epg", "", "Path or URL to XMLTV EPG file (.xml or .xml.gz)")
	flag.BoolVar(&probe, "probe", false, "Actively probe HTTP(S) stream URLs from the M3U playlist")
	flag.IntVar(&probeLimit, "probe-limit", 0, "Maximum number of channels to probe (0 = all)")
	flag.IntVar(&concurrency, "concurrency", 16, "Concurrent HTTP probe workers")
	flag.DurationVar(&timeout, "timeout", 10*time.Second, "Network timeout for downloads and stream probes")
	flag.BoolVar(&insecure, "insecure", false, "Skip TLS certificate verification")
	flag.StringVar(&userAgent, "user-agent", "m3u-epg-checker/1.0", "HTTP User-Agent header")
	flag.BoolVar(&jsonOut, "json", false, "Output machine-readable JSON report")
	flag.BoolVar(&strict, "strict", false, "Exit non-zero on invalid URLs, duplicate URLs, unmatched tvg-ids, or offline streams")
	flag.Parse()

	if m3uSource == "" && epgSource == "" {
		fmt.Fprintln(os.Stderr, "error: at least one of --m3u or --epg is required")
		flag.Usage()
		os.Exit(2)
	}

	ctx := context.Background()
	out := fullReport{}

	var channels []checker.Channel
	if m3uSource != "" {
		rc, err := checker.OpenSource(ctx, m3uSource, timeout, insecure, userAgent)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error opening M3U: %v\n", err)
			os.Exit(1)
		}
		rep, err := checker.ParseM3U(rc)
		rc.Close()
		if err != nil {
			fmt.Fprintf(os.Stderr, "error parsing M3U: %v\n", err)
			os.Exit(1)
		}
		out.M3U = &rep
		channels = rep.Channels
	}

	if epgSource != "" {
		rc, err := checker.OpenSource(ctx, epgSource, timeout, insecure, userAgent)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error opening EPG: %v\n", err)
			os.Exit(1)
		}
		rep, err := checker.ParseXMLTV(rc, time.Now(), channels)
		rc.Close()
		if err != nil {
			fmt.Fprintf(os.Stderr, "error parsing EPG: %v\n", err)
			os.Exit(1)
		}
		out.EPG = &rep
	}

	if probe && len(channels) > 0 {
		pr := checker.ProbeChannels(ctx, channels, concurrency, timeout, insecure, userAgent, probeLimit)
		out.Probe = &pr
	}

	if jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(out)
	} else {
		printReport(out)
	}

	if strict && hasStrictFailures(out) {
		os.Exit(1)
	}
}

func hasStrictFailures(r fullReport) bool {
	if r.M3U != nil {
		if !r.M3U.HasHeader || len(r.M3U.InvalidURLs) > 0 || len(r.M3U.DuplicateURLs) > 0 {
			return true
		}
	}
	if r.EPG != nil {
		if r.EPG.InvalidTimestamps > 0 || len(r.EPG.UnmatchedTvgIDs) > 0 {
			return true
		}
	}
	if r.Probe != nil && r.Probe.Offline > 0 {
		return true
	}
	return false
}

func printReport(r fullReport) {
	fmt.Println("M3U & XMLTV EPG Checker — Report")
	fmt.Println("----------------------------------------")
	if r.M3U != nil {
		fmt.Printf("M3U Header (#EXTM3U): %v\n", r.M3U.HasHeader)
		fmt.Printf("Channels:             %d across %d groups\n", r.M3U.TotalChannels, r.M3U.Groups)
		fmt.Printf("Missing tvg-id:       %d\n", r.M3U.MissingTvgID)
		fmt.Printf("Missing group-title:  %d\n", r.M3U.MissingGroupTitle)
		fmt.Printf("Duplicate URLs:       %d\n", len(r.M3U.DuplicateURLs))
		fmt.Printf("Duplicate tvg-ids:    %d\n", len(r.M3U.DuplicateTvgIDs))
		fmt.Printf("Invalid URLs:         %d\n", len(r.M3U.InvalidURLs))
	}
	if r.EPG != nil {
		fmt.Println("----------------------------------------")
		fmt.Printf("EPG Channels:         %d\n", r.EPG.TotalEPGChannels)
		fmt.Printf("EPG Programmes:       %d (%d upcoming)\n", r.EPG.TotalProgrammes, r.EPG.UpcomingProgrammes)
		if r.EPG.EarliestStart != "" {
			fmt.Printf("EPG Window (UTC):     %s -> %s\n", r.EPG.EarliestStart, r.EPG.LatestStop)
		}
		if r.M3U != nil {
			fmt.Printf("M3U <-> EPG Coverage: %.2f%% (%d matched, %d unmatched)\n", r.EPG.CoveragePct, r.EPG.MatchedTvgIDs, len(r.EPG.UnmatchedTvgIDs))
		}
		if r.EPG.InvalidTimestamps > 0 {
			fmt.Printf("Invalid Timestamps:   %d\n", r.EPG.InvalidTimestamps)
		}
	}
	if r.Probe != nil {
		fmt.Println("----------------------------------------")
		fmt.Printf("Live Probes:          %d checked (online=%d, offline=%d)\n", r.Probe.Probed, r.Probe.Online, r.Probe.Offline)
	}
}
