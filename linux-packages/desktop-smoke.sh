#!/usr/bin/env bash
set -euo pipefail
"$DESKTOP_BINARY" > /tmp/tray.log 2>&1 &
tray_pid=$!
trap 'kill "$tray_pid" 2>/dev/null || true' EXIT
if [[ "${EXTERNAL_DISPLAY:-}" == 1 ]]; then
  echo "$tray_pid" > /display/desktop-pid
  observer=(timeout 60 bash -c 'until test -f /display/window-found; do sleep 0.1; done')
else
  observer=(timeout 60 xdotool search --sync --pid "$tray_pid")
fi
if ! "${observer[@]}"; then
  cat /tmp/tray.log
  exit 1
fi
test -x "/usr/bin/$CLI_BINARY"
kill -TERM "$tray_pid"
status=0
wait "$tray_pid" || status=$?
# A desktop without a signal handler exits with the signal's conventional status.
if [[ "$status" != 0 && "$status" != 143 ]]; then
  cat /tmp/tray.log
  exit 1
fi
trap - EXIT
