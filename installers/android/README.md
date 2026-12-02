# fetchit Android Kit

Static ELF binaries (`CGO_ENABLED=0`) and Termux `.deb` packages for Android devices.

## Android Version Compatibility

- **Minimum supported Android**: **Android 5.0+ (API 21, Linux kernel 3.4+/3.10+)** for standalone static binaries; **Android 7.0+ (API 24)** for Termux.
- **Why Android 2.x is unsupported**: `go.mod` targets Go `1.26.0`, and Go `1.24+` requires Linux kernel `3.2+`. Android 2.x (API 5–10) ran kernels `2.6.29–2.6.35` and lacks kernel `3.2+` syscalls, PIE requirements, TLS 1.2+, and 64-bit ABIs. If **Android 12 (API 31)** was intended, all binaries and Android CA/DNS/storage fallbacks support Android 12–15+.

## Artifacts

| ABI | Binary | Termux `.deb` (`dpkg --print-architecture`) |
| --- | --- | --- |
| `arm64-v8a` | `fetchit-android-arm64-v8a` | `fetchit-termux-aarch64.deb` (`aarch64`) |
| `armeabi-v7a` (`GOARM=7`) | `fetchit-android-armeabi-v7a` | `fetchit-termux-arm.deb` (`arm`) |
| `x86_64` | `fetchit-android-x86_64` | `fetchit-termux-x86_64.deb` (`x86_64`) |
| `x86` | `fetchit-android-x86` | `fetchit-termux-i686.deb` (`i686`) |

Because `CGO_ENABLED=0 GOOS=android` only links `arm64` without an Android NDK (`arm`, `amd64`, and `386` require cgo under `GOOS=android`), all 4 ABIs are built with `CGO_ENABLED=0 GOOS=linux` plus runtime Android/Termux fallbacks for DNS (`$PREFIX/etc/resolv.conf`, `getprop net.dns*`, `1.1.1.1`/`8.8.8.8`), root CAs (`/apex/com.android.conscrypt/cacerts`, `/system/etc/security/cacerts`, `/data/misc/keychain/certs-added`, `$PREFIX/etc/tls/cert.pem`), `TMPDIR`, and `$PREFIX/bin` / `PATH` tool lookup.

## Option 1: Install in Termux (Recommended)

1. Install Android-native `yt-dlp` and `ffmpeg` (upstream Linux glibc binaries cannot execute on Android):
   ```sh
   pkg update && pkg install yt-dlp ffmpeg
   # Or, if yt-dlp is unavailable via pkg:
   pkg install python ffmpeg && pip install yt-dlp
   ```
2. Install the `.deb` matching your device architecture (`installs /data/data/com.termux/files/usr/bin/fetchit`):
   ```sh
   pkg install ./fetchit-termux-$(dpkg --print-architecture).deb
   ```
3. Optional shared-storage downloads:
   ```sh
   termux-setup-storage
   fetchit -o ~/storage/downloads <url>
   ```

## Option 2: Run Standalone via `adb push`

Pick the binary matching `adb shell getprop ro.product.cpu.abi`:

```sh
adb push fetchit-android-arm64-v8a /data/local/tmp/fetchit
adb shell chmod 755 /data/local/tmp/fetchit
adb shell /data/local/tmp/fetchit --help
```

Standalone shells without Termux still require Android-compatible `yt-dlp` and `ffmpeg` binaries on `PATH` or in `$FETCHIT_HOME/bin` (with `TERMUX_VERSION` or Termux `$PREFIX` unavailable, `fetchit` refuses to download incompatible Linux glibc binaries and exits with installation instructions).

## Note on APK Packaging

No `.apk` is included: no Android SDK/NDK is present in this environment, and `fetchit` is an interactive CLI orchestrating external `yt-dlp` + `ffmpeg` binaries rather than an Android Activity/JNI app. Termux `.deb` packages and static CLI binaries are the native distribution format.
