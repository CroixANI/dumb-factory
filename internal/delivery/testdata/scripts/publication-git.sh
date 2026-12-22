#!/bin/sh
set -eu

case "${3:-} ${4:-}" in
  "remote get-url") echo https://github.com/o/r.git ;;
  "push origin") echo "$5" >> "$FIXTURE_PUSHES"; "$REAL_GIT" "$@" ;;
  *) exec "$REAL_GIT" "$@" ;;
esac
