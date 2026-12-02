# Native Installers

Minimal packaging configs live here and emit buildable artifacts into `dist/installers/` without modifying standalone `dist/` binaries. Neither `yt-dlp` nor `ffmpeg` is bundled; `fetchit` continues to download both into the per-user cache directory on first run.

## Targets & Configs

| Platform | Architectures | Output Artifact(s) | Config / Recipe |
| --- | --- | --- | --- |
| Linux (`.deb`, `.rpm`) | `amd64`, `arm64` | `dist/installers/fetchit-linux-{amd64,arm64}.{deb,rpm}` | `installers/nfpm-{amd64,arm64}.yaml` (installs `/usr/bin/fetchit`) |
| Windows (Inno Setup) | `amd64`, `arm64` | `dist/installers/fetchit-windows-{amd64,arm64}-setup.exe` | `installers/windows/fetchit.iss` (per-user `%LOCALAPPDATA%\Programs\fetchit` + `HKCU\Environment\Path` + uninstaller, no admin required) |
| macOS (`.pkg`) | `amd64`, `arm64` | `dist/installers/fetchit-darwin-{amd64,arm64}.pkg` | `installers/macos/distribution.xml` + `installers/macos/build-pkg.sh` (installs `/usr/local/bin/fetchit`) |
| Android / Termux (`.deb` + static ELF) | `arm64-v8a`, `armeabi-v7a`, `x86_64`, `x86` | `dist/android/fetchit-android-*` + `dist/android/fetchit-termux-*.deb` | `installers/android/nfpm-termux-*.yaml` + `installers/android/README.md` (requires Android 5.0+ / Termux 7.0+ for Go 1.26 kernel 3.2+; uses Termux `yt-dlp` & `ffmpeg`) |

GitHub Actions workflow `.github/workflows/installers.yml` builds all three platforms on their respective runners.

## Unsigned Binary Warnings

- **Windows SmartScreen**: Unsigned installers (`*-setup.exe`) and `fetchit.exe` trigger *"Windows protected your PC"*. Click **More info → Run anyway** (or sign with an Authenticode certificate).
- **macOS Gatekeeper**: Unsigned `.pkg` / CLI binaries trigger *"cannot be opened because it is from an unidentified developer"*. Allow via **System Settings → Privacy & Security → Open Anyway**, or strip quarantine on CLI binaries with `xattr -dr com.apple.quarantine /usr/local/bin/fetchit` (or sign/notarize with an Apple Developer ID).
