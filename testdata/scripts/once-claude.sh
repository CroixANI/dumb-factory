#!/bin/sh
/bin/cat >/dev/null
case "$BATCH" in
 quota) echo '{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1997440400,"rateLimitType":"five_hour"}}'; echo '{"type":"result","subtype":"success","is_error":true,"result":"You have hit your usage limit"}'; exit 1 ;;
 canceled) printf "ready\n" > "$READY"; exec /bin/cat "$BLOCK" ;;
 failed) exit 1 ;;
 mixed) case "$PWD" in */issue-2) exit 1 ;; esac; echo '{"type":"result","subtype":"success","is_error":false,"structured_output":{"status":"success","prUrl":null,"branch":"feat/test","summary":"ok"}}' ;;
 merged) echo '{"type":"result","subtype":"success","is_error":false,"structured_output":{"status":"success","prUrl":null,"branch":"feat/test","summary":"ok"}}' ;;
esac
