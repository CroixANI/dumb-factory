#!/bin/sh
cat >/dev/null
i=0
while [ $i -lt 2000 ]; do
  echo "stdout record $i ........................................................"
  echo "stderr record $i" >&2
  i=$((i+1))
done
echo "last stderr" >&2
