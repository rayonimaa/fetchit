#!/usr/bin/env bash
set -euo pipefail

VERSION="${PKG_VERSION:-1.3.0}"
ROOT_DIR="$(cd "$(dirname "$0")/../.." && pwd)"
OUT_DIR="${ROOT_DIR}/dist/installers"
mkdir -p "${OUT_DIR}"

if ! command -v pkgbuild >/dev/null 2>&1 || ! command -v productbuild >/dev/null 2>&1; then
  echo "[skip] macOS pkgbuild/productbuild require macOS" >&2
  exit 0
fi

for arch in amd64 arm64; do
  bin="${ROOT_DIR}/dist/fetchit-darwin-${arch}"
  if [ ! -f "${bin}" ]; then
    echo "[skip] missing ${bin}" >&2
    continue
  fi
  stage="$(mktemp -d)"
  trap 'rm -rf "${stage}"' EXIT
  mkdir -p "${stage}/root/usr/local/bin"
  cp "${bin}" "${stage}/root/usr/local/bin/fetchit"
  chmod 0755 "${stage}/root/usr/local/bin/fetchit"

  pkgbuild \
    --root "${stage}/root" \
    --identifier "com.rayonimaa.fetchit.pkg" \
    --version "${VERSION}" \
    --install-location "/" \
    "${stage}/fetchit-component.pkg"

  sed "s/version=\"1.3.0\"/version=\"${VERSION}\"/" \
    "${ROOT_DIR}/installers/macos/distribution.xml" > "${stage}/distribution.xml"

  productbuild \
    --distribution "${stage}/distribution.xml" \
    --package-path "${stage}" \
    "${OUT_DIR}/fetchit-darwin-${arch}.pkg"

  rm -rf "${stage}"
  trap - EXIT
done
