#!/bin/sh
if [ "$1" = -C ]; then shift 2; fi
case "$1 $2" in
 "rev-parse --show-toplevel") pwd ;;
 "worktree add") /bin/mkdir -p "$4"; printf "%s\n" "$4" > "$WORKTREE" ;;
 "worktree remove") /bin/rm -rf "$4"; printf "cleanup %s\n" "$4" >> "$EVENTS" ;;
 "symbolic-ref "*) echo refs/heads/feat/test ;;
 "remote get-url") echo https://github.com/o/r.git ;;
 "rev-parse "*) echo aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa ;;
 "rev-list "*) echo 1 ;;
esac
