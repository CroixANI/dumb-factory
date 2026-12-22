#!/bin/sh
set -eu
case "$1 $2" in
  "pr comment") printf 'comment\n' >> "$FACTORY_REPORT_WRITES" ;;
  "label list") printf '[]\n' ;;
  "label create") ;;
  "pr edit") printf 'label\n' >> "$FACTORY_REPORT_WRITES" ;;
  *) exit 1 ;;
esac
