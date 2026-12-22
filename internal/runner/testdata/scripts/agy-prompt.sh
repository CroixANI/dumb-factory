#!/bin/sh
set -eu
[ -z "$(cat)" ] || exit 2
count=0
for arg do
 case "$arg" in
 -p) exit 2 ;;
 -p=*) count=$((count+1)); printf '%s' "${arg#-p=}" > received ;;
 esac
done
[ "$count" = 1 ] || exit 2
printf '%s\n' "$FIXTURE_PAYLOAD"
