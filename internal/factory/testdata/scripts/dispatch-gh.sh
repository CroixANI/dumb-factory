#!/bin/sh
case "$*" in
 "api repos/o/r/issues?"*) echo '[{"number":107,"state":"open"},{"number":108,"state":"open"},{"number":109,"state":"open"},{"number":110,"state":"open"},{"number":111,"state":"open"}]' ;;
 *blockedBy*) echo '{"data":{"repository":{"issue":{"blockedBy":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}}' ;;
 *timelineItems*)
  case "$*" in
   *number=107*) exit 1 ;;
   *number=108*) echo '{"data":{"repository":{"issue":{"number":108,"state":"CLOSED","timelineItems":{"totalCount":0}}}}}' ; exit 0 ;;
   *number=109*) n=109 ;;
   *number=110*) n=110 ;;
   *number=111*) n=111 ;;
   *) exit 1 ;;
  esac
  state='"state":"OPEN","timelineItems":{"totalCount":1}'
  if [ "$n" = 109 ] && [ -f "$PATH/merged" ]; then state=$AFTER; fi
  echo '{"data":{"repository":{"issue":{"number":'$n','"$state"'}}}}' ;;
 *) exit 1 ;;
esac
