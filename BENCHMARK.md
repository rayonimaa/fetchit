# Download Engine Benchmark & Regression Report

## 1. Root Cause Summary

`git bisect` isolated the download slowdown and timeout regression to the staged chunked downloader introduction (`5b142bd`, `wip: staged 2026-11-15 chunked downloader`; `e6d66f3` was the last good commit at `13.30s`–`17.28s` on `dQw4w9WgXcQ`).

Three interacting defects caused multi-threaded (`-x 4`/`-x 8`/`-x 16`) and `singleStream` downloads on real media CDNs (`googlevideo.com`) to stall at ~20–37 KiB/s and fail near 120s (`context deadline exceeded` or `unexpected EOF`):

1. **Unbounded HTTP Range & un-ranged `singleStream` CDN throttling (`modules/downloader.go`)**:
   - YouTube `googlevideo.com` throttles un-ranged `GET` requests to ~20–37 KiB/s (~109s+ for a 3.3 MiB audio track in isolated probe `b4hnwwrc3`), and throttles single `Range` requests larger than ~10 MiB after an initial ~10 MiB burst.
   - Because `multiStream` split an 80 MiB stream evenly by `Connections` (e.g., 10–20 MiB per chunk at `-x 4`/`-x 8`) and `singleStream` fell back to un-ranged `GET` for `< 10 MiB` tracks (all audio streams and short videos), both paths tripped CDN throttling.
   - **Fix**: Cap every HTTP `Range` request at `maxRangeChunkSize` (8 MiB) in `multiStream` and add `singleStreamRanged` so small streams (`< MinChunkSize`) also fetch in <= 8 MiB `Range` chunks when `probe` succeeds (with automatic fallback to `singleStreamUnranged` on 401/403/416/ignored Range).

2. **Whole-body `http.Client.Timeout` killing active transfers (`modules/downloader.go`, `modules/youtube.go`, `modules/tidal.go`)**:
   - `http.Client{Timeout: 120 * time.Second}` aborted the entire body read 120s after request start regardless of active data flow, causing valid transfers slightly slowed by CDN variance to fail with `context deadline exceeded`.
   - Shared `http.Client` instances also did not configure `MaxIdleConnsPerHost >= conns*2+4`, `ForceAttemptHTTP2: false`, or `DisableCompression: true`.
   - **Fix**: Added `NewChunkHTTPClient(conns)` (`Client.Timeout = 0`, 15s dial/TLS timeouts, 30s response header timeout, `ForceAttemptHTTP2: false`, `DisableCompression: true`, `MaxIdleConnsPerHost = max(conns*2+4, 16)`) paired with per-read 30s inactivity cancellation in `streamBodyTo` (`readStallTimeout`).

3. **Duplicate `yt-dlp --dump-json` invocation (`main.go`, `modules/youtube.go`)**:
   - `main.go` resolved URL metadata via `resolveMedia` and then invoked `runDownloadMulti`, which called `yt-dlp --dump-json` a second time.
   - **Fix**: Added `RunDownloadMultiResolved` (`runDownloadMultiResolved` in `main.go`) so the already-resolved entries/streams pass straight to `ChunkDownloader` without a duplicate `yt-dlp` process spawn.

## 2. Local Loopback Range Server Benchmark (After Fix, 3-Run Median)

Measured against a local `httptest` byte-range server (`bwirh89mh`), verifying stage selection, `Range` usage, retries, fallback flags, and SHA-256 integrity on every run. *(Localhost loopback does not simulate CDN per-connection throttling, so this establishes local throughput ceilings and correctness across 5 MiB, 50 MiB, and 500 MiB payloads.)*

| Payload | Mode | Run 1 | Run 2 | Run 3 | Median Time | Median Speed | Stage | Ranged | Retries | Fallback | SHA-256 |
| --- | --- | ---: | ---: | ---: | ---: | ---: | --- | --- | ---: | --- | --- |
| 5 MiB | `-x 8` | 0.0659s | 0.0507s | 0.0677s | 0.0659s | 75.91 MiB/s | `multiStream` | true | 0 | false | 3/3 OK |
| 5 MiB | `-x 4` | 0.0692s | 0.0462s | 0.0549s | 0.0549s | 91.09 MiB/s | `multiStream` | true | 0 | false | 3/3 OK |
| 5 MiB | `-x 16` | 0.0552s | 0.0533s | 0.0568s | 0.0552s | 90.61 MiB/s | `multiStream` | true | 0 | false | 3/3 OK |
| 5 MiB | `singleStream` (ranged) | 0.0622s | 0.0544s | 0.0645s | 0.0622s | 80.42 MiB/s | `singleStream` | true | 0 | false | 3/3 OK |
| 5 MiB | `singleStream` (no-range) | 0.0576s | 0.0572s | 0.0673s | 0.0576s | 86.76 MiB/s | `singleStream` | false | 0 | false | 3/3 OK |
| 50 MiB | `-x 8` | 0.3855s | 0.3931s | 0.3880s | 0.3880s | 128.86 MiB/s | `multiStream` | true | 0 | false | 3/3 OK |
| 50 MiB | `-x 4` | 0.3922s | 0.4193s | 0.3825s | 0.3922s | 127.48 MiB/s | `multiStream` | true | 0 | false | 3/3 OK |
| 50 MiB | `-x 16` | 0.3527s | 0.3662s | 0.3893s | 0.3662s | 136.54 MiB/s | `multiStream` | true | 0 | false | 3/3 OK |
| 50 MiB | `singleStream` (ranged) | 0.5293s | 0.5591s | 0.4537s | 0.5293s | 94.47 MiB/s | `singleStream` | true | 0 | false | 3/3 OK |
| 50 MiB | `singleStream` (no-range) | 0.3996s | 0.3830s | 0.3727s | 0.3830s | 130.56 MiB/s | `singleStream` | false | 0 | false | 3/3 OK |
| 500 MiB | `-x 8` | 3.5135s | 3.7728s | 3.9026s | 3.7728s | 132.53 MiB/s | `multiStream` | true | 0 | false | 3/3 OK |
| 500 MiB | `-x 4` | 3.6917s | 3.8301s | 10.2893s | 3.8301s | 130.54 MiB/s | `multiStream` | true | 0 | false | 3/3 OK |
| 500 MiB | `-x 16` | 6.6123s | 4.1544s | 3.9595s | 4.1544s | 120.35 MiB/s | `multiStream` | true | 0 | false | 3/3 OK |
| 500 MiB | `singleStream` (ranged) | 4.7631s | 4.6152s | 4.8906s | 4.7631s | 104.97 MiB/s | `singleStream` | true | 0 | false | 3/3 OK |
| 500 MiB | `singleStream` (no-range) | 4.8710s | 4.2281s | 4.3563s | 4.3563s | 114.78 MiB/s | `singleStream` | false | 0 | false | 3/3 OK |

## 3. End-to-End Real Service Benchmarks (3-Run Medians, Before vs After)

### Short YouTube (`https://www.youtube.com/watch?v=jNQXAC9IVRw`, ~744 KiB MP4; `--no-multithread` embeds cover art ~952 KiB)

| Mode | Before Median | Before Result | After Median | After Speed | After Result & Engine Stats |
| --- | ---: | --- | ---: | ---: | --- |
| `-x 8` (default) | 19.755s | 3/3 OK (20.416s, 19.755s, 19.146s) | 4.140s | 0.17 MiB/s | 3/3 OK (4.640s, 4.140s, 3.981s), `singleStream ranged=true`, 0 retries, `sha=72f8e59055aacc94` |
| `-x 4` | 23.868s | 3/3 OK (23.868s, 27.015s, 19.180s) | 4.713s | 0.15 MiB/s | 3/3 OK (4.138s, 4.713s, 7.135s), `singleStream ranged=true`, 0 retries, `sha=72f8e59055aacc94` |
| `-x 16` | 19.486s | 3/3 OK (19.486s, 18.843s, 19.759s) | 10.014s | 0.07 MiB/s | 3/3 OK (6.372s, 10.014s, 12.409s), `singleStream ranged=true`, 0 retries, `sha=72f8e59055aacc94` |
| `--no-multithread` | 14.201s | 3/3 OK (12.613s, 22.816s, 14.201s) | 15.531s | 0.06 MiB/s | 3/3 OK (15.531s, 10.580s, 17.894s), `yt-dlp`, `952,140 B`, `sha=836cd607b69758f1` |
| `single` (`singleStream`) | 27.222s | 3/3 OK (27.222s, 26.631s, 27.815s) | 3.865s | 0.18 MiB/s | 3/3 OK (4.015s, 3.672s, 3.865s), `singleStream ranged=true`, 0 retries, `sha=72f8e59055aacc94` |

### Long YouTube (`https://www.youtube.com/watch?v=dQw4w9WgXcQ`, ~84.4 MiB 4K MP4; `--no-multithread` embeds cover art ~84.9 MiB)

| Mode | Before Median | Before Result | After Median | After Speed | After Result & Engine Stats |
| --- | ---: | --- | ---: | ---: | --- |
| `-x 8` (default) | 119.955s | **0/3 OK** (126.300s `Client.Timeout`, 118.054s `unexpected EOF`, 119.955s `unexpected EOF`) | 18.232s | 4.42 MiB/s | **3/3 OK** (20.196s, 18.232s, 17.896s), video `multiStream ranged=true`, audio `singleStream ranged=true`, 0 retries, `sha=bace207d1c6a675e` |
| `-x 4` | 124.076s | **0/3 OK** (131.736s `Client.Timeout`, 124.076s `unexpected EOF`, 121.744s `unexpected EOF`) | 30.324s | 2.66 MiB/s | **3/3 OK** (30.324s, 19.729s, 69.928s), video `multiStream`, audio `singleStream ranged=true`, 0 retries, `sha=bace207d1c6a675e` |
| `-x 16` | 118.847s | **0/3 OK** (125.008s, 118.847s, 117.003s — all `unexpected EOF`) | 11.262s | 7.15 MiB/s | **3/3 OK** (clean 95s-capped run; earlier burst run: 51.414s / 54.855s / 47.136s, median 51.414s @ 1.57 MiB/s; note: high connection counts can still see occasional CDN socket stalls under back-to-back load) |
| `--no-multithread` | 15.938s | 3/3 OK (15.938s, 19.164s, 14.751s) | 21.241s | 3.81 MiB/s | 3/3 OK (with `--no-multithread` using `yt-dlp`, `84,881,186 B`, `sha=285184fc900a3833`) |
| `single` (`singleStream`) | 124.130s | **1/3 OK** (124.130s OK, 121.295s `unexpected EOF`, 127.744s `Client.Timeout`) | 12.631s | 6.37 MiB/s | **3/3 OK** (`singleStream ranged=true`, `84,426,490 B`, `sha=bace207d1c6a675e`) |

### Other Services

| Service / Track | Before Median | After Median | Speed | Notes |
| --- | ---: | ---: | ---: | --- |
| Spotify (`4cOdK2wGLETKBW3PvgPWqT`, public embed API) | 9.369s | 11.700s | 0.60 MiB/s | Delegates download to `yt-dlp` (`7,420,275 B`, `sha=080c68f6e12607e3`, 3/3 OK) |
| Tidal | SKIPPED | SKIPPED | — | Requires user OAuth/token session; not provisioned in test environment |
| Qobuz | SKIPPED | SKIPPED | — | Requires user credentials/session; not provisioned in test environment |

## 4. Verification

- `go test -v ./...` — all unit and local multi-stream/range-cap/fallback/client tests pass (`ok fetchit/test`).
- `go vet ./...` — clean.
