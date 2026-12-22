#!/bin/sh
cat >/dev/null
head -c 2000 /dev/zero | tr '\0' 'x'
echo
i=0
while [ $i -lt 500 ]; do
  echo '{"type":"assistant","message":{"id":"m'$i'","content":[{"type":"tool_use","name":"Read"}]}}'
  i=$((i+1))
done
echo 'first stderr line, followed by final diagnostics' >&2
cat "${0%/*}/success.json"
