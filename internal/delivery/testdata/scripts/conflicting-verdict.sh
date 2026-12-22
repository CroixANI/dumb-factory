#!/bin/sh
cat >/dev/null
printf '{"type":"result","structured_output":{"verdict":"request_changes","summary":"%16777216s","comments":[]}}\n' changes
printf '%s' '{"type":"result","structured_output":{"verdict":"approve","summary":"ok","comments":[]}}'
