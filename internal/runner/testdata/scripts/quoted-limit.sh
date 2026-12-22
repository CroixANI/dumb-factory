#!/bin/sh
cat >/dev/null
cat <<'EOF'
{"type":"assistant","message":{"id":"m1","content":[{"type":"text","text":"You've hit your 5-hour limit · resets 12:20am (Europe/Warsaw)"}]}}
{"type":"result","subtype":"success","is_error":false,"result":"You've hit your limit · resets 3pm (UTC)","structured_output":{"status":"success","prUrl":null,"summary":"documented the limit message"}}
EOF
