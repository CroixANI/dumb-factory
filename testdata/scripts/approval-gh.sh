#!/bin/sh
case "$*" in
 *LaunchVisibility*) echo '{"data":{"repository":{"visibility":"PUBLIC","nameWithOwner":"o/r"}}}' ;;
 *LaunchApproval*)
   actor=owner
   if [ "$BATCH" = forged ] || { [ "$BATCH" = revoked ] && [ -f "$EVENTS.grant" ]; }; then actor=other; fi
   echo checked >> "$EVENTS.grant"
   printf '{"data":{"viewer":{"login":"owner"},"repository":{"nameWithOwner":"o/r","visibility":"PUBLIC","viewerPermission":"ADMIN","issue":{"number":1,"title":"task","body":"","state":"OPEN","lastEditedAt":null,"labels":{"nodes":[{"name":"agent:ready"}],"pageInfo":{"hasNextPage":false}},"timelineItems":{"nodes":[{"__typename":"LabeledEvent","actor":{"login":"%s"},"label":{"name":"agent:ready"},"createdAt":"2026-01-02T00:00:00Z"}]}}}}}\n' "$actor" ;;
 "api repos/o/r/issues?"*)
   if [ "$BATCH" = unlabelled ]; then echo '[{"number":1,"title":"task","state":"open"}]'
   else echo '[{"number":1,"title":"task","state":"open","labels":[{"name":"agent:ready"}]}]'; fi ;;
 *) exec gh-base "$@" ;;
esac
