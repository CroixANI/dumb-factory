#!/bin/sh
for arg do
 case "$arg" in
 -p=*) ;;
 *) printf '%s\n' "$arg" >> "${0%/*}/args.txt" ;;
 esac
done
echo "agy stderr chatter" >&2
cat <<'EOF'
{"status":"success","type":"result","subtype":"success","is_error":false,"num_turns":4,"structured_output":{"status":"success","prUrl":null,"branch":"feat/issue-7-x","summary":"implemented"}}
EOF
