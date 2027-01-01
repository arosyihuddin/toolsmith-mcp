#!/usr/bin/env bash
# Fetch pinned standalone ast-grep and GitHub CLI binaries for a release target.
set -Eeuo pipefail
GOOS="${1:?usage: fetch-code-tools.sh <goos> <goarch> <destination-dir>}"
GOARCH="${2:?usage: fetch-code-tools.sh <goos> <goarch> <destination-dir>}"
DEST="${3:?usage: fetch-code-tools.sh <goos> <goarch> <destination-dir>}"
AST_GREP_VERSION="${AST_GREP_VERSION:-0.51.4}"
GH_VERSION="${GH_VERSION:-2.108.0}"

if [[ "$GOOS" == android ]]; then
  echo "Android uses Termux packages for GitHub CLI; ast-grep is not bundled."
  exit 0
fi

case "$GOOS/$GOARCH" in
  linux/amd64) AST_ASSET=app-x86_64-unknown-linux-gnu.zip; GH_ASSET="gh_${GH_VERSION}_linux_amd64.tar.gz" ;;
  linux/arm64) AST_ASSET=app-aarch64-unknown-linux-gnu.zip; GH_ASSET="gh_${GH_VERSION}_linux_arm64.tar.gz" ;;
  darwin/amd64) AST_ASSET=app-x86_64-apple-darwin.zip; GH_ASSET="gh_${GH_VERSION}_macOS_amd64.zip" ;;
  darwin/arm64) AST_ASSET=app-aarch64-apple-darwin.zip; GH_ASSET="gh_${GH_VERSION}_macOS_arm64.zip" ;;
  windows/amd64) AST_ASSET=app-x86_64-pc-windows-msvc.zip; GH_ASSET="gh_${GH_VERSION}_windows_amd64.zip" ;;
  *) echo "Unsupported code-tool target: $GOOS/$GOARCH" >&2; exit 2 ;;
esac
for tool in curl unzip tar; do
  command -v "$tool" >/dev/null 2>&1 || { echo "Required tool not found: $tool" >&2; exit 127; }
done
if command -v sha256sum >/dev/null 2>&1; then
  checksum() { sha256sum "$1" | awk '{print $1}'; }
elif command -v shasum >/dev/null 2>&1; then
  checksum() { shasum -a 256 "$1" | awk '{print $1}'; }
else
  echo "Required checksum utility not found (sha256sum or shasum)" >&2; exit 127
fi
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

ast_url="https://github.com/ast-grep/ast-grep/releases/download/${AST_GREP_VERSION}/${AST_ASSET}"
gh_base="https://github.com/cli/cli/releases/download/v${GH_VERSION}"
curl --fail --location --silent --show-error "$ast_url" -o "$TMP/ast-grep.zip"
curl --fail --location --silent --show-error "$gh_base/$GH_ASSET" -o "$TMP/gh.archive"
curl --fail --location --silent --show-error "$gh_base/gh_${GH_VERSION}_checksums.txt" -o "$TMP/gh_checksums.txt"
expected="$(awk -v name="$GH_ASSET" '$2 == name || $2 == "*"name {print $1}' "$TMP/gh_checksums.txt")"
[[ "$expected" =~ ^[0-9a-fA-F]{64}$ ]] || { echo "GitHub CLI checksum entry missing for $GH_ASSET" >&2; exit 1; }
actual="$(checksum "$TMP/gh.archive")"
[[ "$actual" == "$expected" ]] || { echo "GitHub CLI archive checksum mismatch" >&2; exit 1; }

mkdir -p "$TMP/ast" "$TMP/gh"
unzip -q "$TMP/ast-grep.zip" -d "$TMP/ast"
if [[ "$GH_ASSET" == *.tar.gz ]]; then
  tar -xzf "$TMP/gh.archive" -C "$TMP/gh"
else
  unzip -q "$TMP/gh.archive" -d "$TMP/gh"
fi
ast_name=ast-grep
gh_name=gh
if [[ "$GOOS" == windows ]]; then ast_name=ast-grep.exe; gh_name=gh.exe; fi
ast_source="$(find "$TMP/ast" -type f -name "$ast_name" -print -quit)"
gh_source="$(find "$TMP/gh" -type f -name "$gh_name" -print -quit)"
[[ -n "$ast_source" ]] || { echo "ast-grep archive did not contain $ast_name" >&2; exit 1; }
[[ -n "$gh_source" ]] || { echo "GitHub CLI archive did not contain $gh_name" >&2; exit 1; }
mkdir -p "$DEST"
install -m 0755 "$ast_source" "$DEST/$ast_name"
install -m 0755 "$gh_source" "$DEST/$gh_name"
host_os="$(uname -s | tr '[:upper:]' '[:lower:]')"
host_arch="$(uname -m)"
case "$host_os/$host_arch" in
  linux/x86_64) host_target=linux/amd64 ;;
  linux/aarch64|linux/arm64) host_target=linux/arm64 ;;
  darwin/x86_64) host_target=darwin/amd64 ;;
  darwin/arm64) host_target=darwin/arm64 ;;
  *) host_target=unknown ;;
esac
if [[ "$host_target" == "$GOOS/$GOARCH" ]]; then
  "$DEST/$ast_name" --version
  "$DEST/$gh_name" --version
else
  echo "Packaged ast-grep ${AST_GREP_VERSION} and GitHub CLI ${GH_VERSION} for $GOOS/$GOARCH (cross-target binaries not executed)."
fi
