#!/usr/bin/env bash
# Fetch the pinned standalone Bun runtime for one release target.
set -Eeuo pipefail
GOOS="${1:?usage: fetch-bun.sh <goos> <goarch> <destination>}"
GOARCH="${2:?usage: fetch-bun.sh <goos> <goarch> <destination>}"
DEST="${3:?usage: fetch-bun.sh <goos> <goarch> <destination>}"
VERSION="${BUN_VERSION:-1.4.0}"

case "$GOOS/$GOARCH" in
  linux/amd64) ASSET=bun-linux-x64.zip ;;
  linux/arm64) ASSET=bun-linux-aarch64.zip ;;
  darwin/amd64) ASSET=bun-darwin-x64.zip ;;
  darwin/arm64) ASSET=bun-darwin-aarch64.zip ;;
  windows/amd64) ASSET=bun-windows-x64.zip ;;
  android/arm64) echo "Android uses the Termux bun package; no runtime is bundled."; exit 0 ;;
  *) echo "Unsupported Bun target: $GOOS/$GOARCH" >&2; exit 2 ;;
esac

for tool in curl unzip; do
  command -v "$tool" >/dev/null 2>&1 || { echo "Required tool not found: $tool" >&2; exit 127; }
done
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
URL="https://github.com/oven-sh/bun/releases/download/bun-v${VERSION}/${ASSET}"
curl --fail --location --silent --show-error "$URL" -o "$TMP/bun.zip"
unzip -q "$TMP/bun.zip" -d "$TMP/extracted"
NAME=bun
if [[ "$GOOS" == windows ]]; then NAME=bun.exe; fi
SOURCE="$(find "$TMP/extracted" -type f -name "$NAME" -print -quit)"
[[ -n "$SOURCE" ]] || { echo "Bun archive did not contain $NAME" >&2; exit 1; }
mkdir -p "$(dirname "$DEST")"
install -m 0755 "$SOURCE" "$DEST"
# Release packaging is cross-platform. Never execute the downloaded binary:
# even host detection can be wrong under emulation or unusual CI runners.
# The requested version is pinned in the upstream release URL above.
echo "Fetched Bun ${VERSION} for $GOOS/$GOARCH (binary not executed during packaging)."
