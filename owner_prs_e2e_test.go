package main

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/dashboard"
	"dumb-factory/internal/fleet"
	"dumb-factory/internal/store"
)

func requireOwnerPRsE2E(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("full CLI delivery runs nightly and before release")
	}
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux isolated XDG state")
	}
}

func (f *resumeE2E) ownerState() (store.FactoryState, []int) {
	f.t.Helper()
	state, err := f.store.ReadState()
	if err != nil {
		f.t.Fatal(err)
	}
	var numbers []int
	if state.OwnerPRs != nil {
		for _, pr := range state.OwnerPRs.PRs {
			numbers = append(numbers, pr.Number)
		}
	}
	return state, numbers
}

func (f *resumeE2E) waitOwnerPRs(want ...int) store.FactoryState {
	f.t.Helper()
	var state store.FactoryState
	waitForSlotsE2E(f.t, "the PRs that need the owner", func() bool {
		var numbers []int
		state, numbers = f.ownerState()
		return state.OwnerPRs != nil && slices.Equal(numbers, want)
	})
	return state
}

func (f *resumeE2E) livePage(state store.FactoryState) string {
	f.t.Helper()
	client := http.Client{Timeout: 5 * time.Second}
	response, err := client.Get("http://" + state.DashboardAddr + "/")
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		f.t.Fatalf("dashboard answered %s, %v", response.Status, err)
	}
	return string(body)
}

func (f *resumeE2E) offlinePage() string {
	f.t.Helper()
	page, err := os.ReadFile(dashboard.Path(f.store.Dir()))
	if err != nil {
		f.t.Fatal(err)
	}
	return string(page)
}

func (f *resumeE2E) hubRepository() fleet.Repository {
	f.t.Helper()
	snap, err := fleet.NewReader(filepath.Dir(filepath.Dir(filepath.Dir(f.store.Dir()))), fleet.Options{}).Scan()
	if err != nil || len(snap.Repositories) != 1 {
		f.t.Fatalf("hub read %+v, %v", snap, err)
	}
	return snap.Repositories[0]
}

func (f *resumeE2E) setHold(issue int, held bool) {
	f.t.Helper()
	updateSlotsE2E(f.t, f.dir, func(gh *slotsE2EGitHub) bool {
		pr := gh.pr(f.issuePR(*gh, issue).Number)
		if held {
			pr.addLabel(resumeE2EHold)
			return true
		}
		pr.Labels = slices.DeleteFunc(pr.Labels, func(label string) bool { return label == resumeE2EHold })
		return true
	})
}

func requireOwnerCards(t *testing.T, page, total string, numbers ...string) {
	t.Helper()
	if !strings.Contains(page, total) {
		t.Errorf("the page does not show %q", total)
	}
	for _, number := range numbers {
		if got := strings.Count(page, `data-owner-pr="`+number+`"`); got != 1 {
			t.Errorf("PR %s has %d cards, want one", number, got)
		}
	}
	if strings.Contains(page, "dumb-factory resume --pr") {
		t.Error("the page offers a resume that would be refused")
	}
}

func TestHandoffShowsWhileAnotherSlotWaitsCLIEndToEnd(t *testing.T) {
	requireOwnerPRsE2E(t)
	f := newSlotsE2E(t, 0)
	editCLIConfig(t, f.dir, func(cfg *config.Config) { cfg.Slots = 2 })
	updateSlotsE2E(t, f.dir, func(gh *slotsE2EGitHub) bool {
		gh.Parallel, gh.issue(2).Resolution = true, ""
		return true
	})
	owner := f.start("owner", "--once", "--ui", "127.0.0.1:0")
	waitForSlotsE2E(t, "two PRs waiting for merge in their slots", func() bool {
		state, err := f.store.ReadState()
		return err == nil && len(state.SlotActivity) == 2 && !slices.ContainsFunc(state.SlotActivity, func(slot store.SlotState) bool {
			return !slot.Busy || slot.Stage != store.StageWaitingMerge
		})
	})
	occupied, stopped := f.issuePR(f.slotsGitHub(), 1).Number, f.issuePR(f.slotsGitHub(), 2).Number
	f.setHold(1, true)
	f.changeMain("notes.txt", "main\n")
	want := []int{occupied, stopped}
	slices.Sort(want)
	waitForSlotsE2E(t, "the reason of the stop", func() bool {
		state := f.waitOwnerPRs(want...)
		return slices.ContainsFunc(state.OwnerPRs.PRs, func(pr store.OwnerPR) bool { return pr.Number == stopped && pr.Reason != "" })
	})
	state, _ := f.ownerState()
	if state.BusySlots != 1 || !slices.ContainsFunc(state.SlotActivity, func(slot store.SlotState) bool {
		return slot.Busy && slot.IssueNumber == 1 && slot.Stage == store.StageWaitingMerge
	}) {
		t.Fatalf("the first PR does not wait for merge in its slot: %+v", state.SlotActivity)
	}
	for _, pr := range state.OwnerPRs.PRs {
		label, reason := resumeE2EHold, ""
		if pr.Number == stopped {
			label, reason = slotsE2EStopped, "the conflict resolution needs human judgment"
		}
		if !slices.Equal(pr.HoldLabels, []string{label}) || pr.Reason != reason || pr.Resumable {
			t.Errorf("held PR = %+v, want %s because of %q", pr, label, reason)
		}
	}
	requireOwnerCards(t, f.livePage(state), "2 PRs need you", "101", "102")
	if repo := f.hubRepository(); repo.OwnerPRs != 2 || !repo.NeedsAttention {
		t.Errorf("hub counts %d PRs, attention %v; want 2 and true", repo.OwnerPRs, repo.NeedsAttention)
	}
	f.merge(1)
	requireResumeE2EText(t, owner.result(t, exitFailure), "dispatched=2 succeeded=1 failed=1")
	f.assertStopped()
	if _, numbers := f.ownerState(); !slices.Equal(numbers, []int{stopped}) {
		t.Errorf("PRs after the batch = %v, want only the stopped PR %d", numbers, stopped)
	}
	requireOwnerCards(t, f.offlinePage(), "1 PR needs you")
}

func TestHeldPRReplacesItsMergeWaitCLIEndToEnd(t *testing.T) {
	requireOwnerPRsE2E(t)
	f := newSlotsE2E(t, 3)
	owner := f.start("owner", "--ui", "127.0.0.1:0")
	f.settleSlots([]int{1, 2}, nil)
	state := f.waitOwnerPRs()
	if repo := f.hubRepository(); repo.OwnerPRs != 0 || repo.WaitingPRs != 2 {
		t.Fatalf("hub counts %d PRs that need the owner and %d waits; want 0 and 2", repo.OwnerPRs, repo.WaitingPRs)
	}
	f.setHold(1, true)
	state = f.waitOwnerPRs(101)
	if len(state.Waiting) != 2 {
		t.Fatalf("the held PR lost its merge wait: %+v", state.Waiting)
	}
	page := f.livePage(state)
	requireOwnerCards(t, page, "1 PR needs you", "101")
	if strings.Count(page, `data-key="waiting-card:`) != 1 {
		t.Errorf("the page shows %d merge waits, want only PR 102", strings.Count(page, `data-key="waiting-card:`))
	}
	if repo := f.hubRepository(); repo.OwnerPRs != 1 || repo.WaitingPRs != 1 {
		t.Errorf("hub counts %d PRs that need the owner and %d waits; want 1 and 1", repo.OwnerPRs, repo.WaitingPRs)
	}
	f.setHold(1, false)
	f.waitOwnerPRs()
	f.setHold(2, true)
	f.waitOwnerPRs(102)
	owner.stop(t)
	f.assertStopped()
	requireOwnerCards(t, f.offlinePage(), "1 PR needs you", "102")
}

func TestStandaloneResumeHandoffCLIEndToEnd(t *testing.T) {
	requireOwnerPRsE2E(t)
	f := newDrainE2E(t)
	f.saveDrainRecord()
	writeCLIFile(t, f.dir, resumeE2ESuggestions, "", 0o600)
	owner := f.start("owner")
	f.waitForOwner(owner)
	waitForSlotsE2E(t, "the Draft that needs a resume", func() bool {
		_, numbers := f.ownerState()
		return slices.Equal(numbers, []int{116})
	})
	owner.stop(t)
	state, _ := f.ownerState()
	if pr := state.OwnerPRs.PRs[0]; pr.Status != store.OwnerPRResume || !pr.Resumable || pr.Held() {
		t.Fatalf("Draft before the resume = %+v, want a resume hint", pr)
	}
	f.run(exitFailure, "disposition=refused")
	f.assertStopped()
	state, numbers := f.ownerState()
	if !slices.Equal(numbers, []int{116}) || state.OwnerPRs.FailedAt != nil {
		t.Fatalf("PRs after the resume = %+v, want PR 116", state.OwnerPRs)
	}
	if pr := state.OwnerPRs.PRs[0]; pr.Status != store.OwnerPRHumanReview || pr.Resumable ||
		!slices.Equal(pr.HoldLabels, []string{slotsE2EStopped}) || !strings.Contains(pr.Reason, "reported only suggestions") {
		t.Errorf("PR after the handoff = %+v, want the new stop with its reason and no resume", pr)
	}
	requireOwnerCards(t, f.offlinePage(), "1 PR needs you", "116")
	if repo := f.hubRepository(); repo.OwnerPRs != 1 || !repo.NeedsAttention {
		t.Errorf("hub counts %d PRs, attention %v; want 1 and true", repo.OwnerPRs, repo.NeedsAttention)
	}
}

func TestSecondSignalAfterReadyKeepsTheResumeResultCLIEndToEnd(t *testing.T) {
	requireOwnerPRsE2E(t)
	f := newDrainE2E(t)
	f.saveDrainRecord()
	writeCLIFile(t, f.dir, resumeE2EBlockedList, "", 0o600)
	resume := f.start("resume-client", "resume", "--pr", "116")
	waitForSlotsE2E(t, "the blocked final read", func() bool { return len(f.operations(resumeE2EBlockedList+"-waiting")) == 1 })
	f.assertLockHeld()
	forced := time.Now()
	for _, signal := range []os.Signal{os.Interrupt, syscall.SIGTERM} {
		if err := resume.cmd.Process.Signal(signal); err != nil {
			t.Fatal(err)
		}
		if signal == os.Interrupt {
			waitForSlotsE2E(t, "the first signal", func() bool { return strings.Contains(readResumeE2E(t, resume.log), shutdownRequestedMessage) })
		}
	}
	output := resume.result(t, exitOK)
	if took := time.Since(forced); took > 10*time.Second {
		t.Errorf("the second signal ended the read after %s", took)
	}
	requireResumeE2EText(t, output, shutdownForcedMessage, "completed through verified Ready", "disposition=completed")
	f.assertStopped()
	f.assertDrainReady()
}
