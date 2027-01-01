#!/usr/bin/env bash
set -Eeuo pipefail

RELEASE_REPO="arosyihuddin/toolsmith-mcp"
CHANNEL="${TOOLSMITH_CHANNEL:-${1:-stable}}"
PREFIX="${PREFIX:-}"
TMP_ROOT=""

info() { printf '[toolsmith] %s\n' "$*"; }
fail() { printf '[toolsmith] error: %s\n' "$*" >&2; exit 1; }
cleanup() { [[ -z "$TMP_ROOT" ]] || rm -rf "$TMP_ROOT"; }
trap cleanup EXIT

[[ -n "${TERMUX_VERSION:-}" && -n "$PREFIX" ]] || fail "This installer is for Termux only (TERMUX_VERSION and PREFIX are required)."
[[ -d "$PREFIX" ]] || fail "Termux PREFIX directory does not exist: $PREFIX"
[[ "$CHANNEL" == stable || "$CHANNEL" == nightly ]] || fail "Unsupported channel '$CHANNEL'. Use stable or nightly."
case "$(uname -m)" in
  aarch64|arm64) ARCH=arm64 ;;
  *) fail "Unsupported Termux architecture: $(uname -m). Only Android arm64 is currently published." ;;
esac

command -v pkg >/dev/null 2>&1 || fail "Termux pkg is required."
info "Installing Termux prerequisites..."
pkg install -y curl tar coreutils termux-services
for tool in curl tar sha256sum; do
  command -v "$tool" >/dev/null 2>&1 || fail "Required command not found after pkg install: $tool"
done

if [[ "$CHANNEL" == stable ]]; then
  API_URL="${TOOLSMITH_RELEASE_API_URL:-https://api.github.com/repos/$RELEASE_REPO/releases/latest}"
else
  API_URL="${TOOLSMITH_RELEASE_API_URL:-https://api.github.com/repos/$RELEASE_REPO/releases?per_page=100}"
fi

info "Resolving latest $CHANNEL Android release..."
RELEASE_JSON="$(curl -fsSL -H 'Accept: application/vnd.github+json' "$API_URL")"
if [[ "$CHANNEL" == stable ]]; then
  TAG="$(printf '%s' "$RELEASE_JSON" | grep -o '"tag_name"[[:space:]]*:[[:space:]]*"[^"]*"' | head -1 | sed 's/.*"\([^"]*\)"$/\1/')"
  [[ "$TAG" =~ ^v?[0-9]+\.[0-9]+\.[0-9]+$ ]] || fail "Could not determine a stable release tag."
else
  TAG="$(printf '%s' "$RELEASE_JSON" | grep -o '"tag_name"[[:space:]]*:[[:space:]]*"[^"]*"' | sed 's/.*"\([^"]*\)"$/\1/' | grep -m1 -E '^v?[0-9]+\.[0-9]+\.[0-9]+-nightly\.[0-9]+$' || true)"
  [[ -n "$TAG" ]] || fail "Could not determine a nightly release tag."
fi

VERSION="${TAG#v}"
ASSET="toolsmith_${VERSION}_android_arm64.tar.gz"
BASE="https://github.com/$RELEASE_REPO/releases/download/$TAG"
TMP_ROOT="$(mktemp -d)"
mkdir -p "$TMP_ROOT/bundle"
curl -fsSL "$BASE/$ASSET" -o "$TMP_ROOT/$ASSET"
curl -fsSL "$BASE/SHA256SUMS" -o "$TMP_ROOT/SHA256SUMS"

awk -v asset="$ASSET" '$2 == asset || $2 == "*" asset { count++; if (length($1) != 64 || $1 ~ /[^0-9a-fA-F]/) invalid=1 } END { exit !(count == 1 && !invalid) }' "$TMP_ROOT/SHA256SUMS" || fail "SHA256SUMS must contain exactly one valid entry for $ASSET."
(cd "$TMP_ROOT" && sha256sum --check --strict SHA256SUMS --ignore-missing | grep -F "$ASSET: OK" >/dev/null) || fail "Release checksum verification failed for $ASSET."
tar -tzf "$TMP_ROOT/$ASSET" | awk 'BEGIN { ok=1 } { path=$0; sub(/^\.\//, "", path); if (path != "" && (path ~ /^\// || path ~ /(^|\/)\.\.(\/|$)/)) ok=0 } END { exit !ok }' || fail "Release archive contains an unsafe path."
tar -tvzf "$TMP_ROOT/$ASSET" | awk 'substr($0,1,1) != "-" && substr($0,1,1) != "d" { bad=1 } END { exit bad }' || fail "Release archive contains unsupported links or entry types."
tar -xzf "$TMP_ROOT/$ASSET" -C "$TMP_ROOT/bundle"

info "Installing Toolsmith $TAG from verified Android arm64 bundle..."
"$TMP_ROOT/bundle/toolsmith" install --bundle "$TMP_ROOT/bundle"
info "Installation complete. Run: toolsmith status"
