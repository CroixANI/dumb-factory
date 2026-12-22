#!/bin/sh
set -eu

sed -n '/^## Merge conflict repair /p' >> "$FIXTURE_EVENTS"
if git symbolic-ref -q HEAD >/dev/null; then
  if git merge --no-ff --no-edit origin/main >/dev/null 2>&1; then exit 1; fi
  printf 'feature\n' > shared.txt
  printf '%s' "$FIXTURE_COMPLETED" > "$FIXTURE_TASKS"
  git add shared.txt "$FIXTURE_TASKS"
  git commit -q --no-edit
else
  git checkout -q -b "$FIXTURE_BRANCH" fixture/feature
fi
printf '{"type":"result","subtype":"success","structured_output":{"status":"success","prUrl":null,"branch":"%s","summary":"ok"}}\n' "$FIXTURE_BRANCH"
