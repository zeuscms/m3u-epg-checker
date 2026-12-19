package checker

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestParseM3UDetectsMetadataDuplicatesCommasAndRedaction(t *testing.T) {
	playlist := `#EXTM3U
#EXTINF:-1 tvg-id="bbc.one" tvg-name="BBC One" tvg-logo="https://img.example/bbc.png" group-title="News, UK",News, London HD
http://user:secret@edge.example.com/live/101.ts?token=abc123
#EXTINF:-1 tvg-id="cnn.us" group-title="News",CNN
http://edge.example.com/live/102.m3u8
#EXTINF:-1 tvg-id="bbc.one",BBC One Duplicate
http://user:secret@edge.example.com/live/101.ts?token=abc123
#EXTINF:-1 group-title="Broken",Bad Scheme
ftp://files.example.com/movie.ts
`

	rep, err := ParseM3U(strings.NewReader(playlist))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !rep.HasHeader {
		t.Fatal("expected HasHeader=true")
	}
	if rep.TotalChannels != 4 {
		t.Fatalf("expected 4 channels, got %d", rep.TotalChannels)
	}
	if rep.Channels[0].GroupTitle != "News, UK" || rep.Channels[0].Name != "News, London HD" {
		t.Fatalf("comma in group-title or channel name broken: %+v", rep.Channels[0])
	}
	if rep.MissingTvgID != 1 || rep.MissingGroupTitle != 1 {
		t.Fatalf("unexpected missing counts: %+v", rep)
	}
	if len(rep.DuplicateURLs) != 1 || len(rep.DuplicateTvgIDs) != 1 || len(rep.InvalidURLs) != 1 {
		t.Fatalf("unexpected dup/invalid counts: %+v", rep)
	}
	if strings.Contains(rep.DuplicateURLs[0], "secret") || strings.Contains(rep.DuplicateURLs[0], "abc123") {
		t.Fatalf("expected credentials to be redacted in DuplicateURLs, got %q", rep.DuplicateURLs[0])
	}
}

func TestParseM3UStructuralErrors(t *testing.T) {
	badHeader := "#EXTM3UINVALID\n#EXTINF:-1 tvg-id=\"a\",Dangling\n"
	rep, err := ParseM3U(strings.NewReader(badHeader))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rep.HasHeader {
		t.Fatal("expected #EXTM3UINVALID to be rejected as header")
	}
	if len(rep.StructuralErrors) == 0 {
		t.Fatal("expected structural errors for invalid header, dangling EXTINF, and zero channels")
	}
}

func TestParseXMLTVGzipStaleIntervalsAndTimezones(t *testing.T) {
	xmlData := `<?xml version="1.0" encoding="UTF-8"?>
<tv>
  <channel id="bbc.one"><display-name>BBC One</display-name></channel>
  <channel id="old.tv"><display-name>Old TV</display-name></channel>
  <channel id="empty.tv"><display-name>Empty TV</display-name></channel>
  <programme start="20261220120000 BST" stop="20261220130000 BST" channel="bbc.one"><title>BST News</title></programme>
  <programme start="20261220150000 +0000" stop="20261220140000 +0000" channel="bbc.one"><title>Reversed Interval</title></programme>
  <programme start="20261218100000 +0000" stop="20261218110000 +0000" channel="old.tv"><title>Past Show</title></programme>
  <programme start="20261220120000 UNKNOWNZONE" stop="20261220130000 +0000" channel="bbc.one"><title>Bad Zone</title></programme>
</tv>`

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if _, err := gz.Write([]byte(xmlData)); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	channels := []Channel{
		{TvgID: "bbc.one"},
		{TvgID: "old.tv"},
		{TvgID: "empty.tv"},
		{TvgID: "missing.tv"},
	}

	rep, err := ParseXMLTV(&buf, now, channels)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rep.TotalEPGChannels != 3 || rep.TotalProgrammes != 4 {
		t.Fatalf("unexpected totals: %+v", rep)
	}
	if rep.InvalidTimestamps != 2 {
		t.Fatalf("expected 2 invalid timestamps (reversed interval + unknown zone), got %d", rep.InvalidTimestamps)
	}
	if rep.UpcomingProgrammes != 1 {
		t.Fatalf("expected 1 upcoming programme, got %d", rep.UpcomingProgrammes)
	}
	// BST (+0100) 12:00 -> 11:00 UTC.
	if rep.LatestStop != "2026-12-20T12:00:00Z" {
		t.Fatalf("expected BST 13:00 -> 12:00 UTC, got %s", rep.LatestStop)
	}
	if rep.CoveragePct == nil || *rep.CoveragePct != 75.0 {
		t.Fatalf("expected 75%% ID coverage, got %+v", rep.CoveragePct)
	}
	if rep.UpcomingCoveragePct == nil || *rep.UpcomingCoveragePct != 25.0 {
		t.Fatalf("expected 25%% upcoming coverage, got %+v", rep.UpcomingCoveragePct)
	}
	if len(rep.MatchedStaleProgrammes) != 1 || rep.MatchedStaleProgrammes[0] != "old.tv" {
		t.Fatalf("expected old.tv in MatchedStaleProgrammes, got %+v", rep.MatchedStaleProgrammes)
	}
	if len(rep.MatchedNoProgrammes) != 1 || rep.MatchedNoProgrammes[0] != "empty.tv" {
		t.Fatalf("expected empty.tv in MatchedNoProgrammes, got %+v", rep.MatchedNoProgrammes)
	}
}

func TestParseXMLTVRejectsEmptyWrongRootAndSizeBomb(t *testing.T) {
	now := time.Now()
	if _, err := ParseXMLTV(strings.NewReader(""), now, nil); err == nil {
		t.Fatal("expected error for empty XMLTV")
	}
	if _, err := ParseXMLTV(strings.NewReader("<html><body>Access Denied</body></html>"), now, nil); err == nil {
		t.Fatal("expected error for non-<tv> XML root")
	}

	bigXML := `<tv><channel id="a">` + strings.Repeat("x", 2048) + `</channel></tv>`
	if _, err := ParseXMLTVWithOptions(strings.NewReader(bigXML), now, nil, XMLTVOptions{MaxBytes: 512}); err == nil {
		t.Fatal("expected error when XMLTV exceeds MaxBytes")
	}

	// Zero coverage must still be serialized in JSON as 0.
	rep, err := ParseXMLTV(strings.NewReader(`<tv><channel id="x"/></tv>`), now, []Channel{{TvgID: "y"}})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	raw, _ := json.Marshal(rep)
	if !strings.Contains(string(raw), `"coverage_pct":0`) {
		t.Fatalf("expected explicit 0 coverage_pct in JSON, got %s", string(raw))
	}
}

func TestProbeChannelsSSRFEmptyBodyAndHTMLRejection(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok.ts":
			w.Header().Set("Content-Type", "video/mp2t")
			_, _ = w.Write([]byte{0x47, 0x40, 0x00, 0x10})
		case "/empty.ts":
			w.WriteHeader(http.StatusOK)
		case "/nocontent.ts":
			w.WriteHeader(http.StatusNoContent)
		case "/html.ts":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<!DOCTYPE html><html><body>502 Bad Gateway</body></html>"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 1. Default SSRF protection MUST block loopback httptest server.
	blocked := ProbeChannels(context.Background(), []Channel{
		{Name: "Loopback", URL: srv.URL + "/ok.ts"},
	}, 2, 2*time.Second, false, "", 0)
	if blocked.Online != 0 || blocked.Offline != 1 || !strings.Contains(blocked.Failed[0].Error, "blocked private") {
		t.Fatalf("expected SSRF guard to block loopback by default, got %+v", blocked)
	}

	// 2. With AllowPrivate=true, verify real payload vs empty/204/HTML/404 and UDP-before-HTTP limit.
	channels := []Channel{
		{Name: "UDP Ignored", URL: "udp://239.0.0.1:1234"},
		{Name: "Live 1", URL: srv.URL + "/ok.ts"},
		{Name: "Empty 200", URL: srv.URL + "/empty.ts"},
		{Name: "HTTP 204", URL: srv.URL + "/nocontent.ts"},
		{Name: "HTML Page", URL: srv.URL + "/html.ts"},
		{Name: "Offline 404", URL: srv.URL + "/missing.ts?token=secret123"},
	}

	rep := ProbeChannelsWithOptions(context.Background(), channels, 4, 2*time.Second, false, "", 5, NetworkOptions{AllowPrivate: true})
	if rep.Probed != 5 || rep.Online != 1 || rep.Offline != 4 {
		t.Fatalf("expected 5 probed (1 online, 4 offline), got %+v", rep)
	}
	for _, f := range rep.Failed {
		if strings.Contains(f.URL, "secret123") || strings.Contains(f.Error, "secret123") {
			t.Fatalf("expected token to be redacted in failed probe output: %+v", f)
		}
	}
}
