#!/bin/sh
set -eu
printf '%s\n' "$@" > args
cat > input
echo '{"event":"init"}'
echo '{"event":"message","verdict":"request_changes"}'
echo '{"event":"result","result":{"status":"SUCCESS","structured_output":{"verdict":"approve","summary":"ok","comments":[]}}}'
