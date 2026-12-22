#!/bin/sh
case "$*" in *submit_review*|*--attempt-dir*|*--mcp*) exit 1 ;; esac
case "$*" in *--json-schema*) ;; *) exit 2 ;; esac
printf '%s\n' '{"type":"result","structured_output":{"status":"success","prUrl":null,"summary":"fixed"}}'
