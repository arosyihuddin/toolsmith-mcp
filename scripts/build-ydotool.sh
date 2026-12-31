#!/usr/bin/env bash
# Build static ydotool + ydotoold for the release archive.
# Usage: scripts/build-ydotool.sh [output-dir] [arch...]   (default: vendor/ydotool x86_64 aarch64)
# ydotool is AGPL-3.0, so its license and exact source are shipped next to the binaries.
set -Eeuo pipefail

VERSION="v1.0.4"
COMMIT="57ba7d0af525e82da2de0e275d169477f293b197"
OUT="$(mkdir -p "${1:-vendor/ydotool}" && cd "${1:-vendor/ydotool}" && pwd)"
[[ $# -gt 0 ]] && shift
ARCHES=("$@")
[[ ${#ARCHES[@]} -gt 0 ]] || ARCHES=(x86_64 aarch64)

SRC="$(mktemp -d)"
trap 'rm -rf "$SRC"' EXIT
git init -q "$SRC"
git -C "$SRC" fetch -q --depth 1 https://github.com/ReimuNotMoe/ydotool.git "$COMMIT"
git -C "$SRC" checkout -q FETCH_HEAD
[[ "$(git -C "$SRC" rev-parse HEAD)" == "$COMMIT" ]] || { echo "unexpected ydotool commit" >&2; exit 1; }

for arch in "${ARCHES[@]}"; do
  if [[ "$arch" == "$(uname -m)" ]]; then cc=gcc; else cc="$arch-linux-gnu-gcc"; fi
  mkdir -p "$OUT/$arch"
  flags=(-static -O2 -s -std=gnu99 "-DVERSION=\"$VERSION\"")
  "$cc" "${flags[@]}" "$SRC/Daemon/ydotoold.c" -o "$OUT/$arch/ydotoold"
  "$cc" "${flags[@]}" "$SRC"/Client/{ydotool,tool_click,tool_mousemove,tool_type,tool_key}.c -o "$OUT/$arch/ydotool"
done

cp "$SRC/LICENSE" "$OUT/LICENSE"
git -C "$SRC" archive --format=tar.gz --prefix="ydotool-$VERSION/" -o "$OUT/ydotool-$VERSION-source.tar.gz" HEAD
cp "${BASH_SOURCE[0]}" "$OUT/build-ydotool.sh"
echo "ydotool $VERSION built into $OUT"
