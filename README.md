# FetchIt

Cross-platform video & audio downloader with a fast Go CLI, interactive terminal wizard, parallel range downloader, and native Android Material APK (`minSdk 21`). Supports YouTube, Spotify, Tidal, Qobuz, and `yt-dlp` generic URLs with automatic metadata and cover art tagging.

## Features

- **Multi-service extraction**: YouTube/generic media (`yt-dlp`), Spotify (embed API + backend search), Tidal (Lucida proxy + official DASH fallback), and Qobuz (Hi-Res FLAC/MP3).
- **Batch & mixed-source input**: Pass single URLs, comma/space/newline lists, markdown links, or pipe from `stdin`.
- **Parallel chunked downloader**: Built-in HTTP Range acceleration (`-x` connections, 8 MiB range chunks) with automatic single-stream fallback.
- **Dynamic naming & sanitization**: Artist, title, optional album, and playlist numbering sanitized safely for Windows, Linux, macOS, and Android.
- **Android APK (GUI)**: Material 3 mobile app with `ACTION_SEND` share-sheet intake, foreground `dataSync` service, live progress/log stream, MediaStore `Downloads/FetchIt` publishing, and Open/Share/Delete file controls.

---

## System & Spec Requirements

### End-User Runtime Requirements

| Platform | OS / API Level | Architectures | Storage & Dependencies |
| :--- | :--- | :--- | :--- |
| **Android APK** | Android **5.0+ (API 21)** through Android **15+ (API 35)** | `arm64-v8a`, `armeabi-v7a`, `x86_64`, `x86` (or `universal`) | ~55 MB free space (~48 MiB installed on `armeabi-v7a`; 18–19 MiB per-ABI APK, 49 MiB universal); self-contained runtime (`FFmpeg 7.1.1`, `FFprobe`, pruned Python `3.11.6`, `yt-dlp`, `cacert.pem` bundled). No `MANAGE_EXTERNAL_STORAGE` required. |
| **Android Termux** | Android **7.0+ (API 24)** | `aarch64`, `arm`, `x86_64`, `i686` | `pkg install yt-dlp ffmpeg` (or `python ffmpeg` + `pip install yt-dlp`) + Termux `.deb` |
| **Windows** | Windows 10 / 11 (x64, ARM64) | `amd64`, `arm64` | ~80 MB auto-cached to `%LOCALAPPDATA%\fetchit\bin` on first run (`yt-dlp`, `ffmpeg`, `ffprobe`) |
| **Linux** | Kernel 3.2+ (`.deb`, `.rpm`, static binary) | `amd64`, `arm64` | ~80 MB auto-cached to `~/.cache/fetchit/bin` on first run (`$XDG_CACHE_HOME` / `$FETCHIT_HOME`) |
| **macOS** | macOS 12+ (`.pkg` or binary) | `amd64`, `arm64` | ~80 MB auto-cached to `~/Library/Caches/fetchit/bin` on first run |

> **Why Android < 5.0 (API < 21) is unsupported**: Go `1.26` binaries require Linux kernel `3.2+`, Android's bundled `FFmpeg`/`Python 3.11.6` toolchain targets API 21+, and modern TLS 1.2+/1.3 cipher suites depend on Bionic API 21+ and the bundled `cacert.pem` trust store.

### Build-From-Source Requirements

- **CLI / Desktop / Termux binaries**: Go `1.26.0+` (`nfpm` v2.49+ optional for `.deb`/`.rpm`, Inno Setup 6 for Windows `.exe` installer, `pkgbuild`/`productbuild` on macOS for `.pkg`).
- **Android APKs**:
  - Go `1.26.0+`
  - **JDK 17**
  - **Android SDK** (`compileSdk 35`, `build-tools 35.0.0`, `ndk` r25+ / tested with NDK `30.0.16248370`)
  - **Build tools**: `bash`, `cmake`, `make`, `tar`, `xz` (and `python` / `python3` on Windows for FFmpeg Makefile response-file patching)
  - Network access on first run of `android/scripts/prepare_runtime.go` to cache pinned Maven/GitHub/FFmpeg sources and built shared libs in `android/.runtime-cache/` (~81 MB across all 4 ABIs) and Gradle dependencies in `~/.gradle/`.

---

## CLI Usage

```bash
# Interactive terminal wizard (no arguments)
fetchit

# Download MP4 video at best quality (default)
fetchit https://youtu.be/...

# Extract MP3 audio at 320 kbps
fetchit -m -q 320 <url>

# Cap video resolution at 4K
fetchit -q 4k <url>

# Mixed-service batch download
fetchit "https://youtu.be/..., https://open.spotify.com/track/..."

# Pipe URLs from a file
cat links.txt | fetchit -y -o ./media
```

### Command Reference

```text
Usage:
  fetchit [options] <url>...

Options:
  -f, --format <fmt>      video: mp4 mkv webm mov
                          audio: mp3 m4a opus flac wav aac
                          (default: mp4)
  -q, --quality <q>       video: best 8k 4k 2k 1440 1080 720 480 360
                          audio: best 320 256 192 128 (kbps)
                          (default: best)
  -o, --output <dir>      output directory (default: $HOME/Downloads)
  --country <code>        service/proxy country code (e.g. us, gb, auto)
  --cf-clearance <tok>    Cloudflare clearance cookie for Lucida proxy
  --user-agent <ua>       custom User-Agent string
  --album                 include album name in output filename
  --no-artist             omit artist from output filename
  --no-numbering          omit track numbering in playlist downloads
  -x, --connections <n>   parallel HTTP range connections (default: 8)
  --min-split-size <sz>   minimum size to split (default: 10M)
  --no-multithread        disable parallel chunked downloader (use yt-dlp directly)
  -m, --mp3               shorthand for -f mp3
  -v, --mp4               shorthand for -f mp4
  -V, --verbose           show full backend log stream
  --debug                 implies --verbose plus stderr dumps on failure
  --bootstrap             delete binary cache and re-download yt-dlp + ffmpeg
  --clean                 remove cache directory and exit
  -y, --yes               skip interactive end-of-run prompts
  -n, --dry-run           print resolved backend command without downloading
  -h, --help              show help
  --version               print installed version ("fetchit 1.0")
```

### First-Run Desktop Cache & Environment Overrides

On Windows, Linux, and macOS, the first run auto-downloads `yt-dlp`, `ffmpeg`, and `ffprobe` (~75 MB) into your OS cache (`%LOCALAPPDATA%\fetchit\bin`, `~/.cache/fetchit/bin`, or `~/Library/Caches/fetchit/bin`).

Optional environment overrides (used by the Android APK and custom setups):
- `FETCHIT_HOME`: Override binary cache root
- `FETCHIT_YTDLP` / `FETCHIT_FFMPEG` / `FETCHIT_FFPROBE`: Explicit tool executable paths
- `SSL_CERT_FILE`: Custom PEM root CA bundle
- `FETCHIT_DNS`: Comma-separated fallback DNS servers

---

## Android APK & Installers

### Android APK Usage

1. Install `fetchit-<version>-universal.apk` or your ABI-specific APK (`arm64-v8a` for modern phones, `armeabi-v7a` for older 32-bit devices).
2. Paste one or more URLs directly in the app, or tap **Share → FetchIt** from YouTube, Spotify, or a browser (`ACTION_SEND`).
3. Choose **Video** or **Audio**, select format & quality, and tap **Download**.
4. Files save to `Downloads/FetchIt` (MediaStore on Android 10+, public `Download/FetchIt` with storage permission on Android 5–9) and appear in the app with **Open**, **Share**, and **Delete** buttons.

### Android Architecture Note

The APK packages static Go binaries (`libfetchit.so`), minimal shared API-21 `FFmpeg`/`FFprobe` (`7.1.1` with static `libmp3lame 3.100`, `libopus 1.5.2`, and system `zlib`; no `libc++_shared.so`), pruned Chaquopy `Python 3.11.6`, `yt-dlp` zipapp (`2026.11.23`), and Mozilla `cacert.pem` inside `jniLibs/<abi>/` + `assets/runtime/` with `useLegacyPackaging = true`. This **Option (b)** packaging was chosen over `youtubedl-android` (`0.18.1` drops Android 5–6 with `minSdk 24`, while `0.16.1` embeds EOL Python 3.8, stale `yt-dlp 2024.04.09`, and a ~36 MB bloated FFmpeg build).

### Building from Source

#### Desktop & Termux Packages (`dist/` & `dist/installers/`)

```bash
./build.sh     # Linux / macOS / Git Bash
build.bat      # Windows
```

#### Android APKs (`dist/android/apk/`)

1. Point `android/local.properties` (gitignored) at your Android SDK or set `ANDROID_HOME` in your shell:
   ```properties
   sdk.dir=D\:\\server\\dependencies\\android
   ```
2. Optional release signing: add `android/keystore/keystore.properties` (gitignored) or set `FETCHIT_KEYSTORE`, `FETCHIT_KEYSTORE_PASS`, `FETCHIT_KEY_ALIAS`, and `FETCHIT_KEY_PASS` (otherwise Gradle signs with the debug keystore using v1 + v2 + v3 schemes).
3. Build universal and per-ABI APKs:
   ```bash
   ./build-apk.sh     # Linux / macOS / Git Bash
   build-apk.bat      # Windows cmd
   ```

Outputs are written to `dist/android/apk/fetchit-<version>-{universal,arm64-v8a,armeabi-v7a,x86_64,x86}.apk`. See `installers/README.md` and `installers/android/README.md` for desktop/Termux installer details.

> [!NOTE]
> Desktop release installers and standalone binaries are unsigned: Windows SmartScreen requires **More info → Run anyway**, and macOS Gatekeeper requires **System Settings → Privacy & Security → Open Anyway** (or `xattr -dr com.apple.quarantine /usr/local/bin/fetchit`).

---

## Credits & Third-Party Licenses

- **[yt-dlp](https://github.com/yt-dlp/yt-dlp)**: Unlicense (public domain).
- **[FFmpeg](https://git.ffmpeg.org/ffmpeg.git)** (`7.1.1`) + **[LAME](https://lame.sourceforge.io/)** (`3.100`) + **[Opus](https://opus-codec.org/)** (`1.5.2`): Built from upstream sources with no GPL flags under **LGPLv2.1+** (Opus: BSD 3-Clause).
- **[Chaquopy Python Runtime](https://chaquo.com/chaquopy/)** / **CPython**: MIT License / PSF License.
- **Mozilla CA Bundle (`curl.se/ca/cacert.pem`)**: MPL-2.0.

---

## Disclaimer

> [!WARNING]
> **Educational Purpose & Legal Compliance Notice**
> This tool was written strictly for educational and research purposes. You assume full responsibility for how you use it and must comply with the Terms of Use of **Qobuz**, **Spotify**, **Tidal**, and **YouTube**.
>
> All product names, logos, and brands (*Qobuz, Spotify, Tidal, YouTube, yt-dlp, FFmpeg*) belong to their respective owners and do not imply endorsement or affiliation.
