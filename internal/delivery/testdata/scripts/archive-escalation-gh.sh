#!/bin/sh
set -eu
printf '%s %s\n' "$1" "$2" >> "$ARCHIVE_CALLS"
case "$1 $2" in
  "pr view")
    if [ -n "$ARCHIVE_TERMINAL" ] && [ -f "$ARCHIVE_VIEWED" ]; then
      printf '%s\n' "$ARCHIVE_TERMINAL"
    elif [ -f "$ARCHIVE_COMMENTED" ] && [ -n "$ARCHIVE_AFTER_COMMENT" ]; then
      printf '%s\n' "$ARCHIVE_AFTER_COMMENT"
    else
      printf '%s\n' "$ARCHIVE_SNAPSHOT"
    fi
    : > "$ARCHIVE_VIEWED" ;;
  "pr comment") : > "$ARCHIVE_COMMENTED" ;;
  "label list") printf '[]\n' ;;
  "label create"|"pr edit") ;;
  *) exit 1 ;;
esac
