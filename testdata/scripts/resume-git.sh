#!/bin/sh
if [ "$1" = -C ]; then shift 2; fi
printf 'git %s\n' "$*" >> "$EVENTS"
case "$*" in
 "rev-parse --show-toplevel") pwd ;;
 "remote get-url --all origin")
   if [ "$BATCH" = "wrong checkout" ]; then echo https://github.com/o/other.git; else echo https://github.com/o/r.git; fi ;;
 "remote get-url --push --all origin") echo https://github.com/o/r.git ;;
 *) exit 99 ;;
esac
