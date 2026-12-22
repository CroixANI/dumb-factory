#!/bin/sh

printf '%s\n' "gh $1 $2" >> "$STARTUP_CALLS"
case "$1 $2" in
  "api graphql") echo '{"data":{"repository":{"visibility":"PRIVATE","nameWithOwner":"o/r","pullRequests":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}' ;;
  "api repos/o/r/"*) echo '[]' ;;
  *) exit 1 ;;
esac
