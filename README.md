# m3u-epg-checker

A fast, zero-dependency Go CLI for validating **M3U / `m3u_plus` playlists**, streaming **XMLTV EPG feeds (`.xml` and `.xml.gz`)**, cross-checking `tvg-id` guide coverage, and probing live stream availability.

Built by [IPTV CMS](https://iptvcms.com) for IPTV/OTT operators running [Zeus](https://iptvcms.com/zeus) or any M3U/XMLTV-compatible streaming stack.

## Features

- **M3U / `m3u_plus` audit:** Checks `#EXTM3U` header, `#EXTINF` syntax (including commas inside quoted attributes), missing `tvg-id` / `group-title`, duplicate URLs, duplicate `tvg-id`s, and invalid stream schemes.
- **Streaming XMLTV parser (`.xml` & `.xml.gz`):** Transparently decompresses gzipped EPG feeds and streams XML with low memory footprint even on 100 MB+ guides.
- **M3U ↔ EPG coverage report:** Computes exact `tvg-id` match percentage, lists unmatched `tvg-id`s, checks upcoming programme freshness, and flags matched channels with zero programmes.
- **Concurrent live stream probe (`--probe`):** Reads only the first bytes of each HTTP(S) stream to verify HTTP `2xx` status and TTFB without downloading full streams.
- **CI / cron ready:** Emits clean terminal summaries or `--json` output with `--strict` non-zero exit codes.

## Installation

```bash
go install github.com/zeuscms/m3u-epg-checker/cmd/m3u-epg-checker@latest
```

Or build from source:

```bash
git clone https://github.com/zeuscms/m3u-epg-checker.git
cd m3u-epg-checker
go build -o m3u-epg-checker ./cmd/m3u-epg-checker
```

## Usage

### Validate a local M3U against a gzipped XMLTV EPG

```bash
m3u-epg-checker \
  --m3u ./channels.m3u \
  --epg ./guide.xml.gz
```

### Audit remote URLs + probe the first 50 channels in CI

```bash
m3u-epg-checker \
  --m3u "https://panel.example.com/playlist.m3u" \
  --epg "https://panel.example.com/epg.xml.gz" \
  --probe \
  --probe-limit 50 \
  --concurrency 20 \
  --json \
  --strict
```

## Example Output

```text
M3U & XMLTV EPG Checker — Report
----------------------------------------
M3U Header (#EXTM3U): true
Channels:             420 across 14 groups
Missing tvg-id:       3
Missing group-title:  0
Duplicate URLs:       0
Duplicate tvg-ids:    1
Invalid URLs:         0
----------------------------------------
EPG Channels:         418
EPG Programmes:       18420 (16910 upcoming)
EPG Window (UTC):     2026-12-19T00:00:00Z -> 2026-12-26T00:00:00Z
M3U <-> EPG Coverage: 99.28% (414 matched, 3 unmatched)
----------------------------------------
Live Probes:          50 checked (online=50, offline=0)
```

## Related

- [IPTV CMS / Zeus](https://iptvcms.com/zeus) — Self-hosted IPTV & OTT middleware platform
- [Zeus Compatibility Matrix](https://iptvcms.com/compatibility) — Verified players, STBs, protocols & server specs
- [`zeuscms/iptv-load-tester`](https://github.com/zeuscms/iptv-load-tester) — Go MPEG-TS & HLS concurrent load generator
- [`zeuscms/zeus-whmcs-module`](https://github.com/zeuscms/zeus-whmcs-module) — WHMCS billing automation module for Zeus

## License

MIT — see [LICENSE](LICENSE).
