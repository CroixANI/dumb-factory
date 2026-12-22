#!/bin/sh
S=${0%/*}
prompt=$(cat)
role=$(printf '%s' "$prompt" | sed -n 's/.*ROLE=\([a-z]*\).*/\1/p' | head -n 1)
case "$prompt" in
*"Resuming after a provider quota pause"*) kind=resume ;;
*) kind=fresh ;;
esac
echo "$role $kind" >> "$S/calls"
echo "stderr: $FIXTURE_DIAGNOSTIC" >&2
set -- $(cat "$S/mode")
mode=$1
reset=$2
case "$mode" in
barrier-limit)
  touch "$S/started.$$"
  n=0
  while [ "$(ls "$S" | grep -c '^started\.')" -lt 2 ] && [ $n -lt 200 ]; do sleep 0.05; n=$((n+1)); done
  ;;
hold-limit|hold-ok)
  touch "$S/held.$$"
  n=0
  while [ ! -f "$S/release" ] && [ $n -lt 200 ]; do sleep 0.05; n=$((n+1)); done
  ;;
esac
case "$mode" in
barrier-limit|hold-limit)
  cat <<EOF
{"type":"system","subtype":"init","session_id":"REDACTED"}
{"type":"assistant","message":{"id":"m1","content":[{"type":"text","text":"internal note $FIXTURE_DIAGNOSTIC"}]}}
{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":$reset,"rateLimitType":"five_hour"}}
$FIXTURE_LIMIT
EOF
  exit 1
  ;;
esac
if [ "$role" = review ]; then
  cat <<'EOF'
{"type":"result","subtype":"success","is_error":false,"num_turns":1,"total_cost_usd":0,"session_id":"r1","structured_output":{"verdict":"approve","summary":"ok","comments":[]}}
EOF
else
  cat <<'EOF'
{"type":"result","subtype":"success","is_error":false,"num_turns":1,"total_cost_usd":0,"session_id":"c1","structured_output":{"status":"success","prUrl":null,"branch":"feat/x","summary":"done"}}
EOF
fi
