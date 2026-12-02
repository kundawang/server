#!/usr/bin/env bash
# End-to-end verification for the Gotify public read-only board feature.
# Builds the server, boots it on a random local port with a fresh SQLite DB,
# and checks the two-app / anonymous / rotation-before-after scenario over
# HTTP and WebSocket using only the Python standard library.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$SCRIPT_DIR/.."

if ! command -v python3 >/dev/null 2>&1; then
  echo "python3 is required to run the public-board verification" >&2
  exit 2
fi
if ! command -v go >/dev/null 2>&1; then
  echo "go is required to build the Gotify server for verification" >&2
  exit 2
fi

exec python3 "$SCRIPT_DIR/verify_public_board.py" "$@"
