#!/usr/bin/env bash
set -Eeuo pipefail

RELEASE_REPO="arosyihuddin/toolsmith-mcp"
API_URL="${TOOLSMITH_RELEASE_API_URL:-https://api.github.com/repos/$RELEASE_REPO/releases/latest}"
TMP_ROOT="$(mktemp -d)"
cleanup() { rm -rf "$TMP_ROOT"; }
trap cleanup EXIT

info() { printf '[toolsmith] %s\n' "$*"; }
fail() { printf '[toolsmith] error: %s\n' "$*" >&2; exit 1; }
[[ "$(uname -s)" == Linux ]] || fail "The installer currently supports Linux only."
command -v curl >/dev/null 2>&1 || fail "curl is required."
command -v tar >/dev/null 2>&1 || fail "tar is required."
command -v sha256sum >/dev/null 2>&1 || fail "sha256sum is required to verify release downloads."
command -v systemctl >/dev/null 2>&1 || fail "systemd is required."
[[ -d /run/systemd/system ]] || fail "systemd is not running. Toolsmith requires systemd."

USER_ID="$(id -u)"
export XDG_RUNTIME_DIR="${XDG_RUNTIME_DIR:-/run/user/$USER_ID}"
export DBUS_SESSION_BUS_ADDRESS="${DBUS_SESSION_BUS_ADDRESS:-unix:path=$XDG_RUNTIME_DIR/bus}"
if ! systemctl --user show-environment >/dev/null 2>&1; then
  command -v loginctl >/dev/null 2>&1 || fail "loginctl is required to initialize the systemd user manager."
  command -v sudo >/dev/null 2>&1 || fail "Enable lingering with: sudo loginctl enable-linger '$USER'."
  info "Initializing systemd user manager for $USER..."
  sudo loginctl enable-linger "$USER" || fail "Could not enable lingering for $USER."
  sudo systemctl start "user@$USER_ID.service" || fail "Could not start the systemd user manager."
  for _ in {1..10}; do systemctl --user show-environment >/dev/null 2>&1 && break; sleep 1; done
fi
systemctl --user show-environment >/dev/null 2>&1 || fail "The systemd user manager is still unavailable."

case "$(uname -m)" in
  x86_64) ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  *) fail "Unsupported architecture: $(uname -m). Supported: x86_64 and ARM64." ;;
esac

info "Resolving latest stable Go release..."
RELEASE_JSON="$(curl -fsSL -H 'Accept: application/vnd.github+json' "$API_URL")"
TAG="$(printf '%s' "$RELEASE_JSON" | grep -o '"tag_name"[[:space:]]*:[[:space:]]*"[^"]*"' | head -1 | sed 's/.*"\([^"]*\)"$/\1/')"
[[ "$TAG" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || fail "Could not determine a stable release tag."
VERSION="${TAG#v}"
ASSET="toolsmith_${VERSION}_linux_${ARCH}.tar.gz"
BASE="https://github.com/$RELEASE_REPO/releases/download/$TAG"
mkdir -p "$TMP_ROOT/bundle"
curl -fsSL "$BASE/$ASSET" -o "$TMP_ROOT/$ASSET"
curl -fsSL "$BASE/SHA256SUMS" -o "$TMP_ROOT/SHA256SUMS"
awk -v asset="$ASSET" '$2 == asset || $2 == "*" asset { count++; if (length($1) != 64 || $1 ~ /[^0-9a-fA-F]/) invalid=1 } END { exit !(count == 1 && !invalid) }' "$TMP_ROOT/SHA256SUMS" || fail "SHA256SUMS must contain exactly one valid entry for $ASSET."
(cd "$TMP_ROOT" && sha256sum --check --strict SHA256SUMS --ignore-missing | grep -F "$ASSET: OK" >/dev/null) || fail "Release checksum verification failed for $ASSET."
tar -tzf "$TMP_ROOT/$ASSET" | awk 'BEGIN { ok=1 } { path=$0; sub(/^\.\//, "", path); if (path != "" && (path ~ /^\// || path ~ /(^|\/)\.\.(\/|$)/)) ok=0 } END { exit !ok }' || fail "Release archive contains an unsafe path."
tar -tvzf "$TMP_ROOT/$ASSET" | awk 'substr($0,1,1) != "-" && substr($0,1,1) != "d" { bad=1 } END { exit bad }' || fail "Release archive contains unsupported links or entry types."
tar -xzf "$TMP_ROOT/$ASSET" -C "$TMP_ROOT/bundle"
"$TMP_ROOT/bundle/toolsmith" install --bundle "$TMP_ROOT/bundle"
info "Installation complete. Run: toolsmith status"
