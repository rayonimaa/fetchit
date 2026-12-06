# FetchIt Android

Android builds of FetchIt in two flavors: a standalone **Material GUI APK** (Android 5.0+, bundled runtime) and **Termux `.deb` / static CLI binaries** (`CGO_ENABLED=0`).

## Compatibility & Spec Requirements

- **APK (GUI, recommended)**:
  - **OS**: Android **5.0+ (API 21)** through Android **15+ (API 35)** (`minSdk 21`, `targetSdk 35`)
  - **CPU / ABIs**: `arm64-v8a`, `armeabi-v7a`, `x86_64`, `x86` (or `universal`)
  - **Free Storage**: ~55 MB for app install (~48 MiB installed on `armeabi-v7a`; 18–19 MiB per-ABI APK, 49 MiB universal) + space for downloaded media
  - **Permissions**: `INTERNET`, `ACCESS_NETWORK_STATE`, `FOREGROUND_SERVICE` / `FOREGROUND_SERVICE_DATA_SYNC`, `WAKE_LOCK`, `POST_NOTIFICATIONS` (API 33+), `WRITE_EXTERNAL_STORAGE` / `READ_EXTERNAL_STORAGE` (`maxSdkVersion=28`, API 21–28 only; API 29+ saves via `MediaStore` to `Downloads/FetchIt`)
- **Termux CLI**: Android **7.0+ (API 24)** (`aarch64`, `arm`, `x86_64`, `i686`) + `yt-dlp` and `ffmpeg` packages
- **Why Android < 5.0 (API < 21) is unsupported**: Go `1.26` binaries require Linux kernel `3.2+`, and Android's bundled `FFmpeg` (`7.1.1`) + `Python 3.11.6` + `cacert.pem` TLS 1.2+ stack requires API 21+.

## Artifacts

| Target | File | Notes |
| :--- | :--- | :--- |
| Universal APK | `dist/android/apk/fetchit-<ver>-universal.apk` | All 4 ABIs (`arm64-v8a`, `armeabi-v7a`, `x86_64`, `x86`) |
| Per-ABI APKs | `dist/android/apk/fetchit-<ver>-<abi>.apk` | Smaller device-specific installs (`arm64-v8a` for modern phones) |
| Static CLI Binaries | `dist/android/fetchit-android-<abi>` | `GOOS=linux`, `CGO_ENABLED=0` (`armeabi-v7a` built with `GOARM=7`) |
| Termux Packages | `dist/android/fetchit-termux-<arch>.deb` | `aarch64`, `arm`, `x86_64`, `i686` |

## Option 1: Installable Android APK (Recommended)

Self-contained app (`io.fetchit.android`) bundling FetchIt's static Go engine, API-21 minimal shared `FFmpeg`/`FFprobe` (`7.1.1` with `libmp3lame 3.100` + `libopus 1.5.2`), pruned Chaquopy `Python 3.11.6`, `yt-dlp` zipapp (`2026.11.23`), and Mozilla `cacert.pem` (`Option b` packaging; see root `README.md` for why this replaces `youtubedl-android` and for LGPLv2.1+/BSD/Unlicense/PSF/MPL-2.0 licenses).

1. Install `fetchit-<ver>-universal.apk` (or the APK matching `adb shell getprop ro.product.cpu.abi`).
2. Paste/edit URLs in the app or use **Share → FetchIt** (`ACTION_SEND`).
3. Pick **Video** or **Audio**, format & quality, and tap **Download** (saved to `Downloads/FetchIt`).

Build APKs from source (`Go 1.26+`, `JDK 17`, Android SDK `compileSdk 35` / `build-tools 35.0.0` / NDK, `bash`, `cmake`, `make`, `tar`, `xz`):

```sh
./build-apk.sh      # Linux / macOS / Git Bash
build-apk.bat       # Windows cmd
```

## Option 2: Install in Termux

1. Install Android-native `yt-dlp` and `ffmpeg` (upstream Linux glibc binaries cannot run on Android):
   ```sh
   pkg update && pkg install yt-dlp ffmpeg
   # Or, if yt-dlp is unavailable via pkg:
   pkg install python ffmpeg && pip install yt-dlp
   ```
2. Install the `.deb` matching your device architecture (`/data/data/com.termux/files/usr/bin/fetchit`):
   ```sh
   pkg install ./fetchit-termux-$(dpkg --print-architecture).deb
   ```
3. Optional shared-storage downloads:
   ```sh
   termux-setup-storage
   fetchit -o ~/storage/downloads <url>
   ```

## Option 3: Run Standalone via `adb push`

```sh
adb push fetchit-android-arm64-v8a /data/local/tmp/fetchit
adb shell chmod 755 /data/local/tmp/fetchit
adb shell /data/local/tmp/fetchit --help
```

Without Termux or the APK's bundled `FETCHIT_YTDLP`/`FETCHIT_FFMPEG`/`FETCHIT_FFPROBE` overrides, `fetchit` requires Android-compatible `yt-dlp` and `ffmpeg` on `PATH` or in `$FETCHIT_HOME/bin` and refuses incompatible Linux glibc downloads.
