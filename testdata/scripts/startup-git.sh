#!/bin/sh

if [ "$1" = -C ]; then dir=$2; shift 2; else dir=$PWD; fi
printf '%s\n' "git $*" >> "$STARTUP_CALLS"
case "$*" in
  "rev-parse --show-toplevel") ;;
  "remote get-url --all origin"|"remote get-url --push --all origin"|"worktree prune")
    if [ ! "$dir" -ef "$STARTUP_ROOT" ]; then
      echo "unexpected git directory: $dir" >> "$STARTUP_CALLS"
      exit 1
    fi ;;
  *) exit 1 ;;
esac
exec "$STARTUP_GIT" -C "$dir" "$@"
