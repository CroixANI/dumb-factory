#!/bin/sh
set -eu
printf '%s %s\n' "$1" "$2" >> "$ARCHIVE_CALLS"
case "$1 $2" in
  "pr view")
    if [ -f "$ARCHIVE_COMMENTED" ]; then
      printf '%s\n' "$ARCHIVE_AFTER_COMMENT"
    elif [ -f "$ARCHIVE_VIEWED" ]; then
      printf '%s\n' "$ARCHIVE_BEFORE_COMMENT"
    else
      : > "$ARCHIVE_VIEWED"
      printf '%s\n' "$ARCHIVE_SNAPSHOT"
    fi ;;
  "pr comment") : > "$ARCHIVE_COMMENTED" ;;
  "label list") printf '[]\n' ;;
  "label create"|"pr edit") ;;
  "api repos/o/r/git/ref/heads/spec%2Farchive-milestone-2") printf '%s\n' "$ARCHIVE_BRANCH_HEAD" ;;
  *) exit 1 ;;
esac
