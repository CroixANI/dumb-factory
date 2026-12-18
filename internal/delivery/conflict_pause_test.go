package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

// pausedRepair wires a repairEnv repairer for resuming after provider quota
// pauses: it records the waits and PR reads in the environment's action log
// and answers PR reads from snapFn.
type pausedRepair struct {
	*conflictRepairer
	env     *repairEnv
	waits   []string
	reads   int
	snapFn  func(read int) (runner.PRSnapshot, error)
	local   error
	waitErr error
}

func newPausedRepair(e *repairEnv, prURL string) *pausedRepair {
	p := &pausedRepair{conflictRepairer: e.repairer(prURL), env: e}
	p.snapFn = func(int) (runner.PRSnapshot, error) { return e.snapshot(context.Background(), p.repo, p.prURL) }
	p.provider = "claude"
	p.waitProvider = func(ctx context.Context, provider string) error {
		p.waits = append(p.waits, provider)
		e.log("wait")
		if p.waitErr != nil {
			return p.waitErr
		}
		return ctx.Err()
	}
	p.snapshot = func(context.Context, string, string) (runner.PRSnapshot, error) {
		p.reads++
		e.log("snapshot")
		return p.snapFn(p.reads)
	}
	p.verifyRepair = func(context.Context, string, string, string, string) error {
		e.log("verify-repair")
		return p.local
	}
	return p
}

func (p *pausedRepair) actions() string { return strings.Join(p.env.actions, ",") }

// TestRepairerResumesAfterQuotaWithoutSpendingBudget checks that repeated
// quota interruptions of one repair keep the single repair attempt, repeat
// only the interrupted coder call, and publish exactly once after the merge
// check against refreshed main.
func TestRepairerResumesAfterQuotaWithoutSpendingBudget(t *testing.T) {
	e := newRepairEnv(publishedSHA(0), publishedSHA(0))
	e.coderErrs = []error{quotaErr(time.Time{}), quotaErr(time.Time{}), skipped("claude", nil)}
	p := newPausedRepair(e, testPRURL)
	p.maxRepairs = 1

	if got := p.ensureClean(context.Background(), nil); got != gateRepaired {
		t.Fatalf("gate = %v (%s), want repaired", got, p.failure)
	}
	if p.repairs != 1 {
		t.Fatalf("repairs = %d, want 1: a quota pause must not spend an attempt", p.repairs)
	}
	want := "sync,check,snapshot," +
		"coder,wait,snapshot,verify-repair," +
		"coder,wait,snapshot,verify-repair," +
		"coder,wait,snapshot,verify-repair," +
		"coder,verify-resolution,sync,check,snapshot,push"
	if got := p.actions(); got != want {
		t.Fatalf("actions =\n%s\nwant\n%s", got, want)
	}
	if len(e.pushes) != 1 || len(p.waits) != 3 || p.waits[0] != "claude" {
		t.Fatalf("pushes=%v waits=%v", e.pushes, p.waits)
	}
	const note = "Resuming after a provider quota pause"
	if strings.Contains(e.coderPrompts[0], note) {
		t.Error("first attempt carries the continuation note")
	}
	for i, prompt := range e.coderPrompts[1:] {
		if !strings.Contains(prompt, note) || !strings.Contains(prompt, "Merge conflict repair (attempt 1/1)") ||
			!strings.Contains(prompt, "merge of `"+testBaseSHA+"`") || !strings.Contains(prompt, publishedSHA(0)+"..HEAD") {
			t.Errorf("attempt %d prompt is not a continuation of repair 1/1:\n%s", i+2, prompt)
		}
	}
	if p.pendingPush || p.deferPush {
		t.Error("pending push state left behind after publishing")
	}
}

// TestRepairerSkippedCallResumesWithoutContinuationNote checks that a call
// skipped before it started (provider already paused) changed nothing, so its
// retry uses the plain prompt.
func TestRepairerSkippedCallResumesWithoutContinuationNote(t *testing.T) {
	e := newRepairEnv(publishedSHA(0), publishedSHA(0))
	e.coderErrs = []error{skipped("claude", quotaErr(time.Time{}))}
	p := newPausedRepair(e, testPRURL)
	if got := p.ensureClean(context.Background(), nil); got != gateRepaired {
		t.Fatalf("gate = %v (%s)", got, p.failure)
	}
	if len(e.coderPrompts) != 2 || e.coderPrompts[0] != e.coderPrompts[1] || len(e.pushes) != 1 || p.repairs != 1 {
		t.Fatalf("prompts=%d pushes=%v repairs=%d", len(e.coderPrompts), e.pushes, p.repairs)
	}
}

// TestRepairerRecheckBeforePublishingFollowsRefreshedMain covers main
// advancing during the pause: the resumed resolution still conflicts with
// refreshed main, so it is not pushed; a second repair integrates the new main
// and only the final clean head is pushed, once, on top of the original
// published head.
func TestRepairerRecheckBeforePublishingFollowsRefreshedMain(t *testing.T) {
	// Heads: 0 published, 1 interrupted run, 2 resumed run (main advanced, so
	// it still conflicts), 3 second repair.
	e := newRepairEnv(publishedSHA(0), publishedSHA(0), publishedSHA(2))
	e.coderErrs = []error{quotaErr(time.Time{})}
	p := newPausedRepair(e, testPRURL)

	if got := p.ensureClean(context.Background(), nil); got != gateRepaired {
		t.Fatalf("gate = %v (%s), want repaired", got, p.failure)
	}
	want := "sync,check,snapshot," +
		"coder,wait,snapshot,verify-repair," +
		"coder,verify-resolution,sync,check,snapshot," +
		"coder,verify-resolution,sync,check,snapshot,push"
	if got := p.actions(); got != want {
		t.Fatalf("actions =\n%s\nwant\n%s", got, want)
	}
	if p.repairs != 2 || len(e.pushes) != 1 || p.head != publishedSHA(3) {
		t.Fatalf("repairs=%d pushes=%v head=%s", p.repairs, e.pushes, p.head)
	}

}

// TestRepairerResumedRepairHonorsBudget checks that the repair budget still
// bounds a resumed repair: attempts after the pause count, the pause itself
// does not.
func TestRepairerResumedRepairHonorsBudget(t *testing.T) {
	e := newRepairEnv(publishedSHA(0))
	for i := 0; i <= maxConflictRepairs+1; i++ {
		e.conflicts[publishedSHA(i)] = true
	}
	e.coderErrs = []error{quotaErr(time.Time{})}
	p := newPausedRepair(e, testPRURL)
	e.conflicts[publishedSHA(0)] = true

	if got := p.ensureClean(context.Background(), nil); got != gateFailed || p.failure != conflictRepairsExhausted {
		t.Fatalf("gate = %v (%s), want exhausted", got, p.failure)
	}
	if p.repairs != maxConflictRepairs || len(e.pushes) != 0 {
		t.Fatalf("repairs=%d pushes=%v, want %d repairs and nothing pushed", p.repairs, e.pushes, maxConflictRepairs)
	}
	// Runs: the interrupted one, its resumption and one per later attempt.
	if want := maxConflictRepairs + 1; len(e.coderPrompts) != want {
		t.Fatalf("coder runs = %d, want %d", len(e.coderPrompts), want)
	}
}

// TestRepairerStopsOnUnexpectedStateAfterPause covers every revalidation that
// must stop a paused repair without another coder run or any push.
func TestRepairerStopsOnUnexpectedStateAfterPause(t *testing.T) {
	cases := []struct {
		name   string
		setup  func(p *pausedRepair)
		result gateResult
		reason escalationReason
		ended  monitorOutcome
	}{
		{"PR merged", func(p *pausedRepair) {
			p.snapFn = func(int) (runner.PRSnapshot, error) { return snap("UNKNOWN", "MERGED", publishedSHA(0)), nil }
		}, gateEnded, "", monitorMerged},
		{"PR closed", func(p *pausedRepair) {
			p.snapFn = func(int) (runner.PRSnapshot, error) { return snap("UNKNOWN", "CLOSED", publishedSHA(0)), nil }
		}, gateEnded, "", monitorClosed},
		{"unexpected head", func(p *pausedRepair) {
			p.snapFn = func(int) (runner.PRSnapshot, error) { return snap("CONFLICTING", "OPEN", publishedSHA(5)), nil }
		}, gateFailed, conflictUnsafe, 0},
		{"different branch", func(p *pausedRepair) {
			p.snapFn = func(int) (runner.PRSnapshot, error) {
				s := snap("CONFLICTING", "OPEN", publishedSHA(0))
				s.HeadRefName = "feat/other"
				return s, nil
			}
		}, gateBlocked, prWriteBlocked, 0},
		{"fork head", func(p *pausedRepair) {
			p.snapFn = func(int) (runner.PRSnapshot, error) {
				s := snap("CONFLICTING", "OPEN", publishedSHA(0))
				s.SameRepo = false
				return s, nil
			}
		}, gateBlocked, prWriteBlocked, 0},
		{"hold added", func(p *pausedRepair) {
			p.snapFn = func(int) (runner.PRSnapshot, error) {
				s := snap("CONFLICTING", "OPEN", publishedSHA(0))
				s.Labels = []string{needsHumanReviewLabel}
				return s, nil
			}
		}, gateBlocked, prWriteBlocked, 0},
		{"local state diverged", func(p *pausedRepair) { p.local = errors.New("branch moved") }, gateFailed, conflictUnsafe, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newRepairEnv(publishedSHA(0), publishedSHA(0))
			e.coderErrs = []error{quotaErr(time.Time{})}
			p := newPausedRepair(e, testPRURL)
			c.setup(p)
			afterPause := p.snapFn
			p.snapFn = func(read int) (runner.PRSnapshot, error) {
				if read == 1 {
					return e.snapshot(context.Background(), p.repo, p.prURL)
				}
				return afterPause(read)
			}
			if got := p.ensureClean(context.Background(), nil); got != c.result || p.failure != c.reason || p.ended != c.ended {
				t.Fatalf("gate=%v failure=%q ended=%v, want %v %q %v", got, p.failure, p.ended, c.result, c.reason, c.ended)
			}
			if len(e.coderPrompts) != 1 || len(e.pushes) != 0 || p.pendingPush {
				t.Fatalf("coder runs=%d pushes=%v pending=%v", len(e.coderPrompts), e.pushes, p.pendingPush)
			}
		})
	}
}

// TestRepairerHeadChangesBeforePublishing checks the guard right before the
// deferred push: a head published outside the factory while the resumed
// repair finished is neither overwritten nor pushed over.
func TestRepairerHeadChangesBeforePublishing(t *testing.T) {
	e := newRepairEnv(publishedSHA(0), publishedSHA(0))
	e.coderErrs = []error{quotaErr(time.Time{})}
	p := newPausedRepair(e, testPRURL)
	e.onCoder = func(context.Context) {
		if len(e.coderPrompts) == 2 {
			e.remoteHead = publishedSHA(5)
		}
	}
	if got := p.ensureClean(context.Background(), nil); got != gateFailed || p.failure != conflictUnsafe {
		t.Fatalf("gate = %v (%s), want unsafe", got, p.failure)
	}
	if len(e.pushes) != 0 {
		t.Fatalf("pushed over an unexpected head: %v", e.pushes)
	}
}

func TestRepairerRejectsLocalHeadChangeAfterResolution(t *testing.T) {
	for _, tc := range []struct {
		name, prURL, expectedHead string
	}{
		{name: "before publication"},
		{name: "after quota pause", prURL: testPRURL, expectedHead: publishedSHA(0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newRepairEnv(publishedSHA(0), publishedSHA(0))
			r := e.repairer(tc.prURL)
			if tc.prURL != "" {
				e.coderErrs = []error{quotaErr(time.Time{})}
				r = newPausedRepair(e, tc.prURL).conflictRepairer
			}
			r.expectedHead = tc.expectedHead
			var verifiedHead string
			r.verifyResolution = func(_ context.Context, _, _, _, head string) error {
				verifiedHead = head
				e.head = publishedSHA(4)
				return nil
			}
			if got := r.ensureClean(context.Background(), nil); got != gateFailed || r.failure != conflictUnsafe {
				t.Fatalf("gate = %v (%s), want unsafe", got, r.failure)
			}
			if verifiedHead == "" || verifiedHead == e.head || r.head == e.head ||
				len(e.pushes) != 0 || r.expectedHead != tc.expectedHead || r.repairs != 1 {
				t.Fatalf("verified=%s checked=%s local=%s expected=%s pushes=%v repairs=%d",
					verifiedHead, r.head, e.head, r.expectedHead, e.pushes, r.repairs)
			}
		})
	}
}

// TestRepairerRetriesFailedRevalidation checks that a failed PR read after
// the pause is retried instead of abandoning the retained repair.
func TestRepairerRetriesFailedRevalidation(t *testing.T) {
	e := newRepairEnv(publishedSHA(0), publishedSHA(0))
	e.coderErrs = []error{quotaErr(time.Time{})}
	p := newPausedRepair(e, testPRURL)
	p.snapFn = func(read int) (runner.PRSnapshot, error) {
		if read == 2 || read == 3 {
			return runner.PRSnapshot{}, errors.New("gh unavailable")
		}
		return snap("CONFLICTING", "OPEN", publishedSHA(0)), nil
	}
	if got := p.ensureClean(context.Background(), nil); got != gateRepaired {
		t.Fatalf("gate = %v (%s)", got, p.failure)
	}
	if p.reads != 5 || len(e.sleeps) != 2 || len(e.pushes) != 1 || p.repairs != 1 {
		t.Fatalf("reads=%d sleeps=%v pushes=%v repairs=%d", p.reads, e.sleeps, e.pushes, p.repairs)
	}
}

// TestRepairerUnpublishedRevalidatesEligibility covers a repair before
// publication: the issue or milestone must stay eligible, a transient recheck
// error is retried and nothing is pushed or read from a PR.
func TestRepairerUnpublishedRevalidatesEligibility(t *testing.T) {
	t.Run("continues when still eligible", func(t *testing.T) {
		e := newRepairEnv(publishedSHA(0), publishedSHA(0))
		e.coderErrs = []error{quotaErr(time.Time{})}
		p := newPausedRepair(e, "")
		calls := 0
		p.revalidate = func(context.Context) error {
			calls++
			if calls == 1 {
				return errors.New("gh unavailable")
			}
			return nil
		}
		if got := p.ensureClean(context.Background(), nil); got != gateRepaired {
			t.Fatalf("gate = %v (%s)", got, p.failure)
		}
		if calls != 2 || p.reads != 0 || len(e.pushes) != 0 || p.repairs != 1 || len(e.coderPrompts) != 2 {
			t.Fatalf("revalidations=%d PR reads=%d pushes=%v repairs=%d coder=%d", calls, p.reads, e.pushes, p.repairs, len(e.coderPrompts))
		}
		if strings.Contains(p.actions(), "snapshot") {
			t.Fatalf("unpublished repair touched a PR: %s", p.actions())
		}
	})
	t.Run("stops when no longer eligible", func(t *testing.T) {
		e := newRepairEnv(publishedSHA(0), publishedSHA(0))
		e.coderErrs = []error{quotaErr(time.Time{})}
		p := newPausedRepair(e, "")
		cause := fmt.Errorf("%w: issue #7 is closed", errImplementationStale)
		p.revalidate = func(context.Context) error { return cause }
		if got := p.ensureClean(context.Background(), nil); got != gateFailed || p.failure != conflictIneligible || !errors.Is(p.staleErr, cause) {
			t.Fatalf("gate=%v failure=%q stale=%v", got, p.failure, p.staleErr)
		}
		if len(e.coderPrompts) != 1 {
			t.Fatalf("coder ran again for an ineligible issue: %d", len(e.coderPrompts))
		}
	})
}

// TestRepairerWithoutWaitingNeverEscalates checks --once semantics: a quota
// failure stops the repair without waiting, escalating or pushing.
func TestRepairerWithoutWaitingNeverEscalates(t *testing.T) {
	for _, tc := range []struct {
		err     error
		repairs int
	}{
		{quotaErr(time.Time{}), 1},
		{skipped("claude", nil), 0},
		{skipped("claude", quotaErr(time.Time{})), 0},
	} {
		e := newRepairEnv(publishedSHA(0), publishedSHA(0))
		e.coderErrs = []error{tc.err}
		r := e.repairer(testPRURL)
		if got := r.ensureClean(context.Background(), nil); got != gatePaused || r.failure != "" {
			t.Fatalf("gate = %v (%q), want paused without a failure reason", got, r.failure)
		}
		if r.repairs != tc.repairs || len(e.coderPrompts) != 1 || len(e.pushes) != 0 || len(e.sleeps) != 0 {
			t.Fatalf("err=%v repairs=%d want=%d coder=%d pushes=%v sleeps=%v", tc.err, r.repairs, tc.repairs, len(e.coderPrompts), e.pushes, e.sleeps)
		}
	}
}

// TestRepairerCanceledDuringQuotaPause checks that shutdown during the wait
// stops the repair without a coder run, revalidation or write.
func TestRepairerCanceledDuringQuotaPause(t *testing.T) {
	e := newRepairEnv(publishedSHA(0), publishedSHA(0))
	e.coderErrs = []error{quotaErr(time.Time{})}
	p := newPausedRepair(e, testPRURL)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p.waitProvider = func(ctx context.Context, _ string) error {
		cancel()
		return ctx.Err()
	}
	if got := p.ensureClean(ctx, nil); got != gateCanceled {
		t.Fatalf("gate = %v, want canceled", got)
	}
	if len(e.coderPrompts) != 1 || len(e.pushes) != 0 || p.reads != 1 {
		t.Fatalf("coder=%d pushes=%v reads=%d", len(e.coderPrompts), e.pushes, p.reads)
	}
}

// TestRepairerResumesThroughSharedPause runs the repair with the real gate
// and coordinator: the coder's quota failure pauses the provider, the repair
// waits for the reset and the repeated coder call is the recovery probe.
func TestRepairerResumesThroughSharedPause(t *testing.T) {
	clock := &resetClock{now: time.Date(2026, 12, 16, 21, 37, 0, 0, time.UTC)}
	pc := runner.NewPauseCoordinator(runner.PauseOptions{Clock: clock, Logger: discardLogger()})
	gate := newProviderGate(pc, clock, false, "claude", discardLogger())
	reset := clock.Now().Add(time.Hour)

	e := newRepairEnv(publishedSHA(0), publishedSHA(0))
	e.coderErrs = []error{quotaErr(reset)}
	r := e.repairer(testPRURL)
	r.newCoder = func(int) runner.Coder {
		return gatedCoder{gate: gate, inner: repairCoder{e}, provider: "claude", role: roleConflict}
	}
	r.snapshot = func(context.Context, string, string) (runner.PRSnapshot, error) {
		return snap("CONFLICTING", "OPEN", publishedSHA(0)), nil
	}
	r.resumeAfterPause(gate, nil)
	if r.waitProvider == nil || r.provider != "claude" {
		t.Fatalf("resumeAfterPause did not enable waiting: provider=%q", r.provider)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan gateResult, 1)
	go func() { done <- r.ensureClean(ctx, nil) }()

	waitFor(t, "provider pause", func() bool { return pc.Status("claude").Paused })
	select {
	case got := <-done:
		t.Fatalf("repair finished during the pause with %v", got)
	case <-time.After(20 * time.Millisecond):
	}
	clock.advance(reset)

	if got := <-done; got != gateRepaired {
		t.Fatalf("gate = %v (%s), want repaired", got, r.failure)
	}
	if r.repairs != 1 || len(e.pushes) != 1 || len(e.coderPrompts) != 2 {
		t.Fatalf("repairs=%d pushes=%v coder=%d", r.repairs, e.pushes, len(e.coderPrompts))
	}
	if pc.Status("claude").Paused {
		t.Error("successful resumed repair did not lift the pause")
	}
}

// TestResumeAfterPauseModes checks the repairer wiring: only a continuous
// gate enables waiting.
func TestResumeAfterPauseModes(t *testing.T) {
	if r := (&conflictRepairer{}).resumeAfterPause(nil, nil); r.waitProvider != nil {
		t.Error("a nil gate enabled waiting")
	}
	if r := (&conflictRepairer{}).resumeAfterPause(newProviderGate(nil, nil, true, "claude", discardLogger()), nil); r.waitProvider != nil {
		t.Error("--once enabled waiting")
	}
	called := false
	r := (&conflictRepairer{}).resumeAfterPause(newProviderGate(nil, nil, false, "claude", discardLogger()),
		func(context.Context) error { called = true; return nil })
	if r.waitProvider == nil || r.provider != "claude" || r.revalidate == nil {
		t.Fatalf("continuous gate: %+v", r)
	}
	_ = r.revalidate(context.Background())
	if !called {
		t.Error("revalidate was not kept")
	}
}

// TestResolvePublishedConflictAcrossPause checks the Draft handling around a
// paused repair of a published PR: the PR returns to Draft once, the paused
// repair is not restarted and pushes once, and a PR that ends during the pause
// is left untouched.
func TestResolvePublishedConflictAcrossPause(t *testing.T) {
	t.Run("resumes with one Draft transition and one push", func(t *testing.T) {
		e := newRepairEnv(publishedSHA(0), publishedSHA(0))
		e.coderErrs = []error{quotaErr(time.Time{}), quotaErr(time.Time{})}
		p := newPausedRepair(e, testPRURL)
		drafts := 0
		draft := func(context.Context, string, string) error { drafts++; e.draft = true; e.log("draft"); return nil }
		action := resolvePublishedConflict(context.Background(), discardLogger(), p.conflictRepairer,
			true, draft, func() *reviewLoop { return nil })
		if action.stop || action.head != publishedSHA(3) {
			t.Fatalf("action = %+v", action)
		}
		if drafts != 1 || len(e.pushes) != 1 || p.repairs != 1 {
			t.Fatalf("drafts=%d pushes=%v repairs=%d", drafts, e.pushes, p.repairs)
		}
	})
	for _, c := range []struct {
		state   string
		outcome monitorOutcome
	}{{"MERGED", monitorMerged}, {"CLOSED", monitorClosed}} {
		t.Run("PR "+strings.ToLower(c.state)+" during the pause", func(t *testing.T) {
			e := newRepairEnv(publishedSHA(0), publishedSHA(0))
			e.coderErrs = []error{quotaErr(time.Time{})}
			p := newPausedRepair(e, testPRURL)
			p.snapFn = func(read int) (runner.PRSnapshot, error) {
				if read == 1 {
					return e.snapshot(context.Background(), p.repo, p.prURL)
				}
				return snap("UNKNOWN", c.state, publishedSHA(0)), nil
			}
			action := resolvePublishedConflict(context.Background(), discardLogger(), p.conflictRepairer,
				false, nil, nil)
			if !action.stop || action.outcome != c.outcome || action.escalate != "" || len(e.pushes) != 0 {
				t.Fatalf("action=%+v pushes=%v", action, e.pushes)
			}
		})
	}
	t.Run("unexpected head asks for a human", func(t *testing.T) {
		e := newRepairEnv(publishedSHA(0), publishedSHA(0))
		e.coderErrs = []error{quotaErr(time.Time{})}
		p := newPausedRepair(e, testPRURL)
		p.waitProvider = func(context.Context, string) error {
			e.remoteHead = publishedSHA(5)
			return nil
		}
		action := resolvePublishedConflict(context.Background(), discardLogger(), p.conflictRepairer,
			false, nil, nil)
		if !action.stop || action.outcome != monitorEscalated || action.escalate != conflictUnsafe || len(e.pushes) != 0 {
			t.Fatalf("action = %+v", action)
		}
	})
	t.Run("--once leaves the PR as it is", func(t *testing.T) {
		e := newRepairEnv(publishedSHA(0), publishedSHA(0))
		e.coderErrs = []error{quotaErr(time.Time{})}
		action := resolvePublishedConflict(context.Background(), discardLogger(), e.repairer(testPRURL),
			false, nil, nil)
		if !action.stop || action.outcome != monitorEscalated || action.escalate != "" {
			t.Fatalf("action = %+v, want a stop without escalation", action)
		}
	})
}

func TestArchiveMonitorVerifiesMergeDuringRepairPause(t *testing.T) {
	pr := testArchivePR(testPRURL, 2)
	open := snap("CONFLICTING", "OPEN", pr.HeadSHA)
	open.HeadRefName = pr.Branch
	open.MilestoneNumber = pr.MilestoneNumber
	open.URLVerified = true
	for _, tc := range []struct {
		name             string
		change           func(*runner.PRSnapshot)
		confirmationOpen bool
		readError        bool
		cancelOnRetry    bool
		want             monitorOutcome
	}{
		{name: "verified merge", want: monitorMerged},
		{name: "different SHA merged", want: monitorEscalated,
			change: func(s *runner.PRSnapshot) { s.HeadSHA = publishedSHA(1) }},
		{name: "milestone changed before merge", want: monitorEscalated,
			change: func(s *runner.PRSnapshot) { s.MilestoneNumber++ }},
		{name: "merge unconfirmed", confirmationOpen: true, want: monitorEscalated},
		{name: "retry transient confirmation error", readError: true, want: monitorMerged},
		{name: "cancel during confirmation backoff", readError: true, cancelOnRetry: true, want: monitorCanceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			merged := open
			merged.State = "MERGED"
			if tc.change != nil {
				tc.change(&merged)
			}
			e := newRepairEnv(pr.HeadSHA, pr.HeadSHA)
			e.coderErrs = []error{quotaErr(time.Time{})}
			p := newPausedRepair(e, pr.URL)
			p.branch = pr.Branch
			p.snapFn = func(read int) (runner.PRSnapshot, error) {
				if read == 1 {
					return open, nil
				}
				return merged, nil
			}
			confirmation := merged
			if tc.confirmationOpen {
				confirmation = open
			}
			s := &scriptedMonitor{snaps: []runner.PRSnapshot{open, confirmation}}
			wantReads, wantSleeps := 2, 0
			if tc.readError {
				s.errs = []error{nil, errors.New("gh: 502")}
				s.snaps = []runner.PRSnapshot{open, {}, confirmation}
				wantReads, wantSleeps = 3, 1
			}
			m := s.monitor(pr.HeadSHA)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancelOnRetry {
				sleep := m.sleep
				m.sleep = func(ctx context.Context, d time.Duration) error {
					cancel()
					return sleep(ctx, d)
				}
				wantReads = 2
			}
			m.branch = pr.Branch
			m.validateSnapshot = func(snap runner.PRSnapshot) error {
				return verifyArchiveSnapshot(pr, snap, m.state.expectedHead)
			}
			s.action = func(_ int, _ runner.PRSnapshot) conflictAction {
				p.prRepairState = m.state
				return resolvePublishedConflict(ctx, discardLogger(), p.conflictRepairer, false, nil, nil)
			}

			if got := m.run(ctx); got != tc.want {
				t.Errorf("outcome = %v, want %v", got, tc.want)
			}
			if s.reads != wantReads || len(s.sleeps) != wantSleeps || s.conflicts != 1 || p.reads != 2 || len(p.waits) != 1 ||
				len(e.coderPrompts) != 1 || len(e.pushes) != 0 || len(s.reports) != 0 {
				t.Errorf("monitor reads=%d, sleeps=%v, conflicts=%d, reports=%v, repair actions=%s",
					s.reads, s.sleeps, s.conflicts, s.reports, p.actions())
			}
		})
	}
}

// TestReviewLoopConflictRepairAcrossPause checks the repair inside the review
// loop: a quota pause during the conflict repair keeps the round, posts no
// extra comment, leaves the repair budget alone and then reviews the pushed
// head.
func TestReviewLoopConflictRepairAcrossPause(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
	gh := &fakeGH{}
	l := newTestLoop(t, 3, rev, successCoder(), gh)
	e := newRepairEnv(publishedSHA(0), publishedSHA(0))
	e.coderErrs = []error{quotaErr(time.Time{})}
	e.nextHead = func(int) string { return publishedSHA(1) }
	p := newPausedRepair(e, l.prURL)
	p.push = func(ctx context.Context, repo, workDir, branch, head string, logger *slog.Logger) (string, error) {
		e.log("push")
		return gh.push(ctx, repo, workDir, branch, head, logger)
	}
	e.draft, p.draft = true, true
	l.conflicts = p.conflictRepairer

	if got := l.run(context.Background()); got != reviewApproved {
		t.Fatalf("outcome = %v, want approved", got)
	}
	if rev.calls != 1 || len(gh.pushes) != 1 || len(gh.labels) != 0 || gh.readies != 1 || p.repairs != 1 {
		t.Fatalf("reviews=%d pushes=%v labels=%v readies=%d repairs=%d", rev.calls, gh.pushes, gh.labels, gh.readies, p.repairs)
	}
	if len(gh.comments) != 1 || !strings.Contains(gh.comments[0], "round 1/3") || !strings.Contains(gh.comments[0], publishedSHA(1)) {
		t.Fatalf("comments = %q", gh.comments)
	}
}

// TestReviewLoopConflictGateOutcomes maps the quota outcomes of the conflict
// gate to review outcomes without writing to the PR.
func TestReviewLoopConflictGateOutcomes(t *testing.T) {
	cases := []struct {
		name  string
		setup func(e *repairEnv) *conflictRepairer
		want  reviewOutcome
	}{
		{"--once", func(e *repairEnv) *conflictRepairer { return e.repairer(testPRURL) }, reviewPaused},
		{"merged", func(e *repairEnv) *conflictRepairer {
			p := newPausedRepair(e, testPRURL)
			p.snapFn = func(int) (runner.PRSnapshot, error) { return snap("UNKNOWN", "MERGED", publishedSHA(0)), nil }
			return p.conflictRepairer
		}, reviewMerged},
		{"closed", func(e *repairEnv) *conflictRepairer {
			p := newPausedRepair(e, testPRURL)
			p.snapFn = func(int) (runner.PRSnapshot, error) { return snap("UNKNOWN", "CLOSED", publishedSHA(0)), nil }
			return p.conflictRepairer
		}, reviewClosed},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rev := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
			gh := &fakeGH{}
			l := newTestLoop(t, 3, rev, successCoder(), gh)
			e := newRepairEnv(publishedSHA(0), publishedSHA(0))
			e.coderErrs = []error{quotaErr(time.Time{})}
			l.conflicts = c.setup(e)
			if got := l.run(context.Background()); got != c.want {
				t.Fatalf("outcome = %v, want %v", got, c.want)
			}
			if rev.calls != 0 || len(gh.comments) != 0 || len(gh.labels) != 0 || len(gh.pushes) != 0 || gh.readies != 0 {
				t.Fatalf("wrote to the PR: reviews=%d comments=%q labels=%v pushes=%v readies=%d",
					rev.calls, gh.comments, gh.labels, gh.pushes, gh.readies)
			}
		})
	}
}

// TestPublishedRepairResumesInRetainedWorktree covers the idle and archive
// path: the repair of a PR without a worker waits inside publishedRepair, so
// the worktree is kept for the whole pause and released once, the repair
// budget is recorded without the pause and the push happens once.
func TestPublishedRepairResumesInRetainedWorktree(t *testing.T) {
	e := newRepairEnv(publishedSHA(0), publishedSHA(0))
	e.coderErrs = []error{quotaErr(time.Time{})}
	p, calls := fakePublished(e, false, nil, publishedSHA(0))
	var pr *pausedRepair
	newRepairer := p.newRepairer
	s := snap("CONFLICTING", "OPEN", publishedSHA(0))
	s.HeadRefName = github.ArchiveBranchName(5)
	s.MilestoneNumber = 5
	archiveSnap := s
	p.newRepairer = func(dir, branch, prURL, subject, wp string, logger *slog.Logger) *conflictRepairer {
		r := newRepairer(dir, branch, prURL, subject, wp, logger)
		pr = newPausedRepair(e, prURL)
		pr.branch = r.branch
		pr.snapFn = func(int) (runner.PRSnapshot, error) { return archiveSnap, nil }
		pr.waitProvider = func(context.Context, string) error {
			*calls = append(*calls, "wait")
			return nil
		}
		return pr.conflictRepairer
	}
	state := &prRepairState{}
	action, err := p.repair(context.Background(), s, state)
	if err != nil || action.stop || action.head != publishedSHA(2) {
		t.Fatalf("action=%+v err=%v", action, err)
	}
	if got, want := strings.Join(*calls, ","), "prepare:"+s.HeadRefName+",wait,release"; got != want {
		t.Fatalf("calls = %s, want %s (worktree kept during the pause)", got, want)
	}
	if len(e.pushes) != 1 || state.repairs != 1 {
		t.Fatalf("pushes=%v repairs recorded=%d, want 1 push and 1 repair", e.pushes, state.repairs)
	}
}

// TestArchiveRepairRevalidator maps the archive recheck after a pause to the
// repairer's revalidation.
func TestArchiveRepairRevalidator(t *testing.T) {
	if archiveRepairRevalidator(nil) != nil {
		t.Fatal("a nil recheck must skip revalidation")
	}
	plan := func(p ArchiveResumePlan, err error) func(context.Context) error {
		return archiveRepairRevalidator(func(context.Context) (ArchiveResumePlan, error) { return p, err })
	}
	if err := plan(ArchiveResumePlan{Changes: []string{"c"}}, nil)(context.Background()); err != nil {
		t.Fatalf("eligible archive: %v", err)
	}
	for name, run := range map[string]func(context.Context) error{
		"open PR":    plan(ArchiveResumePlan{OpenPR: testArchivePR("https://github.com/o/r/pull/3", 2), Changes: []string{"c"}}, nil),
		"nothing":    plan(ArchiveResumePlan{}, nil),
		"ineligible": plan(ArchiveResumePlan{}, errMilestoneIneligible),
	} {
		if err := run(context.Background()); !errors.Is(err, errImplementationStale) {
			t.Errorf("%s: err = %v, want stale", name, err)
		}
	}
	if err := plan(ArchiveResumePlan{}, errMilestoneIneligible)(context.Background()); !errors.Is(err, errMilestoneIneligible) {
		t.Errorf("the cause is lost: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := plan(ArchiveResumePlan{}, errors.New("x"))(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled recheck: %v", err)
	}
}
