#!/usr/bin/env bash
# Build the Go backend without touching the existing Bun/TypeScript build.
# Usage: GO=/path/to/go scripts/build-go.sh
set -Eeuo pipefail

ROOT="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
GO_BIN="${GO:-go}"
MODULE_DIR="$ROOT/backend-go"
OUTPUT_DIR="$ROOT/dist"
OUTPUT="$OUTPUT_DIR/toolsmith-go"

if ! command -v "$GO_BIN" >/dev/null 2>&1; then
  echo "Go compiler not found: $GO_BIN" >&2
  echo "Install Go 1.23 or newer, or set GO to the go executable." >&2
  exit 127
fi

if [[ ! -f "$MODULE_DIR/go.mod" ]]; then
  echo "Go module not found: $MODULE_DIR/go.mod" >&2
  exit 1
fi

mkdir -p "$OUTPUT_DIR"
(
  cd "$MODULE_DIR"
  "$GO_BIN" build -trimpath -o "$OUTPUT" ./cmd/toolsmith
)

echo "Built $OUTPUT"
