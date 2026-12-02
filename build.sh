#!/usr/bin/env bash
set -euo pipefail

mkdir -p dist

targets=(
  "windows amd64 .exe"
  "windows arm64 .exe"
  "linux amd64"
  "linux arm64"
  "darwin amd64"
  "darwin arm64"
)

for target in "${targets[@]}"; do
  read -r os arch ext <<< "${target} "
  ext="${ext// /}"
  output="dist/fetchit-${os}-${arch}${ext}"
  echo "Building ${output}..."
  CGO_ENABLED=0 GOOS="${os}" GOARCH="${arch}" go build -ldflags "-s -w" -o "${output}" .
done

PKG_VERSION="${PKG_VERSION:-1.3.0}"
mkdir -p dist/installers

run_nfpm() {
  if command -v nfpm >/dev/null 2>&1; then
    nfpm "$@"
  else
    GOOS="" GOARCH="" CGO_ENABLED="" go run github.com/goreleaser/nfpm/v2/cmd/nfpm@v2.49.0 "$@"
  fi
}

for arch in amd64 arm64; do
  echo "Packaging Linux ${arch} (.deb, .rpm)..."
  run_nfpm package -f "installers/nfpm-${arch}.yaml" -p deb -t "dist/installers/fetchit-linux-${arch}.deb"
  run_nfpm package -f "installers/nfpm-${arch}.yaml" -p rpm -t "dist/installers/fetchit-linux-${arch}.rpm"
done

ISCC_BIN=""
if command -v iscc >/dev/null 2>&1; then
  ISCC_BIN="iscc"
elif [ -x "/c/Program Files (x86)/Inno Setup 6/ISCC.exe" ]; then
  ISCC_BIN="/c/Program Files (x86)/Inno Setup 6/ISCC.exe"
fi
if [ -n "${ISCC_BIN}" ]; then
  for arch in amd64 arm64; do
    "${ISCC_BIN}" "/DArch=${arch}" "/DVersion=${PKG_VERSION}" installers/windows/fetchit.iss
  done
else
  echo "[skip] Inno Setup (iscc) not found — Windows installers unbuilt"
fi

if [ "$(uname -s)" = "Darwin" ] && command -v pkgbuild >/dev/null 2>&1 && command -v productbuild >/dev/null 2>&1; then
  PKG_VERSION="${PKG_VERSION}" bash installers/macos/build-pkg.sh
else
  echo "[skip] macOS .pkg requires macOS (pkgbuild/productbuild) — unbuilt"
fi

# Install locally for current platform if bin directory exists
GOBIN="$(go env GOPATH 2>/dev/null)/bin"
LOCALBIN="${HOME}/.local/bin"

TARGET_BIN=""
case "$(uname -s)" in
  Linux*)
    case "$(uname -m)" in
      x86_64) TARGET_BIN="dist/fetchit-linux-amd64" ;;
      aarch64|arm64) TARGET_BIN="dist/fetchit-linux-arm64" ;;
    esac
    ;;
  Darwin*)
    case "$(uname -m)" in
      arm64) TARGET_BIN="dist/fetchit-darwin-arm64" ;;
      x86_64) TARGET_BIN="dist/fetchit-darwin-amd64" ;;
    esac
    ;;
  MINGW*|MSYS*|CYGWIN*)
    TARGET_BIN="dist/fetchit-windows-amd64.exe"
    ;;
esac

if [ -n "${TARGET_BIN}" ] && [ -f "${TARGET_BIN}" ]; then
  echo "Installing locally to user CLI..."
  if [ -d "${GOBIN}" ]; then
    cp -f "${TARGET_BIN}" "${GOBIN}/fetchit"
    chmod +x "${GOBIN}/fetchit" 2>/dev/null || true
  fi
  if [ -d "${LOCALBIN}" ]; then
    cp -f "${TARGET_BIN}" "${LOCALBIN}/fetchit"
    chmod +x "${LOCALBIN}/fetchit" 2>/dev/null || true
  fi
fi

echo "Done! All binaries built in dist/"
