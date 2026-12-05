#!/usr/bin/env bash

log=$1
remaining=128
# Keep space for package failures after long lists of failing tests.
test_names=4
json_failure='"Action"[[:space:]]*:[[:space:]]*"(fail|build-fail)"'
json_error='"Output"[[:space:]]*:[[:space:]]*"(panic: test timed out after |WARNING: DATA RACE)'
json_test='"Test"[[:space:]]*:'

# Keep the console stream flowing even if runner storage cannot hold diagnostics.
if ! { : > "$log"; } 2>/dev/null; then
  remaining=0
fi
while :; do
  if IFS= read -r line; then
    printf '%s\n' "$line"
  elif [[ -n "$line" ]]; then
    # A partial last line is still a diagnostic. Preserve its console bytes.
    printf '%s' "$line"
  else
    break
  fi
  if (( remaining == 0 || ${#line} > 8192 )); then
    continue
  fi
  if [[ "$line" =~ ^---\ FAIL:\  ||
        ( "$line" == \{* && "$line" =~ $json_failure && "$line" =~ $json_test ) ]]; then
    if (( test_names == 0 )); then
      continue
    fi
    test_names=$((test_names - 1))
  elif [[ ! "$line" =~ ^(FAIL[[:blank:]]|panic:\ test\ timed\ out\ after\ |WARNING:\ DATA\ RACE) &&
          ! ( "$line" == \{* && ( "$line" =~ $json_failure || "$line" =~ $json_error ) ) ]]; then
    continue
  fi
  if { printf '%s\n' "$line" >> "$log"; } 2>/dev/null; then
    remaining=$((remaining - 1))
  else
    remaining=0
  fi
done
