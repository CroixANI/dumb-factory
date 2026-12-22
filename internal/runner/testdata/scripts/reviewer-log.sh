#!/bin/sh
prompt=$(cat)
echo "reviewer stderr: $prompt" >&2
cat <<'EOF'
{"type":"result","subtype":"success","is_error":false,"duration_ms":70,"num_turns":3,"total_cost_usd":0.02,"session_id":"r1","structured_output":{"verdict":"approve","summary":"looks good","comments":[{"file":"main.go","line":1,"severity":"suggestion","comment":"nit"}]}}
EOF
