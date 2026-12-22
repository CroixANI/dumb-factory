#!/bin/sh
cat >/dev/null
echo '{"type":"system","subtype":"init"}'
dir=${0%/*}
if [ -f "$dir/with-child" ]; then
  sleep 30 &
  echo $! > "$dir/child.pid"
fi
while [ ! -e "$dir/go" ]; do sleep 0.02; done
cat "$dir/result"
