#!/bin/sh
set -eu

case "$1 $2" in
  "issue view") echo '{"number":7,"title":"Do X","state":"OPEN"}' ;;
  "pr create") echo https://github.com/o/r/pull/9 ;;
  "pr view")
    head=$(git --git-dir "$FIXTURE_REMOTE" rev-parse "refs/heads/$FIXTURE_BRANCH")
    milestone=null
    case "$FIXTURE_BRANCH" in
      spec/archive-milestone-5) milestone='{"number":5}' ;;
    esac
    printf '{"number":9,"url":"https://github.com/o/r/pull/9","state":"OPEN","isDraft":false,"labels":[],"milestone":%s,"isCrossRepository":false,"baseRefName":"main","headRefName":"%s","headRefOid":"%s","headRepository":{"name":"r"},"headRepositoryOwner":{"login":"o"},"mergeable":"CONFLICTING"}\n' "$milestone" "$FIXTURE_BRANCH" "$head" ;;
  "pr comment") printf '%s\n' "$7" >> "$FIXTURE_EVENTS" ;;
  "pr edit"|"label create") exit 0 ;;
  *) exit 1 ;;
esac
