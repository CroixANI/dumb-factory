#!/bin/sh
out=""
json=no
while [ $# -gt 0 ]; do
  case "$1" in
    -o) out="$2"; shift ;;
    --json) json=yes ;;
  esac
  shift
done
[ "$json" = yes ] || exit 4
cat >/dev/null
printf '%s\n' "$FIXTURE_EVENTS"
if [ -n "$FIXTURE_OUTPUT" ]; then
  printf '%s' "$FIXTURE_OUTPUT" > "$out"
fi
