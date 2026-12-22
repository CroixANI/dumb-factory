#!/bin/sh
set -eu

sed -n '/^## Merge conflict repair /p' >> "$FIXTURE_EVENTS"
[ "$FIXTURE_CODER" = resolve ] || exit 1
if "$REAL_GIT" merge --no-ff --no-edit origin/main >/dev/null 2>&1; then exit 1; fi
printf 'resolved\n' > shared.txt
"$REAL_GIT" add shared.txt
"$REAL_GIT" commit -q --no-edit
printf '{"type":"result","subtype":"success","structured_output":{"status":"success","prUrl":null,"branch":"%s","summary":"ok"}}\n' "$FIXTURE_BRANCH"
