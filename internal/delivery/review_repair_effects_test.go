package delivery

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/git"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

// repairHarness is a recorded review loop whose conflict gate pushes through the
// fake GitHub. The record found right before each repair push and the head
// that push was pinned to are kept for the assertions.
type repairHarness struct {
	t      *testing.T
	rl     *recordedLoop
	w      *commentWorld
	e      *repairEnv
	r      *conflictRepairer
	rev    *fakeReviewer
	pinned []string
	atPush []store.ReviewRecord
	// override, when set, replaces the push after it was observed.
	override func(call int, head string) (string, error)
}

func newRepairHarness(t *testing.T, maxRounds int, rev *fakeReviewer) *repairHarness {
	t.Helper()
	rl, w := newMarkedLoop(t, maxRounds, rev, successCoder())
	e := newRepairEnv(publishedSHA(0))
	h := &repairHarness{t: t, rl: rl, w: w, e: e, rev: rev}
	h.use(e.repairer(rl.prURL), func(int, string) bool { return false })
	return h
}

// use installs r as the loop's conflict gate; conflicts says which merge check
// (1-based call, head) finds a conflict.
func (h *repairHarness) use(r *conflictRepairer, conflicts func(call int, head string) bool) {
	h.r = r
	r.push = func(ctx context.Context, repo, workDir, branch, head string, logger *slog.Logger) (string, error) {
		h.pinned = append(h.pinned, head)
		rec, err := h.rl.recs.Load(9)
		if err != nil {
			rec = store.ReviewRecord{}
		}
		h.atPush = append(h.atPush, rec)
		if h.override != nil {
			return h.override(len(h.pinned), head)
		}
		sha, err := h.w.gh.push(ctx, repo, workDir, branch, head, logger)
		if err == nil {
			h.e.remoteHead = sha
		}
		return sha, err
	}
	calls := 0
	r.check = func(_ context.Context, _, _, head string) (git.MergeCheck, error) {
		calls++
		return git.MergeCheck{BaseSHA: testBaseSHA, HeadSHA: head, Conflict: conflicts(calls, head)}, nil
	}
	h.e.draft, r.draft = true, true
	h.rl.conflicts = r
}

// trace is every action of the fake host and GitHub, in order.
func (h *repairHarness) trace() string {
	return strings.Join(h.e.actions, ",") + "|" + strings.Join(h.w.gh.actionLog, ",")
}

func repairEffect(round int, previous, head string, state store.ReviewEffectState) store.ReviewEffect {
	return store.ReviewEffect{
		Key: "repair:" + previous + ":" + head, Kind: store.ReviewEffectPush, State: state,
		Round: round, HeadSHA: previous, Target: head,
	}
}

func (h *repairHarness) assertGateLocal() {
	h.t.Helper()
	if h.r.onPush != nil {
		h.t.Error("the repair push hook outlived its gate")
	}
}

// TestReviewRepairBeforeFirstRoundIsRecorded follows a verified conflict repair
// before any review: its intent creates the record at the pre-repair head
// before the push, the push is pinned to the intended head, the exact success
// confirms it, and the first reviewer start already holds the new head.
func TestReviewRepairBeforeFirstRoundIsRecorded(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
	h := newRepairHarness(t, 3, rev)
	h.use(h.r, func(call int, _ string) bool { return call == 1 })
	var atStart store.ReviewRecord
	rev.onCall = func() {
		h.assertGateLocal()
		atStart = h.rl.load(t)
	}

	if got := h.rl.run(context.Background()); got != reviewApproved {
		t.Fatalf("outcome = %v, want approved", got)
	}
	head, repaired := publishedSHA(0), publishedSHA(1)
	if len(h.atPush) != 1 || len(h.pinned) != 1 || h.pinned[0] != repaired {
		t.Fatalf("pushes = %d, pinned = %q; want one push pinned to %s", len(h.atPush), h.pinned, repaired)
	}
	wantPhase(t, "before the repair push", h.atPush[0], store.ReviewPhaseReview, 1, head, "")
	wantEffects(t, "before the repair push", h.atPush[0], repairEffect(1, head, repaired, store.ReviewEffectPending))
	if h.atPush[0].Revision != 1 || h.atPush[0].MaxRounds != 3 || h.atPush[0].Verdict != nil {
		t.Errorf("intent record = %+v, want revision 1, budget 3, no verdict", h.atPush[0])
	}
	wantPhase(t, "first reviewer start", atStart, store.ReviewPhaseReview, 1, repaired, "")
	wantEffects(t, "first reviewer start", atStart, repairEffect(1, head, repaired, store.ReviewEffectConfirmed))
	if atStart.Revision != 3 {
		t.Errorf("reviewer start revision = %d, want 3: the confirmation was not saved before it", atStart.Revision)
	}
	if h.rl.warnings() != 0 || len(h.w.gh.pushes) != 1 || h.w.gh.readies != 1 {
		t.Errorf("warnings = %d, pushes = %v, readies = %d:\n%s", h.rl.warnings(), h.w.gh.pushes, h.w.gh.readies, logText(h.rl.logs))
	}
	h.assertGateLocal()
	h.rl.assertRetired(t)
}

// TestReviewRepairAfterApprovalNeverAuthorizesTheNewHead repairs a conflict
// after an approval inside the same round. The approval and its comment stay
// bound to the old head, the repair is a separate effect, and the same round
// restarts on the new head without the approval before anything is promoted.
func TestReviewRepairAfterApprovalNeverAuthorizesTheNewHead(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{approve(), approve()}}
	h := newRepairHarness(t, 3, rev)
	var afterPush, atSecondStart, atReady store.ReviewRecord
	reviewsAtReady := 0
	h.use(h.r, func(call int, _ string) bool {
		if call == 3 {
			afterPush = h.rl.load(t)
		}
		return call == 2
	})
	rev.onCall = func() {
		h.assertGateLocal()
		if rev.calls == 2 {
			atSecondStart = h.rl.load(t)
		}
	}
	ready := h.rl.ready
	h.rl.ready = func(ctx context.Context, repo, prURL string) error {
		reviewsAtReady, atReady = rev.calls, h.rl.load(t)
		return ready(ctx, repo, prURL)
	}

	if got := h.rl.run(context.Background()); got != reviewApproved {
		t.Fatalf("outcome = %v, want approved", got)
	}
	old, repaired := publishedSHA(0), publishedSHA(1)
	m1, m2 := roundMarker(ReviewMarkerReview, 1, 0), roundMarker(ReviewMarkerReview, 1, 1)
	comment1 := commentEffect(t, m1, store.ReviewEffectConfirmed, "IC_1")

	wantPhase(t, "before the repair push", h.atPush[0], store.ReviewPhaseVerdict, 1, old, "")
	wantEffects(t, "before the repair push", h.atPush[0], comment1, repairEffect(1, old, repaired, store.ReviewEffectPending))
	if v := h.atPush[0].Verdict; v == nil || v.Verdict != store.ReviewVerdictApprove {
		t.Errorf("the approval of the old head must stay in the record until the new start: %+v", v)
	}
	// Confirmed, but the record still describes the old head: nothing says the
	// approval covers the repaired one.
	wantPhase(t, "after the repair push", afterPush, store.ReviewPhaseVerdict, 1, old, "")
	wantEffects(t, "after the repair push", afterPush, comment1, repairEffect(1, old, repaired, store.ReviewEffectConfirmed))
	wantPhase(t, "second start", atSecondStart, store.ReviewPhaseReview, 1, repaired, "")
	wantEffects(t, "second start", atSecondStart, comment1, repairEffect(1, old, repaired, store.ReviewEffectConfirmed))
	if atSecondStart.Verdict != nil {
		t.Errorf("the repaired head inherited the approval: %+v", atSecondStart.Verdict)
	}
	wantEffects(t, "at Ready", atReady, comment1, repairEffect(1, old, repaired, store.ReviewEffectConfirmed),
		commentEffect(t, m2, store.ReviewEffectConfirmed, "IC_2"), readyEffect(1, repaired, store.ReviewEffectPending))
	if atReady.Phase != store.ReviewPhaseApproved || atReady.HeadSHA != repaired {
		t.Errorf("at Ready: phase %s head %s, want the approval of the repaired head", atReady.Phase, atReady.HeadSHA)
	}
	if reviewsAtReady != 2 || len(h.pinned) != 1 || h.pinned[0] != repaired || h.rl.warnings() != 0 {
		t.Errorf("reviews at Ready = %d, pinned = %q, warnings = %d", reviewsAtReady, h.pinned, h.rl.warnings())
	}
	h.rl.assertRetired(t)
}

// TestReviewRepairsInOneGateAreChained records two repairs of one gate: each
// intent continues from the head the previous confirmed push published, and the
// first confirmation survives into the second record.
func TestReviewRepairsInOneGateAreChained(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
	h := newRepairHarness(t, 3, rev)
	h.use(h.r, func(_ int, head string) bool { return head == publishedSHA(0) || head == publishedSHA(1) })
	var atStart store.ReviewRecord
	rev.onCall = func() { atStart = h.rl.load(t) }

	if got := h.rl.run(context.Background()); got != reviewApproved {
		t.Fatalf("outcome = %v, want approved", got)
	}
	s0, s1, s2 := publishedSHA(0), publishedSHA(1), publishedSHA(2)
	if len(h.atPush) != 2 || h.pinned[0] != s1 || h.pinned[1] != s2 {
		t.Fatalf("pinned = %q, records = %d; want pushes pinned to %s then %s", h.pinned, len(h.atPush), s1, s2)
	}
	wantEffects(t, "first push", h.atPush[0], repairEffect(1, s0, s1, store.ReviewEffectPending))
	wantPhase(t, "second push", h.atPush[1], store.ReviewPhaseReview, 1, s0, "")
	wantEffects(t, "second push", h.atPush[1], repairEffect(1, s0, s1, store.ReviewEffectConfirmed), repairEffect(1, s1, s2, store.ReviewEffectPending))
	wantPhase(t, "reviewer start", atStart, store.ReviewPhaseReview, 1, s2, "")
	wantEffects(t, "reviewer start", atStart, repairEffect(1, s0, s1, store.ReviewEffectConfirmed), repairEffect(1, s1, s2, store.ReviewEffectConfirmed))
	if h.rl.warnings() != 0 || len(h.w.gh.pushes) != 2 {
		t.Errorf("warnings = %d, pushes = %v", h.rl.warnings(), h.w.gh.pushes)
	}
	h.rl.assertRetired(t)
}

// TestReviewDeferredRepairPushAfterQuotaIsRecordedAtThePush checks that a
// repair resolved locally after a provider pause writes no record until the
// push that follows the recheck, and then records the published head and the
// verified resolution once.
func TestReviewDeferredRepairPushAfterQuotaIsRecordedAtThePush(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
	h := newRepairHarness(t, 3, rev)
	h.e.coderErrs = []error{quotaErr(time.Time{})}
	h.e.nextHead = func(int) string { return publishedSHA(1) }
	p := newPausedRepair(h.e, h.rl.prURL)
	h.use(p.conflictRepairer, func(call int, _ string) bool { return call == 1 })
	var missingAtCoder []bool
	h.e.onCoder = func(context.Context) {
		_, err := h.rl.recs.Load(9)
		missingAtCoder = append(missingAtCoder, errors.Is(err, store.ErrReviewRecordMissing))
	}

	if got := h.rl.run(context.Background()); got != reviewApproved {
		t.Fatalf("outcome = %v, want approved", got)
	}
	if len(missingAtCoder) != 2 || !missingAtCoder[0] || !missingAtCoder[1] {
		t.Errorf("a record was written before the deferred push: coder runs saw missing = %v", missingAtCoder)
	}
	s0, s1 := publishedSHA(0), publishedSHA(1)
	if len(h.atPush) != 1 || h.pinned[0] != s1 {
		t.Fatalf("pushes = %d, pinned = %q", len(h.atPush), h.pinned)
	}
	wantPhase(t, "deferred push", h.atPush[0], store.ReviewPhaseReview, 1, s0, "")
	wantEffects(t, "deferred push", h.atPush[0], repairEffect(1, s0, s1, store.ReviewEffectPending))
	if h.rl.warnings() != 0 || len(h.w.gh.pushes) != 1 || p.pendingPush {
		t.Errorf("warnings = %d, pushes = %v, pending = %v", h.rl.warnings(), h.w.gh.pushes, p.pendingPush)
	}
	h.rl.assertRetired(t)
}

// TestReviewRepairAfterDeveloperFixIsADistinctEffect pushes a Developer fix and
// then repairs a conflict at the gate of the next round. The repair continues
// from the confirmed fix commit under its own key, in the record of the round
// that pushed the fix, and the next round starts clean.
func TestReviewRepairAfterDeveloperFixIsADistinctEffect(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}
	h := newRepairHarness(t, 3, rev)
	h.e.nextHead = func(int) string { return publishedSHA(2) }
	h.use(h.r, func(_ int, head string) bool { return head == publishedSHA(1) })
	fixPush := h.rl.push
	h.rl.push = func(ctx context.Context, repo, workDir, branch, expected string, l *slog.Logger) (string, error) {
		sha, err := fixPush(ctx, repo, workDir, branch, expected, l)
		if err == nil {
			h.e.head, h.e.remoteHead = sha, sha
		}
		return sha, err
	}
	var atRoundTwo store.ReviewRecord
	rev.onCall = func() {
		if rev.calls == 2 {
			atRoundTwo = h.rl.load(t)
		}
	}

	if got := h.rl.run(context.Background()); got != reviewApproved {
		t.Fatalf("outcome = %v, want approved", got)
	}
	s0, s1, s2 := publishedSHA(0), publishedSHA(1), publishedSHA(2)
	fix := pushEffect(1, s0, s1, store.ReviewEffectConfirmed)
	comment := commentEffect(t, roundMarker(ReviewMarkerReview, 1, 0), store.ReviewEffectConfirmed, "IC_1")
	if len(h.atPush) != 1 || h.pinned[0] != s2 {
		t.Fatalf("pinned = %q, records = %d", h.pinned, len(h.atPush))
	}
	wantPhase(t, "repair push", h.atPush[0], store.ReviewPhasePush, 1, s0, s1)
	wantEffects(t, "repair push", h.atPush[0], comment, fix, repairEffect(1, s1, s2, store.ReviewEffectPending))
	wantPhase(t, "round 2 start", atRoundTwo, store.ReviewPhaseReview, 2, s2, "")
	wantEffects(t, "round 2 start", atRoundTwo)
	if h.rl.warnings() != 0 || len(h.w.gh.pushes) != 2 {
		t.Errorf("warnings = %d, pushes = %v", h.rl.warnings(), h.w.gh.pushes)
	}
	h.rl.assertRetired(t)
}

// TestReviewRepairCheckpointStaysInsideTheGate runs the same repairer after the
// review ended with the record kept: a later repair (merge monitoring and
// conflict resume use it) pushes without touching the record.
func TestReviewRepairCheckpointStaysInsideTheGate(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}
	h := newRepairHarness(t, 1, rev)
	conflict := false
	h.use(h.r, func(call int, _ string) bool { return call == 1 || conflict })

	if got := h.rl.run(context.Background()); got != reviewEscalated {
		t.Fatalf("outcome = %v, want escalated", got)
	}
	before := h.rl.load(t)
	h.assertGateLocal()
	conflict = true
	h.e.nextHead = func(int) string { return publishedSHA(7) }
	h.r.repairs = 0
	if got := h.r.ensureClean(context.Background(), func(context.Context) escalationReason { return "" }); got == gateClean {
		t.Fatalf("gate = %v, want a repair", got)
	}
	if len(h.pinned) != 2 || h.pinned[1] != publishedSHA(7) {
		t.Fatalf("the later repair did not push: %q", h.pinned)
	}
	after := h.rl.load(t)
	if after.Revision != before.Revision || len(after.Effects) != len(before.Effects) || h.rl.warnings() != 0 {
		t.Errorf("a repair outside the gate changed the record: revision %d -> %d, effects %d -> %d, warnings %d",
			before.Revision, after.Revision, len(before.Effects), len(after.Effects), h.rl.warnings())
	}
}

// TestReviewRepairRecordingAddsNoIO runs one repair with and without a
// checkpoint: the fake host and GitHub see exactly the same actions, so the
// records add no read, no write and no push.
func TestReviewRepairRecordingAddsNoIO(t *testing.T) {
	run := func(record bool) (*repairHarness, reviewOutcome) {
		rev := &fakeReviewer{results: []*runner.ReviewResult{approve(), approve()}}
		h := newRepairHarness(t, 3, rev)
		h.use(h.r, func(call int, _ string) bool { return call == 1 || call == 3 })
		h.e.nextHead = func(n int) string { return publishedSHA(n) }
		if !record {
			h.rl.checkpoint = nil
		}
		return h, h.rl.run(context.Background())
	}
	plain, plainOutcome := run(false)
	recorded, outcome := run(true)
	if outcome != plainOutcome || outcome != reviewApproved {
		t.Fatalf("outcomes = %v and %v, want both approved", outcome, plainOutcome)
	}
	if recorded.trace() != plain.trace() || len(recorded.pinned) != 2 || len(plain.pinned) != 2 {
		t.Errorf("recording changed the actions:\nrecorded %s\nplain    %s", recorded.trace(), plain.trace())
	}
}

// TestReviewRepairFailuresKeepTheIntentAndTheOrdinaryOutcome breaks the repair
// push in each way that cannot be proven: the intent stays pending, recording
// stops with one fixed-text warning, and the review ends exactly as it does
// without records.
func TestReviewRepairFailuresKeepTheIntentAndTheOrdinaryOutcome(t *testing.T) {
	s0, s1 := publishedSHA(0), publishedSHA(1)
	for _, tc := range []struct {
		name     string
		override func(cancel context.CancelFunc) func(int, string) (string, error)
		reason   string
		warnings int
	}{
		{"push failed", func(context.CancelFunc) func(int, string) (string, error) {
			return func(int, string) (string, error) { return "", errors.New("git push origin leaked-secret failed") }
		}, reasonPushFailed, 1},
		{"another commit reported", func(context.CancelFunc) func(int, string) (string, error) {
			return func(int, string) (string, error) { return publishedSHA(5), nil }
		}, reasonPushResult, 1},
		{"canceled during the push", func(cancel context.CancelFunc) func(int, string) (string, error) {
			return func(int, string) (string, error) { cancel(); return "", context.Canceled }
		}, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := func(record bool) (*repairHarness, reviewOutcome) {
				h := newRepairHarness(t, 3, &fakeReviewer{results: []*runner.ReviewResult{approve()}})
				h.use(h.r, func(call int, _ string) bool { return call == 1 })
				ctx, cancel := context.WithCancel(context.Background())
				t.Cleanup(cancel)
				h.override = tc.override(cancel)
				if !record {
					h.rl.checkpoint = nil
				}
				return h, h.rl.run(ctx)
			}
			plain, plainOutcome := run(false)
			h, outcome := run(true)
			if outcome != plainOutcome || h.trace() != plain.trace() || h.w.gh.readies != plain.w.gh.readies {
				t.Errorf("recording changed the result: %v / %v\nrecorded %s\nplain    %s", outcome, plainOutcome, h.trace(), plain.trace())
			}
			rec := h.rl.load(t)
			wantPhase(t, "after the failed push", rec, store.ReviewPhaseReview, 1, s0, "")
			wantEffects(t, "after the failed push", rec, repairEffect(1, s0, s1, store.ReviewEffectPending))
			logs := logText(h.rl.logs)
			if h.rl.warnings() != tc.warnings || (tc.reason != "" && !strings.Contains(logs, tc.reason)) ||
				strings.Contains(logs, "leaked-secret") || strings.Contains(logs, pushWarningReasonLeak) {
				t.Errorf("warnings = %d, want %d with %q, no raw error:\n%s", h.rl.warnings(), tc.warnings, tc.reason, logs)
			}
			h.assertGateLocal()
		})
	}
}

// TestReviewRepairDisabledRecordingStillPushesOnce shows that an existing or
// unreadable record of the PR stops recording at the repair intent, leaves the
// file as it was and neither changes the review nor repeats the push.
func TestReviewRepairDisabledRecordingStillPushesOnce(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
	h := newRepairHarness(t, 3, rev)
	h.use(h.r, func(call int, _ string) bool { return call == 1 })
	writeRecordFile(t, h.rl, []byte("{ truncated"))
	before, err := os.ReadFile(h.rl.recordPath())
	if err != nil {
		t.Fatal(err)
	}

	if got := h.rl.run(context.Background()); got != reviewApproved {
		t.Fatalf("outcome = %v, want approved", got)
	}
	after, err := os.ReadFile(h.rl.recordPath())
	if err != nil || string(after) != string(before) {
		t.Errorf("the existing record changed: %v %q", err, after)
	}
	if h.rl.warnings() != 1 || len(h.pinned) != 1 || len(h.w.gh.pushes) != 1 || h.w.gh.readies != 1 {
		t.Errorf("warnings = %d, pinned = %q, pushes = %v, readies = %d", h.rl.warnings(), h.pinned, h.w.gh.pushes, h.w.gh.readies)
	}
}

// TestReviewRepairIntentRefusesWhatItCannotChain drives the checkpoint
// directly: a repair that does not continue the recorded head, names no commit
// or moves nothing is never recorded, stops recording with one warning and
// leaves the record as it was.
func TestReviewRepairIntentRefusesWhatItCannotChain(t *testing.T) {
	s0, s1 := publishedSHA(0), publishedSHA(1)
	for _, tc := range []struct {
		name         string
		previous, to string
		cancel       bool
		reason       string
	}{
		{"does not continue the head", publishedSHA(4), publishedSHA(5), false, reasonRepairChain},
		{"intended head is no commit", s0, "not-a-commit", false, reasonRepairHeads},
		{"previous head is no commit", "", s1, false, reasonRepairHeads},
		{"moves nothing", s0, s0, false, reasonRepairHeads},
		{"canceled run", s0, s1, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rl := newRecordedLoop(t, 3, &fakeReviewer{}, successCoder(), &fakeGH{})
			c := rl.checkpoint
			c.roundStarted(1, 3, s0)
			before := loadRecord(t, rl.recs, 9)
			ctx, cancel := context.WithCancel(context.Background())
			if tc.cancel {
				cancel()
			}
			defer cancel()

			done := c.repairHook(1, 3)(ctx, tc.previous, tc.to)
			if done != nil || !c.disabled {
				t.Errorf("done = %v, disabled = %v; want nothing to confirm and recording stopped", done != nil, c.disabled)
			}
			if after := loadRecord(t, rl.recs, 9); after.Revision != before.Revision || len(after.Effects) != 0 {
				t.Errorf("the record changed: %+v", after)
			}
			want := 1
			if tc.reason == "" {
				want = 0
			}
			if rl.warnings() != want || !strings.Contains(logText(rl.logs), tc.reason) {
				t.Errorf("warnings = %d, want %d with %q:\n%s", rl.warnings(), want, tc.reason, logText(rl.logs))
			}
		})
	}
}

// TestReviewRepairHookIsNilWithoutCheckpoint keeps the plain loop unchanged: no
// checkpoint, no hook, and a nil checkpoint is valid.
func TestReviewRepairHookIsNilWithoutCheckpoint(t *testing.T) {
	var c *reviewCheckpoint
	if c.repairHook(1, 3) != nil {
		t.Error("a nil checkpoint returned a hook")
	}
	h := newRepairHarness(t, 3, &fakeReviewer{results: []*runner.ReviewResult{approve()}})
	h.rl.checkpoint = nil
	h.use(h.r, func(call int, _ string) bool { return call == 1 })
	if got := h.rl.run(context.Background()); got != reviewApproved || len(h.pinned) != 1 {
		t.Fatalf("outcome = %v, pinned = %q", got, h.pinned)
	}
	h.assertGateLocal()
}
