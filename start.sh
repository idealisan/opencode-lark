#!/bin/bash
# Start the opencode-lark Go bridge.
#
# The bridge's own supervisor starts/stops the opencode server on demand, so
# there is no external server process to manage here. To use a non-default
# port, set OPENCODE_SERVER_URL (or OPENCODE_SERVER_PORT for a local server).
set -e
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
cd "$SCRIPT_DIR"

if [ -f .env ]; then
  set -a
  # shellcheck disable=SC1091
  . ./.env
  set +a
fi

PORT="${OPENCODE_SERVER_PORT:-4096}"
export OPENCODE_SERVER_URL="${OPENCODE_SERVER_URL:-http://127.0.0.1:$PORT}"

BIN="$SCRIPT_DIR/opencode-lark"
if [ ! -x "$BIN" ]; then
  echo "[start] 找不到 $BIN —— 先运行 make build，或 bash install.sh install" >&2
  exit 1
fi

echo "[start] Starting opencode-lark ($BIN) against $OPENCODE_SERVER_URL ..."
exec "$BIN"
