#!/bin/sh
out=""
schema=""
sandbox=""
while [ $# -gt 0 ]; do
  case "$1" in
    -o) out="$2"; shift ;;
    --output-schema) schema="$2"; shift ;;
    -s) sandbox="$2"; shift ;;
  esac
  shift
done
[ -s "$schema" ] || { echo "schema missing" >&2; exit 3; }
cat >/dev/null
printf '%s\n%s\n' "$schema" "$sandbox" > "${0%/*}/record.txt"
echo "codex chatter"
if [ "$FIXTURE_STDOUT" = true ]; then
  printf '%s\n' "$FIXTURE_PAYLOAD"
else
  printf '%s' "$FIXTURE_PAYLOAD" > "$out"
fi
