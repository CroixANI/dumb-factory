#!/bin/sh
set -eu
test "$#" = 2 && test "$1" = git@github.com
case "$2" in
 "git-upload-pack 'o/r.git'") exec git upload-pack "$DF_RESUME_E2E/remote.git" ;;
 "git-receive-pack 'o/r.git'")
    printf 'push\n' >> "$DF_RESUME_E2E/push-attempts"
    exec git receive-pack "$DF_RESUME_E2E/remote.git" ;;
 *) exit 99 ;;
esac
