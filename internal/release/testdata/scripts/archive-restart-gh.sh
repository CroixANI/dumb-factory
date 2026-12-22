#!/bin/sh
set -eu
printf '%s\n' "$*" >> "$ARCHIVE_CALLS"
case "$1 $2" in
  "api repos/o/r/milestones?state=open&"*) printf '[%s]\n' "$ARCHIVE_MILESTONE" ;;
  "api repos/o/r/milestones/2")
    if [ "$#" -eq 2 ]; then printf '%s\n' "$ARCHIVE_MILESTONE"
    else [ "$*" = "api repos/o/r/milestones/2 -X PATCH -f state=closed" ]; fi ;;
  "api repos/o/r/pulls?state=open&"*) printf '%s\n' "$ARCHIVE_PULLS" ;;
  "api repos/o/r/issues?state=all&milestone=2&"*) printf '%s\n' "$ARCHIVE_ISSUES" ;;
  "pr view") printf '%s\n' "$ARCHIVE_SNAPSHOT" ;;
  *) exit 1 ;;
esac
