#!/bin/sh
cat >/dev/null
i=0
while [ $i -lt 2000 ]; do
  echo "stderr line $i padded with text to make the stream large enough........" >&2
  i=$((i+1))
done
echo "final stderr marker" >&2
cat "${0%/*}/success.json"
