#!/bin/sh
set -eu

case "${3:-} ${4:-}" in
  "remote get-url") echo https://github.com/o/r.git ;;
  "push origin")
    "$REAL_GIT" "$@"
    case "${5:-}" in *":refs/heads/$FIXTURE_BRANCH")
      # Another PR lands just after each feature push, racing the
      # post-repair merge check and making the published head conflict.
      printf 'main after %s\n' "$5" > "$FIXTURE_ROOT/shared.txt"
      "$REAL_GIT" -C "$FIXTURE_ROOT" commit -qam 'advance main'
      "$REAL_GIT" -C "$FIXTURE_ROOT" push origin main ;;
    esac ;;
  *) exec "$REAL_GIT" "$@" ;;
esac
