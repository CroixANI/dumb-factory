package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git/gittest"
	"dumb-factory/internal/store"
)

func TestRestartUpdatesAReadyPRBesideABusySlotCLIEndToEnd(t *testing.T) {
	requireOwnerPRsE2E(t)
	t.Run("one slot", func(t *testing.T) {
		f := newHeldSlotsE2E(t, 2)
		editCLIConfig(t, f.dir, func(cfg *config.Config) { cfg.Slots = 1 })
		owner := f.start("restarted", "--ui", "127.0.0.1:0")
		f.waitUpdates(1, 1)
		f.waitUpdates(2, 1)
		f.requireWaits([]int{1}, []int{2})
		f.merge(1)
		f.settleSlots(nil, []int{2})
		f.requireWaits([]int{2}, nil)
		f.requireDispatches(2)

		f.setHold(2, true)
		f.waitTrace("dispatch #3")
		state := f.waitOwnerPRs(102)
		f.settleSlots(nil, []int{2, 3})
		f.requireWaits([]int{3}, []int{2})
		requireOwnerCards(t, f.livePage(state), "1 PR needs you", "102")
		owner.stop(t)
		f.assertStopped()
	})
	t.Run("two slots", func(t *testing.T) {
		f := newHeldSlotsE2E(t, 1)
		editCLIConfig(t, f.dir, func(cfg *config.Config) { cfg.Slots = 2 })
		writeCLIFile(t, f.dir, slotsE2EHoldFile, "", 0o600)
		owner := f.start("restarted")
		f.waitUpdates(1, 1)
		f.waitTrace("dispatch #2")
		f.changeMain("second.txt", "second\n")
		f.waitUpdates(1, 2)
		f.requireWaits([]int{1}, nil)
		f.releaseSecondCoder()
		f.settleSlots(nil, []int{1, 2})
		f.requireWaits([]int{1, 2}, nil)
		owner.stop(t)
		f.assertStopped()
	})
}

func newHeldSlotsE2E(t *testing.T, prs int) *resumeE2E {
	t.Helper()
	f := newSlotsE2E(t, 0)
	editCLIConfig(t, f.dir, func(cfg *config.Config) { cfg.Slots = prs })
	updateSlotsE2E(t, f.dir, func(gh *slotsE2EGitHub) bool {
		gh.Strict, gh.Parallel = true, true
		return true
	})
	writeCLIFile(t, f.dir, slotsE2EHoldFile, "", 0o600)
	owner := f.start("owner")
	waitForSlotsE2E(t, "the first PR", func() bool { return len(f.slotsGitHub().PRs) == 1 })
	f.releaseSecondCoder()
	f.settleSlots(nil, []int{1, 2}[:prs])
	owner.stop(t)
	f.assertStopped()
	if err := os.Remove(filepath.Join(f.dir, slotsE2ELock)); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	f.changeMain("first.txt", "first\n")
	return f
}

func (f *resumeE2E) releaseSecondCoder() {
	f.t.Helper()
	if err := os.Remove(filepath.Join(f.dir, slotsE2EHoldFile)); err != nil {
		f.t.Fatal(err)
	}
}

func (f *resumeE2E) requireDispatches(want int) {
	f.t.Helper()
	trace := f.operations(slotsE2ETraceFile)
	got := 0
	for _, line := range trace {
		if strings.HasPrefix(line, "dispatch ") {
			got++
		}
	}
	if got != want {
		f.t.Fatalf("%d issues started, want %d: %q", got, want, trace)
	}
}

func (f *resumeE2E) waitUpdates(issue, want int) {
	f.t.Helper()
	number := f.issuePR(f.slotsGitHub(), issue).Number
	updates := func() int {
		count := 0
		for _, line := range f.operations(slotsE2ETraceFile) {
			if strings.HasPrefix(line, fmt.Sprintf("update #%d ", number)) {
				count++
			}
		}
		return count
	}
	waitForSlotsE2E(f.t, fmt.Sprintf("an update of PR #%d", number), func() bool { return updates() >= want })
	f.observeAgain(fmt.Sprintf("snapshot-%d", number), 2)
	main := gittest.Git(f.t, f.remote, false, "rev-parse", "refs/heads/main")
	if base := gittest.Git(f.t, f.remote, false, "merge-base", main, f.prHead(issue)); base != main || updates() != want {
		f.t.Fatalf("PR #%d has %d updates, want %d; it contains main up to %s, want %s", number, updates(), want, base, main)
	}
}

func (f *resumeE2E) requireWaits(inSlots, inBackground []int) {
	f.t.Helper()
	state, err := f.store.ReadState()
	if err != nil {
		f.t.Fatal(err)
	}
	var slots, background []int
	for _, slot := range state.SlotActivity {
		if slot.Busy && slot.Stage == store.StageWaitingMerge {
			slots = append(slots, slot.IssueNumber)
		}
	}
	for _, wait := range state.Waiting {
		background = append(background, wait.IssueNumber)
	}
	if !slices.Equal(slots, inSlots) || !slices.Equal(background, inBackground) {
		f.t.Fatalf("PRs wait in slots %v and in the background %v, want %v and %v", slots, background, inSlots, inBackground)
	}
}
