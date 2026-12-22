#!/bin/sh
set -eu

printf '%s\n' "$*" | tr '\n' ' ' >> "$FIXTURE_GH"; echo >> "$FIXTURE_GH"
case "$1 $2" in
  "pr create") echo "$FIXTURE_CREATE_URL" ;;
  "pr view")
    head=$("$REAL_GIT" --git-dir "$FIXTURE_REMOTE" rev-parse "refs/heads/$FIXTURE_BRANCH")
    draft=$FIXTURE_DRAFT
    if [ "${FIXTURE_DRAFT_ONCE:-}" = 1 ] && [ ! -e "$FIXTURE_GH.drafted" ]; then touch "$FIXTURE_GH.drafted"; draft=true; fi
    printf '{"number":9,"url":"https://github.com/o/r/pull/9","state":"OPEN","isDraft":%s,"labels":%s,"milestone":%s,"isCrossRepository":false,"baseRefName":"main","headRefName":"%s","headRefOid":"%s","headRepository":{"name":"r"},"headRepositoryOwner":{"login":"o"},"mergeable":"CONFLICTING"}\n' "$draft" "$FIXTURE_LABELS" "$FIXTURE_MILESTONE" "$FIXTURE_BRANCH" "$head" ;;
  "pr comment") printf 'comment\n' >> "$FIXTURE_EVENTS" ;;
  "pr edit"|"label create") exit 0 ;;
  *) exit 1 ;;
esac
