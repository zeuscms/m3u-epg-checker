package checker

import (
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestParseM3UDetectsMetadataDuplicatesAndWarnings(t *testing.T) {
	playlist := `#EXTM3U
#EXTINF:-1 tvg-id="bbc.one" tvg-name="BBC One" tvg-logo="https://img.example/bbc.png" group-title="News, UK",BBC One HD
http://edge.example.com/live/101.ts
#EXTINF:-1 tvg-id="cnn.us" group-title="News",CNN
http://edge.example.com/live/102.m3u8
#EXTINF:-1 tvg-id="bbc.one",BBC One Duplicate
http://edge.example.com/live/101.ts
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
	if rep.Channels[0].GroupTitle != "News, UK" || rep.Channels[0].Name != "BBC One HD" {
		t.Fatalf("comma inside quoted group-title not parsed properly: %+v", rep.Channels[0])
	}
	if rep.MissingTvgID != 1 || rep.MissingGroupTitle != 1 {
		t.Fatalf("unexpected missing counts: tvg=%d group=%d", rep.MissingTvgID, rep.MissingGroupTitle)
	}
	if len(rep.DuplicateURLs) != 1 || len(rep.DuplicateTvgIDs) != 1 || len(rep.InvalidURLs) != 1 {
		t.Fatalf("unexpected duplicates/invalids: %+v", rep)
	}
}

func TestParseXMLTVGzipAndCrossCheck(t *testing.T) {
	xmlData := `<?xml version="1.0" encoding="UTF-8"?>
<tv>
  <channel id="bbc.one"><display-name>BBC One</display-name></channel>
  <channel id="empty.ch"><display-name>No Guide</display-name></channel>
  <programme start="20261219120000 +0000" stop="20261219140000 +0000" channel="bbc.one">
    <title>Afternoon News</title>
  </programme>
  <programme start="20261220120000 +0000" stop="20261220130000 +0000" channel="bbc.one">
    <title>Tomorrow News</title>
  </programme>
</tv>`

	var gzBuf bytes.Buffer
	zw := gzip.NewWriter(&gzBuf)
	_, _ = zw.Write([]byte(xmlData))
	_ = zw.Close()

	channels := []Channel{
		{Name: "BBC One", TvgID: "bbc.one"},
		{Name: "Empty", TvgID: "empty.ch"},
		{Name: "Missing", TvgID: "unknown.tv"},
	}

	now := time.Date(2026, 12, 19, 18, 0, 0, 0, time.UTC)
	rep, err := ParseXMLTV(bytes.NewReader(gzBuf.Bytes()), now, channels)
	if err != nil {
		t.Fatalf("unexpected xmltv error: %v", err)
	}
	if rep.TotalEPGChannels != 2 || rep.TotalProgrammes != 2 || rep.UpcomingProgrammes != 1 {
		t.Fatalf("unexpected EPG stats: %+v", rep)
	}
	if rep.MatchedTvgIDs != 2 || len(rep.UnmatchedTvgIDs) != 1 || rep.UnmatchedTvgIDs[0] != "unknown.tv" {
		t.Fatalf("unexpected match stats: %+v", rep)
	}
	if len(rep.MatchedNoProgrammes) != 1 || rep.MatchedNoProgrammes[0] != "empty.ch" {
		t.Fatalf("expected empty.ch in MatchedNoProgrammes: %+v", rep.MatchedNoProgrammes)
	}
}

func TestProbeChannels(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ok.ts" {
			w.Header().Set("Content-Type", "video/mp2t")
			_, _ = w.Write([]byte("G\x00\x00\x10payload"))
			return
		}
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer srv.Close()

	channels := []Channel{
		{Name: "Live 1", URL: srv.URL + "/ok.ts"},
		{Name: "Dead 1", URL: srv.URL + "/missing.ts"},
	}

	rep := ProbeChannels(context.Background(), channels, 4, 3*time.Second, false, "", 0)
	if rep.Probed != 2 || rep.Online != 1 || rep.Offline != 1 {
		t.Fatalf("unexpected probe report: %+v", rep)
	}
	if len(rep.Failed) != 1 || rep.Failed[0].StatusCode != http.StatusNotFound {
		t.Fatalf("unexpected failed entries: %+v", rep.Failed)
	}
}
