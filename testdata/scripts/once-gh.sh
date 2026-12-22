#!/bin/sh
case "$1 $2" in
 "api graphql") number=1; for arg do case "$arg" in number=*) number=${arg#number=} ;; esac; done; printf '{"data":{"repository":{"visibility":"PRIVATE","nameWithOwner":"o/r","issue":{"number":%s,"state":"OPEN","timelineItems":{"totalCount":0},"blockedBy":{"pageInfo":{"hasNextPage":false},"nodes":[]}},"pullRequests":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}\n' "$number" ;;
 "api repos/o/r/pulls?"*) if [ -f "$WORKTREE" ]; then IFS= read -r worktree < "$WORKTREE"; fi; if [ -d "${worktree%/worktrees/*}" ]; then printf "pulls-live\n" >> "$EVENTS"; else printf "pulls-dead\n" >> "$EVENTS"; fi; echo '[]' ;;
 "api repos/o/r/issues?"*) printf "discovery\n" >> "$EVENTS"; if [ "$BATCH" = empty ]; then echo '[]'; elif [ "$BATCH" = mixed ]; then echo '[{"number":1,"title":"task","state":"open"},{"number":2,"title":"task","state":"open"},{"number":3,"title":"task","state":"open"}]'; else echo '[{"number":1,"title":"task","state":"open"}]'; fi ;;
 "issue view") printf '{"number":%s,"state":"OPEN","title":"task"}\n' "$3" ;;
 "pr create") echo https://github.com/o/r/pull/42 ;;
 "pr view") echo '{"number":42,"state":"MERGED","mergedAt":"2026-01-01T00:00:00Z"}' ;;
 *) echo '[]' ;;
esac
