#!/bin/sh
cat >/dev/null
dir=${0%/*}
if [ -f "$dir/with-child" ]; then
  sleep 30 &
  echo $! > "$dir/child.pid"
fi
IFS= read -r reset < "$dir/reset"
cat <<EOF
{"type":"system","subtype":"init","session_id":"REDACTED"}
{"type":"assistant","message":{"id":"m1","content":[{"type":"text","text":"Checking the GitHub API rate limit"}]}}
{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":$reset,"rateLimitType":"five_hour"}}
EOF
cat "$dir/envelope"
exit 1
