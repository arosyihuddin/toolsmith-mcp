#!/usr/bin/env bash
# Build and package the Go release for supported targets without publishing it.
# Usage: scripts/package-go-release.sh <version> <commit>
set -Eeuo pipefail

ROOT="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
VERSION="${1:?usage: package-go-release.sh <version> <commit>}"
COMMIT="${2:?usage: package-go-release.sh <version> <commit>}"
[[ "$VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-nightly\.[0-9]+)?$ ]] || { echo "Invalid release version: $VERSION" >&2; exit 2; }
[[ "$COMMIT" =~ ^[0-9a-fA-F]{7,40}$ ]] || { echo "Invalid commit: $COMMIT" >&2; exit 2; }
PKG_VERSION="$(tr -d '\r\n' < "$ROOT/VERSION")"
[[ "$VERSION" == "$PKG_VERSION" ]] || { echo "Release version $VERSION does not match VERSION file $PKG_VERSION" >&2; exit 1; }
GO_BIN="${GO:-go}"
# Pinned to the latest stable upstream releases verified for this release line.
AST_GREP_VERSION="${AST_GREP_VERSION:-0.51.4}"
GH_VERSION="${GH_VERSION:-2.108.0}"
OUT="${OUT:-$ROOT/dist-release}"
STAGE="$OUT/stage"

command -v "$GO_BIN" >/dev/null 2>&1 || { echo "Go compiler not found: $GO_BIN" >&2; exit 127; }
[[ -d "$ROOT/dist/ui" ]] || { echo "Missing dist/ui; run make build-ui first" >&2; exit 1; }
rm -rf "$OUT"
mkdir -p "$STAGE"
for target in linux/amd64 linux/arm64 android/arm64 windows/amd64 darwin/arm64 darwin/amd64; do
  GOOS="${target%/*}"; GOARCH="${target#*/}"
  asset="toolsmith_${VERSION}_${GOOS}_${GOARCH}.tar.gz"
  target_dir="$STAGE/${GOOS}_${GOARCH}"
  binary=toolsmith
  if [[ "$GOOS" == windows ]]; then binary=toolsmith.exe; fi
  mkdir -p "$target_dir/ui"
  echo "Building $target..."
  (cd "$ROOT/backend-go" && CGO_ENABLED=0 GOOS="$GOOS" GOARCH="$GOARCH" "$GO_BIN" build -trimpath -ldflags='-s -w' -o "$target_dir/$binary" ./cmd/toolsmith)
  cp -a "$ROOT/dist/ui/." "$target_dir/ui/"
  cp "$ROOT/LICENSE" "$ROOT/NOTICE" "$ROOT/THIRD_PARTY_LICENSES" "$target_dir/"
  bun_name=bun
  if [[ "$GOOS" == windows ]]; then bun_name=bun.exe; fi
  BUN_VERSION="${BUN_VERSION:-1.4.0}" "$ROOT/scripts/fetch-bun.sh" "$GOOS" "$GOARCH" "$target_dir/$bun_name"
  AST_GREP_VERSION="$AST_GREP_VERSION" GH_VERSION="$GH_VERSION" "$ROOT/scripts/fetch-code-tools.sh" "$GOOS" "$GOARCH" "$target_dir"
  printf '{"name":"toolsmith","version":"%s","commit":"%s","ref":"v%s","goos":"%s","goarch":"%s"}\n' "$VERSION" "$COMMIT" "$VERSION" "$GOOS" "$GOARCH" > "$target_dir/release.json"
  if [[ -d "$ROOT/vendor/ydotool" && "$GOOS" == linux ]]; then cp -a "$ROOT/vendor/ydotool" "$target_dir/vendor-ydotool"; fi
  tar -czf "$OUT/$asset" -C "$target_dir" .
  chmod 0644 "$OUT/$asset"
done
(cd "$OUT" && sha256sum toolsmith_*.tar.gz | sort -k2 > SHA256SUMS)
rm -rf "$STAGE"
printf 'Packaged Go releases in %s:\n' "$OUT"
cat "$OUT/SHA256SUMS"
