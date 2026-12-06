#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$ROOT_DIR"

PKG_VERSION="${PKG_VERSION:-1.3.0}"
VERSION_CODE="${VERSION_CODE:-1}"

# Resolve Android SDK in-session without mutating persistent system config
resolve_sdk_dir() {
  for cand in "${ANDROID_HOME:-}" "${ANDROID_SDK_ROOT:-}"; do
    if [ -n "$cand" ] && [ -d "$cand/platforms" ]; then
      printf '%s' "$cand"
      return 0
    fi
  done
  if [ -f "android/local.properties" ]; then
    local prop_line
    prop_line="$(grep -E '^sdk\.dir=' android/local.properties | head -n1 || true)"
    if [ -n "$prop_line" ]; then
      local raw="${prop_line#sdk.dir=}"
      raw="${raw//\\\\/\\}"
      raw="${raw//\\:/:}"
      raw="${raw//$'\r'/}"
      if [ -d "$raw" ]; then
        printf '%s' "$raw"
        return 0
      fi
    fi
  fi
  for cand in "D:\\server\\dependencies\\android" "/d/server/dependencies/android" "$HOME/Android/Sdk" "$HOME/Library/Android/sdk"; do
    if [ -d "$cand" ]; then
      printf '%s' "$cand"
      return 0
    fi
  done
  return 1
}

SDK_DIR="$(resolve_sdk_dir || true)"
if [ -z "$SDK_DIR" ]; then
  echo "Error: Android SDK not found. Set ANDROID_HOME or android/local.properties (sdk.dir=...)." >&2
  exit 1
fi
export ANDROID_HOME="$SDK_DIR"
export ANDROID_SDK_ROOT="$SDK_DIR"

if [ -z "${JAVA_HOME:-}" ] || [ ! -x "${JAVA_HOME}/bin/java" ]; then
  for jcand in "/c/Program Files/Eclipse Adoptium/jdk-17.0.10.7-hotspot" "/usr/lib/jvm/java-17-openjdk-amd64" "/Library/Java/JavaVirtualMachines/temurin-17.jdk/Contents/Home"; do
    if [ -d "$jcand" ]; then
      export JAVA_HOME="$jcand"
      export PATH="$JAVA_HOME/bin:$PATH"
      break
    fi
  done
fi

mkdir -p dist/android dist/android/apk

android_targets=(
  "arm64-v8a arm64  "
  "armeabi-v7a arm 7"
  "x86_64 amd64  "
  "x86 386  "
)

for target in "${android_targets[@]}"; do
  read -r abi arch goarm <<< "${target} "
  goarm="${goarm// /}"
  output="dist/android/fetchit-android-${abi}"
  echo "Building ${output}..."
  if [ -n "${goarm}" ]; then
    CGO_ENABLED=0 GOOS=linux GOARCH="${arch}" GOARM="${goarm}" go build -ldflags "-s -w" -o "${output}" .
  else
    CGO_ENABLED=0 GOOS=linux GOARCH="${arch}" go build -ldflags "-s -w" -o "${output}" .
  fi
done

echo "Preparing Android native runtime (FFmpeg + Python + yt-dlp + CA bundle)..."
go run android/scripts/prepare_runtime.go

echo "Building FetchIt Android APKs (version=${PKG_VERSION}, code=${VERSION_CODE})..."
(
  cd android
  chmod +x gradlew
  ./gradlew test assembleRelease "-PfetchitVersionName=${PKG_VERSION}" "-PfetchitVersionCode=${VERSION_CODE}"
)

OUT_DIR="dist/android/apk"
rm -f "${OUT_DIR}"/*.apk
for abi in universal arm64-v8a armeabi-v7a x86_64 x86; do
  src=""
  for cand in \
    "android/app/build/outputs/apk/release/app-${abi}-release.apk" \
    "android/app/build/outputs/apk/release/app-${abi}-release-unsigned.apk"; do
    if [ -f "$cand" ]; then
      src="$cand"
      break
    fi
  done
  if [ -z "$src" ]; then
    echo "Error: missing built APK for ABI ${abi}" >&2
    exit 1
  fi
  dst="${OUT_DIR}/fetchit-${PKG_VERSION}-${abi}.apk"
  cp -f "$src" "$dst"
  echo "Created ${dst}"
done
