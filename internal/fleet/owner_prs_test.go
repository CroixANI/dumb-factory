package fleet

import (
	"testing"

	"dumb-factory/internal/store"
)

func TestRepositoryCountsEachPROnce(t *testing.T) {
	const held, waiting = "https://github.com/o/r/pull/1", "https://github.com/o/r/pull/2"
	st := runningState("o/r")
	st.Waiting = []store.WaitingPR{{PRURL: held}, {PRURL: waiting}}
	if repo := only(t, st); repo.OwnerPRs != 0 || repo.WaitingPRs != 2 {
		t.Errorf("a state without the field = %d owner PRs, %d waits", repo.OwnerPRs, repo.WaitingPRs)
	}
	st.OwnerPRs = &store.OwnerPRs{PRs: []store.OwnerPR{{Number: 1, URL: held}, {Number: 3, URL: "https://github.com/o/r/pull/3"}}}
	if repo := only(t, st); repo.OwnerPRs != 2 || repo.WaitingPRs != 1 || !repo.NeedsAttention {
		t.Errorf("repository = %d owner PRs, %d waits, attention %v; want 2, 1 and true", repo.OwnerPRs, repo.WaitingPRs, repo.NeedsAttention)
	}
	st.Waiting = nil
	if repo := only(t, st); !repo.NeedsAttention {
		t.Error("a PR that needs the owner does not mark the repository")
	}
	st.OwnerPRs.PRs = nil
	if repo := only(t, st); repo.NeedsAttention || repo.OwnerPRs != 0 {
		t.Errorf("an empty list marks the repository: %+v", repo)
	}
	st.OwnerPRs.PRs = []store.OwnerPR{{Number: 1, URL: held}}
	st.Status = store.ProcessStopped
	if repo := only(t, st); repo.State != StateStopped || repo.OwnerPRs != 1 || !repo.NeedsAttention {
		t.Errorf("stopped repository = %+v", repo)
	}
}
