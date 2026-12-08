#!/usr/bin/env bash
set -euo pipefail
"$DESKTOP_BINARY" > /tmp/tray.log 2>&1 &
tray_pid=$!
trap 'kill "$tray_pid" 2>/dev/null || true' EXIT
if ! timeout 60 xdotool search --sync --pid "$tray_pid"; then
  cat /tmp/tray.log
  exit 1
fi
test -x "/usr/bin/$CLI_BINARY"
kill -TERM "$tray_pid"
if ! wait "$tray_pid"; then
  cat /tmp/tray.log
  exit 1
fi
trap - EXIT
