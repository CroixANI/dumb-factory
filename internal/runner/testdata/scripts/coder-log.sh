#!/bin/sh
echo "stderr diagnostic line" >&2
cat <<'EOF'
{"type":"result","subtype":"success","is_error":false,"duration_ms":50,"num_turns":2,"total_cost_usd":0.01,"session_id":"s1","structured_output":{"status":"success","prUrl":"https://github.com/o/r/pull/42","branch":"feat/test","summary":"all good"}}
EOF
