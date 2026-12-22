#!/bin/sh
set -eu
printf '%s\n' "$@" > args
cat > input
echo '{"event":"init"}'
echo '{"event":"result","result":{"status":"SUCCESS","usage":{"output_tokens":5},"structured_output":{"status":"success","prUrl":null,"summary":"ok"}}}'
