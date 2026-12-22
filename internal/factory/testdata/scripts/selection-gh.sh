#!/bin/sh
case "$*" in
 "api repos/o/r/issues?"*) echo '[{"number":3,"state":"open"},{"number":2,"state":"open"},{"number":1,"state":"open","body":"Blocked by #2"}]' ;;
 *blockedBy*) echo '{"data":{"repository":{"issue":{"blockedBy":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}}' ;;
 *timelineItems*)
  case "$*" in
   *number=2*) echo '{"data":{"repository":{"issue":{"number":2,"state":"OPEN","timelineItems":{"totalCount":0}}}}}' ;;
   *number=3*) echo '{"data":{"repository":{"issue":{"number":3,"state":"OPEN","timelineItems":{"totalCount":4}}}}}' ;;
   *) exit 1 ;;
  esac ;;
 *) exit 1 ;;
esac
