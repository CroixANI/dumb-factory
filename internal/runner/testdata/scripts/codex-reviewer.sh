#!/bin/sh
out=""
schema=""
workdir=""
while [ $# -gt 0 ]; do
  case "$1" in
    -o) out="$2"; shift ;;
    --output-schema) schema="$2"; shift ;;
    -C) workdir="$2"; shift ;;
  esac
  shift
done
[ -s "$schema" ] || { echo "schema missing" >&2; exit 3; }
cat >/dev/null
printf '%s\n%s\n%s\n' "$schema" "$out" "$workdir" > "${0%/*}/record.txt"
echo "codex progress chatter"
printf '%s' '{"verdict":"request_changes","summary":"fix bug","comments":[{"file":"x.go","line":5,"severity":"blocker","comment":"nil deref"}]}' > "$out"
