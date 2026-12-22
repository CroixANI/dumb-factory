#!/bin/sh
case "$1 $2 $3 $4 $5 $6" in
 "pr view 42 --repo o/r --json")
   printf 'gh observe 42\n' >> "$EVENTS"
   url=https://github.com/o/r/pull/42
   head=$DF_RESUME_HEAD
   case "$BATCH" in
    "foreign PR") url=https://github.com/o/other/pull/42 ;;
    "short SHA") head=aaaaaaaa ;;
   esac
   printf '{"number":42,"url":"%s","state":"OPEN","headRefOid":"%s"}\n' "$url" "$head" ;;
 "api graphql "*)
   if [ "$BATCH" = "block eligibility" ]; then
     printf 'gh eligibility\n' >> "$EVENTS"
     printf 'ready\n' > "$READY"
     exec /bin/cat "$BLOCK"
   fi
   exit 99 ;;
 *) printf 'unexpected gh %s\n' "$*" >> "$EVENTS"; exit 99 ;;
esac
