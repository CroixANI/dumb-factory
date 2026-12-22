package delivery

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"dumb-factory/internal/git"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

// These tests run the production record checkpoint with the real ResumeStep
// (local Git, fake harnesses), the real evidence authorizer (real GitHub client
// on a fake gh) and the real record store in a temporary directory. A restart
// is a new authorizer that decides again from what the store holds.

// retarget points the fixture input at the branch and issue of the step fixture.
func retarget(in ResumeInput) ResumeInput {
	in.Candidate.Evidence.HeadRef, in.Candidate.Claim.HeadRef, in.Candidate.Claim.IssueNumber = rsBranch, rsBranch, 97
	if in.Record.Revision > 0 {
		in.Record.Branch, in.Record.Issue = rsBranch, 97
	}
	return in
}

// inputAt builds the record of round 1 at phase, with the automatic handoff of
// hold when one is given.
func inputAt(phase store.ReviewPhase, verdict string, hold escalationReason) func(*testing.T, string) ResumeInput {
	return func(t *testing.T, head string) ResumeInput {
		in := decisionInputAt(t, phase, verdict, 1, head)
		if hold != "" {
			holdForAt(t, hold, head)(&in)
		}
		return retarget(in)
	}
}

var (
	reviewRow  = inputAt(store.ReviewPhaseReview, "", "")
	verdictRow = inputAt(store.ReviewPhaseVerdict, store.ReviewVerdictRequestChanges, "")
	fixRow     = inputAt(store.ReviewPhaseFix, store.ReviewVerdictRequestChanges, "")
)

type ckEnv struct {
	t  *testing.T
	f  *resumeStepFixture
	e  *authEnv
	az ResumeAuthorization
	cp *ResumeRecordCheckpoint
}

// newCkEnv wires the real step, authorizer, store and checkpoint for the
// record that build describes at the head of the step fixture. A positive
// maxRounds replaces the configured budget.
func newCkEnv(t *testing.T, build func(*testing.T, string) ResumeInput, maxRounds int) *ckEnv {
	t.Helper()
	f := newResumeStepFixture(t)
	if maxRounds > 0 {
		f.step.Config.Reviewer.MaxRounds = maxRounds
	}
	e := newAuthEnv(t, build(t, f.head))
	e.cfg = f.step.Config
	var err error
	e.auth, err = NewResumeEvidenceAuthorizer(e.cfg, e.gh.client(), e.recs, ResumeTarget{Repo: "o/r", PR: handoffPR, Head: f.head})
	if err != nil {
		t.Fatal(err)
	}
	k := &ckEnv{t: t, f: f, e: e}
	k.authorize()
	return k
}

// authorize makes a fresh authorization with a fresh authorizer, as a restart
// does, and wires its checkpoint into the step.
func (k *ckEnv) authorize() {
	k.t.Helper()
	var err error
	if k.e.auth, err = NewResumeEvidenceAuthorizer(k.e.cfg, k.e.gh.client(), k.e.recs, ResumeTarget{Repo: "o/r", PR: handoffPR, Head: k.f.head}); err != nil {
		k.t.Fatal(err)
	}
	if k.az, err = k.e.auth.Authorize(context.Background()); err != nil {
		k.t.Fatal(err)
	}
	if k.cp, err = k.e.auth.RecordCheckpoint(k.az); err != nil {
		k.t.Fatal(err)
	}
	if k.f.in, err = k.e.auth.StepInput(k.az, k.cp); err != nil {
		k.t.Fatal(err)
	}
}

func (k *ckEnv) record() store.ReviewRecord {
	k.t.Helper()
	rec, err := k.e.recs.Load(handoffPR)
	if err != nil {
		k.t.Fatal(err)
	}
	return rec
}

// decideAgain decides again from the store with a fresh authorizer, as a
// restart does.
func (k *ckEnv) decideAgain() ResumeDecision {
	k.t.Helper()
	d, err := k.tryDecide()
	if err != nil {
		k.t.Fatalf("decision after the step: %v", err)
	}
	return d
}

func (k *ckEnv) tryDecide() (ResumeDecision, error) {
	k.t.Helper()
	a, err := NewResumeEvidenceAuthorizer(k.e.cfg, k.e.gh.client(), k.e.recs, ResumeTarget{Repo: "o/r", PR: handoffPR, Head: k.f.head})
	if err != nil {
		k.t.Fatal(err)
	}
	az, err := a.Authorize(context.Background())
	return az.Decision, err
}

func recordPath(e *authEnv) string {
	return filepath.Join(filepath.Dir(e.lock.Path()), store.ReviewRecordsDirName, "pr-116.json")
}

func recordBytes(t *testing.T, e *authEnv) []byte {
	t.Helper()
	b, err := os.ReadFile(recordPath(e))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// wantKept checks that after carries everything of before that a step must keep.
func wantKept(t *testing.T, before, after store.ReviewRecord) {
	t.Helper()
	if after.Revision != before.Revision+1 || after.Repository != before.Repository || after.Issue != before.Issue || after.PR != before.PR ||
		after.Branch != before.Branch || after.HeadSHA != before.HeadSHA || after.Round != before.Round || after.MaxRounds != before.MaxRounds ||
		after.Coverage != before.Coverage || after.Interim != before.Interim || !reflect.DeepEqual(after.Escalation, before.Escalation) {
		t.Errorf("identity, budget, coverage or escalation changed:\nbefore %+v\nafter  %+v", before, after)
	}
	if len(after.Effects) < len(before.Effects) || len(before.Effects) > 0 && !reflect.DeepEqual(after.Effects[:len(before.Effects)], before.Effects) {
		t.Errorf("an effect was dropped or changed:\nbefore %+v\nafter  %+v", before.Effects, after.Effects)
	}
}

func commitFixOnce(t *testing.T, f *resumeStepFixture) {
	f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
		commitFix(t, dir, "fix.txt")
		return fixSuccess()
	})
}

func TestResumeCheckpointReviewSavesTheVerdictAsEvidenceOnly(t *testing.T) {
	for name, tc := range map[string]struct {
		result *runner.ReviewResult
	}{"approval": {approve()}, "request for changes": {requestChanges()}} {
		t.Run(name, func(t *testing.T) {
			k := newCkEnv(t, reviewRow, 0)
			k.f.reviewer.results = []*runner.ReviewResult{tc.result}
			before := k.record()
			var started store.ReviewRecord
			k.f.reviewer.onCall = func() { started = k.record() }

			res := k.f.run(context.Background())
			wantOutcome(t, res, ResumeStepDone, "")
			// The intent is the record itself: nothing is written at the start.
			if started.Revision != before.Revision {
				t.Errorf("the start wrote revision %d, want %d", started.Revision, before.Revision)
			}
			after := k.record()
			wantKept(t, before, after)
			if after.Phase != store.ReviewPhaseVerdict || after.Verdict == nil || after.Verdict.Verdict != tc.result.Verdict ||
				after.Verdict.Provider != "codex" || after.Verdict.Model != "m1" || after.Verdict.Summary != tc.result.Summary ||
				after.FixSHA != "" {
				t.Fatalf("record = %+v", after)
			}
			// No effect is added, least of all an absent comment: the record cannot
			// prove that no comment went out, so a restart refuses to publish the
			// stored verdict instead of authorizing a second post.
			if len(after.Effects) != 0 {
				t.Errorf("effects = %+v, want none", after.Effects)
			}
			d, err := k.tryDecide()
			wantAuthRefusal(t, err, ResumeRefusedUnsettled)
			if d.Action == ResumeActionPublishReview {
				t.Errorf("decision = %+v", d)
			}
			k.f.assertNothingPublished()
		})
	}
}

// breakRecordDir swaps the record directory for a regular file, which the store
// refuses to read or write (a removed or replaced directory is unsafe, never an
// empty set of records), and returns the function that puts it back. It works
// for any user and on any platform that can rename a directory.
func breakRecordDir(t *testing.T, e *authEnv) func() {
	t.Helper()
	dir := filepath.Dir(recordPath(e))
	moved := dir + ".moved"
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, []byte("not a directory"), 0o600); err != nil {
		_ = os.Rename(moved, dir)
		t.Fatal(err)
	}
	restored := false
	restore := func() {
		if restored {
			return
		}
		restored = true
		if err := os.Remove(dir); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(moved, dir); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(restore)
	return restore
}

// TestResumeCheckpointNeverMintsAbsenceFromAnInheritedRecord runs the real
// ordinary writer into the double failure that makes a covered record lie: the
// verdict save fails and so does the lapse of its coverage, and the run goes on
// and posts. The record still claims coverage and holds no comment effect, and
// the post is not visible when the resume reads (a delayed or in-flight
// comment). The resume reviews again and saves its verdict, but the saved
// record never authorizes a post, before or after the old comment shows up.
func TestResumeCheckpointNeverMintsAbsenceFromAnInheritedRecord(t *testing.T) {
	f := newResumeStepFixture(t)
	in := retarget(decisionInputAt(t, store.ReviewPhaseReview, "", 1, f.head))
	// The record is made by the real writer below, not by the fixture.
	in.Record, in.RecordErr = store.ReviewRecord{}, store.ErrReviewRecordMissing
	e := newAuthEnv(t, in)
	e.cfg = f.step.Config

	// The real ordinary writer: the round start is saved with the coverage
	// claim, then the store refuses the verdict and the lapse.
	client := e.gh.client()
	rc := newReviewCheckpoint(e.recs, 97, rsPR, rsBranch, discardLogger())
	rc.reads = commentReads{evidence: client.FetchPREligibilityEvidence, history: client.FetchPRHistory}
	rc.roundStarted(1, 3, f.head)
	restore := breakRecordDir(t, e)
	rc.verdictReached(1, 3, f.head, "codex", "m1", requestChanges())
	restore()
	rec, err := e.recs.Load(handoffPR)
	if err != nil || !rc.disabled || rec.Phase != store.ReviewPhaseReview || rec.Coverage != store.ReviewCoverageIntentsV1 || len(rec.Effects) != 0 {
		t.Fatalf("the writer left %+v (disabled %v), %v; want the stale covered round start", rec, rc.disabled, err)
	}

	k := &ckEnv{t: t, f: f, e: e}
	k.authorize()
	if k.az.Decision.Action != ResumeActionReview {
		t.Fatalf("decision = %+v", k.az.Decision)
	}
	f.reviewer.results = []*runner.ReviewResult{requestChanges()}
	wantOutcome(t, f.run(context.Background()), ResumeStepDone, "")
	if after := k.record(); after.Phase != store.ReviewPhaseVerdict || len(after.Effects) != 0 {
		t.Fatalf("record = %+v", after)
	}
	refused := func(when string) {
		t.Helper()
		d, err := k.tryDecide()
		var r *ResumeRefusal
		if !errors.As(err, &r) || d.Action == ResumeActionPublishReview {
			t.Errorf("%s: decision %+v, err %v; want a refusal and no publication", when, d, err)
		}
	}
	refused("the old post is not visible yet")
	// The delayed post of the original run shows up: plain (its intent was never
	// saved, so it carries no marker), then again with the marker of the round
	// but another body than the stored verdict.
	m := ReviewMarker{Repo: "o/r", PR: handoffPR, HeadSHA: f.head, Round: 1, Kind: ReviewMarkerReview}
	other := formatReviewComment(1, 3, "codex", "m1", f.head, runner.VerdictApprove, "an older verdict", nil)
	marked, err := MarkReviewBody(other, m)
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"plain": other, "marked": marked} {
		k.e.gh.set(func(g *authGH) { g.comments = append(g.comments[:0:0], legacyComment(7, handoffBy, body)) })
		refused("the old post is visible, " + name)
	}
}

func TestResumeCheckpointFixSavesThePushIntent(t *testing.T) {
	for name, tc := range map[string]struct {
		row func(*testing.T, string) ResumeInput
		// startWrites is whether the start moves the verdict phase to the fix phase.
		startWrites bool
	}{
		"after the review comment": {verdictRow, true},
		"fix phase":                {fixRow, false},
	} {
		t.Run(name, func(t *testing.T) {
			k := newCkEnv(t, tc.row, 0)
			commitFixOnce(t, k.f)
			before := k.record()
			var started store.ReviewRecord
			var revalidated ResumeDecision
			k.f.coder.step = func(_ int, _, dir string) (*runner.CoderResult, error) {
				started = k.record()
				revalidated, _ = k.e.auth.Revalidate(context.Background())
				commitFix(t, dir, "fix.txt")
				return fixSuccess()
			}

			res := k.f.run(context.Background())
			wantOutcome(t, res, ResumeStepDone, "")
			// The start leaves the authorized decision: the same step on the next
			// revalidation, whether or not it wrote the fix phase.
			if started.Phase != store.ReviewPhaseFix || (started.Revision == before.Revision) == tc.startWrites || !sameResumeStep(k.az.Decision, revalidated) {
				t.Errorf("at the start: phase %s revision %d (was %d), revalidated %+v", started.Phase, started.Revision, before.Revision, revalidated)
			}
			after := k.record()
			if after.Phase != store.ReviewPhasePush || after.FixSHA != res.FixSHA || after.HeadSHA != k.f.head || after.Round != 1 ||
				len(after.Effects) != len(before.Effects)+1 || after.Effects[len(after.Effects)-1] != pushEffect(1, k.f.head, res.FixSHA, store.ReviewEffectAbsent) {
				t.Fatalf("record = %+v", after)
			}
			if after.Revision != started.Revision+1 || !reflect.DeepEqual(after.Effects[:len(before.Effects)], before.Effects) || !reflect.DeepEqual(after.Verdict, before.Verdict) {
				t.Errorf("the save did not extend the started record: %+v", after)
			}
			// A restart finds the fix commit under its exact ref and decides the
			// push without the Developer; nothing was pushed.
			d := k.decideAgain()
			if d.Action != ResumeActionPushFix || d.FixSHA != res.FixSHA || d.HeadSHA != k.f.head || d.Round != 1 {
				t.Errorf("decision after the fix = %+v", d)
			}
			if got := gitFixture(t, k.f.clone, "rev-parse", preservedRefPrefix+"resume-fix-"+res.FixSHA); got != res.FixSHA {
				t.Errorf("preserved ref = %s, want %s", got, res.FixSHA)
			}
			if k.f.coder.calls() != 1 {
				t.Errorf("coder calls = %d", k.f.coder.calls())
			}
			k.f.assertNothingPublished()
		})
	}
}

// TestResumeCheckpointKeepsTheIntentOfAPausedFix pauses a fix on a quota, then
// restarts: the same step is authorized again from the stored record and the
// second run completes it.
func TestResumeCheckpointKeepsTheIntentOfAPausedFix(t *testing.T) {
	k := newCkEnv(t, verdictRow, 0)
	k.f.step.WaitProvider = nil
	k.f.coderDoes(func(int, string, string) (*runner.CoderResult, error) { return nil, quotaErr(time.Time{}) })
	wantOutcome(t, k.f.run(context.Background()), ResumeStepPaused, ResumeStepQuota)
	if rec := k.record(); rec.Phase != store.ReviewPhaseFix || rec.Revision != 2 || rec.FixSHA != "" {
		t.Fatalf("record after the pause = %+v", rec)
	}
	first := k.az.Decision
	k.authorize()
	if !sameResumeStep(first, k.az.Decision) || k.az.Record.Revision != 2 {
		t.Fatalf("restart decision = %+v at revision %d", k.az.Decision, k.az.Record.Revision)
	}
	commitFixOnce(t, k.f)
	res := k.f.run(context.Background())
	wantOutcome(t, res, ResumeStepDone, "")
	if rec := k.record(); rec.Phase != store.ReviewPhasePush || rec.FixSHA != res.FixSHA || rec.Revision != 3 {
		t.Errorf("record = %+v", rec)
	}
}

// pushedReview starts with a fix checkpoint produced by ResumeStep and
// confirms the exact landed fix before attempting the review checkpoint.
func pushedReview(t *testing.T, state store.ReviewEffectState, budget int) *ckEnv {
	t.Helper()
	k := newCkEnv(t, fixRow, budget)
	commitFixOnce(t, k.f)
	res := k.f.run(context.Background())
	wantOutcome(t, res, ResumeStepDone, "")
	gitFixture(t, k.f.clone, "push", "-q", "origin", rsBranch)
	rec := k.record()
	rec.Effects[1].State = state
	if _, err := k.e.recs.Save(rec); err != nil {
		t.Fatal(err)
	}
	k.f.head = res.FixSHA
	k.e.gh.set(func(g *authGH) { g.head = res.FixSHA })
	k.confirmFixturePush()
	k.authorize()
	return k
}

func TestResumeCheckpointStartsAndFinishesTheNextReview(t *testing.T) {
	requireFullSuite(t)
	for _, state := range []store.ReviewEffectState{store.ReviewEffectConfirmed, store.ReviewEffectPending} {
		t.Run(string(state), func(t *testing.T) {
			const budget = 2
			k := pushedReview(t, state, budget)
			before, d := k.record(), k.az.Decision
			want := k.f.reviewDecision(k.f.head)
			want.MaxRounds = budget
			m := ReviewMarker{Repo: before.Repository, PR: before.PR, HeadSHA: before.HeadSHA, Round: before.Round, Kind: ReviewMarkerReview}
			body, err := recordedReviewBody(before, m)
			if err != nil {
				t.Fatal(err)
			}
			want.resumeFixes = []store.ReviewResumeFix{{
				Review: before.Effects[0], Push: before.Effects[1], ReviewBodySHA256: reviewBodyDigest(body),
				AuthorLogin: k.az.Viewer.Login, AuthorType: k.az.Viewer.Type,
			}}
			if !sameResumeStep(d, want) {
				t.Fatalf("authorized step = %+v, want %+v", d, want)
			}
			k.f.step.WaitProvider = nil
			k.f.reviewer.errs = []error{quotaErr(time.Time{})}
			k.f.reviewer.results = []*runner.ReviewResult{nil, approve()}
			var started store.ReviewRecord
			k.f.reviewer.onCall = func() {
				started = k.record()
				if got := gitFixture(t, k.f.wtPath(), "rev-parse", "HEAD"); got != d.HeadSHA {
					t.Errorf("reviewer checkout = %s, want %s", got, d.HeadSHA)
				}
			}
			wantOutcome(t, k.f.run(context.Background()), ResumeStepPaused, ResumeStepQuota)
			next := before
			next.Revision++
			next.UpdatedAt = started.UpdatedAt
			next.HeadSHA, next.Round, next.Phase = d.HeadSHA, d.Round, store.ReviewPhaseReview
			next.Verdict, next.FixSHA, next.PreservedFixRef, next.Effects = nil, "", "", nil
			next.ResumeFixes = want.resumeFixes
			if !reflect.DeepEqual(started, next) {
				t.Fatalf("record at dispatch = %+v, want %+v", started, next)
			}
			k.authorize()
			if !sameResumeStep(d, k.az.Decision) || !reflect.DeepEqual(k.az.Record, next) {
				t.Fatalf("after restart: decision %+v, record %+v", k.az.Decision, k.az.Record)
			}
			wantOutcome(t, k.f.run(context.Background()), ResumeStepDone, "")
			after := k.record()
			wantKept(t, next, after)
			if after.Phase != store.ReviewPhaseVerdict || after.FixSHA != "" ||
				!reflect.DeepEqual(after.Verdict, &store.ReviewVerdict{Verdict: runner.VerdictApprove, Provider: "codex", Model: "m1", Summary: approve().Summary}) {
				t.Errorf("record after review = %+v", after)
			}
			m.HeadSHA, m.Round = after.HeadSHA, after.Round
			wantEffects(t, "verdict", after, commentEffect(t, m, store.ReviewEffectAbsent, ""))
			if d := k.decideAgain(); d.Action != ResumeActionPublishReview {
				t.Fatalf("decision after the saved verdict = %+v", d)
			}
			if k.f.coder.calls() != 1 || k.f.reviewer.calls != 2 || !strings.Contains(k.f.reviewer.prompts[1], "2/2") {
				t.Errorf("coder calls = %d, reviewer prompts = %v", k.f.coder.calls(), k.f.reviewer.prompts)
			}
			k.f.assertNothingPublished()
		})
	}
}

func TestResumeCheckpointNextReviewStartFailureKeepsPushEvidence(t *testing.T) {
	requireFullSuite(t)
	boom := errors.New("save failed")
	for _, name := range []string{"save failure", "stale revision", "canceled", "prior review edited", "next round escalated", "budget reduced"} {
		t.Run(name, func(t *testing.T) {
			k := pushedReview(t, store.ReviewEffectPending, 2)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			want := k.record()
			flaky := &flakyRecords{ResumeRecordStore: k.e.recs}
			if name == "save failure" {
				flaky.saveErr = func(int) error { return boom }
			}
			// Inject the change after the checkpoint loads the authorized
			// record, before it reads fresh evidence and attempts the CAS.
			flaky.afterLoad = func(int) {
				switch name {
				case "stale revision":
					var err error
					if want, err = k.e.recs.Save(want); err != nil {
						t.Fatal(err)
					}
				case "canceled":
					cancel()
				case "prior review edited":
					k.e.gh.set(func(g *authGH) {
						g.comments[0].Edited, g.comments[0].LastEditedAt = true, handoffAt.Add(time.Minute)
					})
				case "next round escalated":
					k.e.gh.set(func(g *authGH) {
						g.comments = append(g.comments, legacyComment(2, handoffBy, escalationNote(2, 3, fixFailed)))
					})
				case "budget reduced":
					k.e.cfg.Reviewer.MaxRounds = 1
				}
			}
			var err error
			if k.f.in.Checkpoint, err = NewResumeRecordCheckpoint(flaky, k.az, k.e.auth.Revalidate); err != nil {
				t.Fatal(err)
			}
			res := k.f.run(ctx)
			switch name {
			case "canceled":
				wantOutcome(t, res, ResumeStepCanceled, ResumeStepStopRequested)
			case "stale revision":
				wantOutcome(t, res, ResumeStepRefused, ResumeStepCheckpoint)
				if !errors.Is(res.Err, store.ErrReviewRecordStale) {
					t.Errorf("error = %v, want the store's stale revision error", res.Err)
				}
			default:
				wantOutcome(t, res, ResumeStepRefused, ResumeStepCheckpoint)
			}
			if after := k.record(); !reflect.DeepEqual(after, want) || k.f.reviewer.calls != 0 || k.f.coder.calls() != 1 {
				t.Errorf("record after refusal = %+v, want %+v; reviewer calls = %d, coder calls = %d",
					after, want, k.f.reviewer.calls, k.f.coder.calls())
			}
		})
	}
}

func TestResumeCheckpointNextReviewKeepsStartedRoundOnInterruption(t *testing.T) {
	requireFullSuite(t)
	for _, name := range []string{"result save fails", "head moves at result save", "canceled while waiting for quota"} {
		t.Run(name, func(t *testing.T) {
			k := pushedReview(t, store.ReviewEffectPending, 2)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			k.f.reviewer.results = []*runner.ReviewResult{approve()}
			var started store.ReviewRecord
			k.f.reviewer.onCall = func() { started = k.record() }
			switch name {
			case "result save fails":
				flaky := &flakyRecords{ResumeRecordStore: k.e.recs, saveErr: func(n int) error {
					return errIf(n == 2, errors.New("verdict save failed"))
				}}
				var err error
				if k.f.in.Checkpoint, err = NewResumeRecordCheckpoint(flaky, k.az, k.e.auth.Revalidate); err != nil {
					t.Fatal(err)
				}
			case "head moves at result save":
				// Before the result save, after the step validated the verdict
				// and released its worktree, the next closing read sees a move.
				last := k.e.gh.count("closing") + 5
				k.e.gh.hook = func(kind string, n int) {
					if kind == "closing" && n == last {
						k.e.gh.set(func(g *authGH) { g.head = decB })
					}
				}
			case "canceled while waiting for quota":
				k.f.reviewer.errs = []error{quotaErr(time.Time{})}
				k.f.step.WaitProvider = func(ctx context.Context, _ string) error {
					cancel()
					return ctx.Err()
				}
			}
			res := k.f.run(ctx)
			if name == "canceled while waiting for quota" {
				wantOutcome(t, res, ResumeStepCanceled, ResumeStepStopRequested)
				if res.Waits != 1 {
					t.Errorf("waits = %d, want one", res.Waits)
				}
			} else {
				wantOutcome(t, res, ResumeStepFailed, ResumeStepCheckpoint)
			}
			if res.Review != nil || started.Round != 2 || started.Phase != store.ReviewPhaseReview ||
				!reflect.DeepEqual(started, k.record()) || k.f.coder.calls() != 1 || k.f.reviewer.calls != 1 {
				t.Errorf("interruption changed the review intent or exposed a verdict: %+v", res)
			}
			// With the original remote evidence, the next request can review
			// the same round. The fake head move above only changes GitHub reads.
			k.e.gh.set(func(g *authGH) { g.head = k.f.head })
			if !sameResumeStep(k.az.Decision, k.decideAgain()) {
				t.Error("restart changed the authorized review")
			}
			k.f.assertNothingPublished()
		})
	}
}

func TestResumeCheckpointFailedHarnessLeavesTheRecord(t *testing.T) {
	k := newCkEnv(t, reviewRow, 0)
	before := recordBytes(t, k.e)
	k.f.reviewer.errs = []error{errors.New("reviewer crashed")}
	k.f.reviewer.results = []*runner.ReviewResult{nil}
	wantOutcome(t, k.f.run(context.Background()), ResumeStepFailed, ResumeStepHarness)
	if !bytes.Equal(before, recordBytes(t, k.e)) {
		t.Error("a failed step changed the record")
	}
}

func TestResumeCheckpointRefusesUnsupportedRowsBeforeAnyWrite(t *testing.T) {
	moved := func(in *ResumeInput, head string, effects ...store.ReviewEffect) {
		in.Record.Effects = append(in.Record.Effects, effects...)
		moveHead(in, head)
	}
	for name, tc := range map[string]struct {
		in     func(*testing.T) ResumeInput
		action ResumeAction
	}{
		"fix under the hold label with an extra effect": {func(t *testing.T) ResumeInput {
			in := atFix(t)
			holdFor(t, fixFailed)(&in)
			in.Record.Effects = append(in.Record.Effects, commentEffect(t,
				ReviewMarker{Repo: "o/r", PR: handoffPR, HeadSHA: decB, Round: 1, Kind: ReviewMarkerReview},
				store.ReviewEffectConfirmed, "IC_3"))
			return in
		}, ResumeActionFix},
		"readback with an unrelated effect": {func(t *testing.T) ResumeInput {
			in := atVerdict(t)
			in.Record.Effects[0].State, in.Record.Effects[0].CommentID = store.ReviewEffectPending, ""
			in.Record.Effects = append(in.Record.Effects, labelEffect(1, decA, store.ReviewEffectConfirmed))
			return in
		}, ResumeActionFix},
		"review of a pushed fix with a technical handoff": {func(t *testing.T) ResumeInput {
			in := atPush(t)
			holdFor(t, fixFailed)(&in)
			moveHead(&in, decF)
			return in
		}, ResumeActionReview},
		"review of a pushed fix with an extra effect": {func(t *testing.T) ResumeInput {
			in := atPush(t)
			moved(&in, decF, labelEffect(1, decA, store.ReviewEffectConfirmed))
			return in
		}, ResumeActionReview},
	} {
		t.Run(name, func(t *testing.T) {
			e := newAuthEnv(t, tc.in(t))
			az, err := e.auth.Authorize(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if az.Decision.Action != tc.action {
				t.Fatalf("decision = %+v, want %s", az.Decision, tc.action)
			}
			before, existed := recordBytesIfAny(e)
			_, err = e.auth.RecordCheckpoint(az)
			if !errors.Is(err, ErrResumeRecordUnsupported) {
				t.Fatalf("err = %v, want the unsupported row", err)
			}
			if after, ok := recordBytesIfAny(e); ok != existed || !bytes.Equal(before, after) {
				t.Error("a refused row changed the record")
			}
		})
	}
}

func recordBytesIfAny(e *authEnv) ([]byte, bool) {
	b, err := os.ReadFile(recordPath(e))
	return b, err == nil
}

// TestResumeCheckpointRowGuards pins the guards the decision already enforces,
// on records that a changed decision policy could let through.
func TestResumeCheckpointRowGuards(t *testing.T) {
	for name, tc := range map[string]struct {
		in     func(*testing.T) ResumeInput
		mutate func(*ResumeDecision, *store.ReviewRecord)
	}{
		"pending write beside a review": {atReview, func(_ *ResumeDecision, r *store.ReviewRecord) {
			r.Effects = append(r.Effects, labelEffect(1, decA, store.ReviewEffectPending))
		}},
		"push beside a fix": {atVerdict, func(_ *ResumeDecision, r *store.ReviewRecord) {
			r.Effects = append(r.Effects, pushEffect(1, decA, decF, store.ReviewEffectAbsent))
		}},
		"review comment already named": {atReview, func(_ *ResumeDecision, r *store.ReviewRecord) {
			r.Effects = append(r.Effects, store.ReviewEffect{Key: "k", Kind: store.ReviewEffectComment, State: store.ReviewEffectAbsent, Round: 1, HeadSHA: decA})
			key, _ := ReviewMarker{Repo: "o/r", PR: handoffPR, HeadSHA: decA, Round: 1, Kind: ReviewMarkerReview}.Key()
			r.Effects[len(r.Effects)-1].Key = key
		}},
		"lapsed coverage":       {atReview, func(_ *ResumeDecision, r *store.ReviewRecord) { r.Coverage = store.ReviewCoverageLapsed }},
		"another budget":        {atReview, func(d *ResumeDecision, _ *store.ReviewRecord) { d.RecordedMax = 2 }},
		"a budget above record": {atReview, func(d *ResumeDecision, _ *store.ReviewRecord) { d.MaxRounds = 4 }},
		"another verdict":       {atVerdict, func(d *ResumeDecision, _ *store.ReviewRecord) { d.Review.Summary = "other" }},
		"another reviewer":      {atVerdict, func(d *ResumeDecision, _ *store.ReviewRecord) { d.Model = "m2" }},
		"a fix commit":          {atVerdict, func(d *ResumeDecision, _ *store.ReviewRecord) { d.FixSHA = decF }},
		"an approval is no fix": {atApproval, func(d *ResumeDecision, _ *store.ReviewRecord) {
			d.Action = ResumeActionFix
		}},
		"another action": {atReview, func(d *ResumeDecision, _ *store.ReviewRecord) { d.Action = ResumeActionPromote }},
	} {
		t.Run(name, func(t *testing.T) {
			in := tc.in(t)
			d, err := DecideResume(in)
			if err != nil {
				t.Fatal(err)
			}
			rec := in.Record
			tc.mutate(&d, &rec)
			if err := checkpointRow(d, rec, "o/r"); !errors.Is(err, ErrResumeRecordUnsupported) {
				t.Errorf("err = %v, want the unsupported row", err)
			}
		})
	}
	// The unmodified rows are carried.
	for name, in := range map[string]func(*testing.T) ResumeInput{"review": atReview, "verdict": atVerdict, "fix": atFix} {
		in := in(t)
		d, err := DecideResume(in)
		if err != nil {
			t.Fatal(err)
		}
		if err := checkpointRow(d, in.Record, "o/r"); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestResumeCheckpointNeverOverwritesConcurrentChanges(t *testing.T) {
	requireFullSuite(t)
	touch := func(k *ckEnv) store.ReviewRecord {
		rec := k.record()
		saved, err := k.e.recs.Save(rec)
		if err != nil {
			t.Fatal(err)
		}
		return saved
	}
	t.Run("before the start", func(t *testing.T) {
		k := newCkEnv(t, verdictRow, 0)
		other := touch(k)
		commitFixOnce(t, k.f)
		res := k.f.run(context.Background())
		wantOutcome(t, res, ResumeStepRefused, ResumeStepCheckpoint)
		if !errors.Is(res.Err, ErrResumeRecordChanged) || k.f.coder.calls() != 0 || !reflect.DeepEqual(k.record(), other) {
			t.Errorf("err = %v, coder calls = %d, record %+v", res.Err, k.f.coder.calls(), k.record())
		}
	})
	t.Run("while the Developer works", func(t *testing.T) {
		k := newCkEnv(t, verdictRow, 0)
		var other store.ReviewRecord
		k.f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
			other = touch(k)
			commitFix(t, dir, "fix.txt")
			return fixSuccess()
		})
		res := k.f.run(context.Background())
		wantOutcome(t, res, ResumeStepFailed, ResumeStepCheckpoint)
		if !errors.Is(res.Err, ErrResumeRecordChanged) || !reflect.DeepEqual(k.record(), other) || other.Phase != store.ReviewPhaseFix {
			t.Errorf("err = %v, record %+v", res.Err, k.record())
		}
		// The commit is still held by its ref; the unsaved result is no push intent.
		if res.FixSHA == "" || gitFixture(t, k.f.clone, "rev-parse", res.PreservedRef) != res.FixSHA {
			t.Errorf("fix commit %q, ref %q", res.FixSHA, res.PreservedRef)
		}
	})
	t.Run("another writer decides first", func(t *testing.T) {
		k := newCkEnv(t, verdictRow, 0)
		var other store.ReviewRecord
		k.f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
			// The original run moved on to its own push phase meanwhile.
			rec := k.record()
			rec.Phase, rec.FixSHA = store.ReviewPhasePush, decF
			rec.Effects = append(rec.Effects, pushEffect(1, k.f.head, decF, store.ReviewEffectPending))
			var err error
			if other, err = k.e.recs.Save(rec); err != nil {
				t.Fatal(err)
			}
			commitFix(t, dir, "fix.txt")
			return fixSuccess()
		})
		res := k.f.run(context.Background())
		t.Logf("outcome %s/%s: %v", res.Outcome, res.Reason, res.Err)
		if res.Outcome != ResumeStepRefused || res.Reason != ResumeStepUnauthorized || !reflect.DeepEqual(k.record(), other) {
			t.Errorf("outcome %s/%s, record %+v", res.Outcome, res.Reason, k.record())
		}
	})
	t.Run("between the read and the save", func(t *testing.T) {
		k := newCkEnv(t, verdictRow, 0)
		flaky := &flakyRecords{ResumeRecordStore: k.e.recs}
		cp, err := NewResumeRecordCheckpoint(flaky, k.az, k.e.auth.Revalidate)
		if err != nil {
			t.Fatal(err)
		}
		k.f.in.Checkpoint = cp
		commitFixOnce(t, k.f)
		var other store.ReviewRecord
		flaky.afterLoad = func(n int) {
			if n == 2 { // the read of the end: the start read first
				other = touch(k)
			}
		}
		res := k.f.run(context.Background())
		wantOutcome(t, res, ResumeStepFailed, ResumeStepCheckpoint)
		if !errors.Is(res.Err, store.ErrReviewRecordStale) || !reflect.DeepEqual(k.record(), other) {
			t.Errorf("err = %v, record %+v", res.Err, k.record())
		}
	})
}

// flakyRecords lets a test fail or interleave the reads and saves of the
// checkpoint, which the authorizer does not share.
type flakyRecords struct {
	ResumeRecordStore
	loads, saves int
	loadErr      func(n int) error
	saveErr      func(n int) error
	afterLoad    func(n int)
}

func (r *flakyRecords) Load(pr int) (store.ReviewRecord, error) {
	r.loads++
	if r.loadErr != nil {
		if err := r.loadErr(r.loads); err != nil {
			return store.ReviewRecord{}, err
		}
	}
	rec, err := r.ResumeRecordStore.Load(pr)
	if r.afterLoad != nil {
		r.afterLoad(r.loads)
	}
	return rec, err
}

func (r *flakyRecords) Save(rec store.ReviewRecord) (store.ReviewRecord, error) {
	r.saves++
	if r.saveErr != nil {
		if err := r.saveErr(r.saves); err != nil {
			return store.ReviewRecord{}, err
		}
	}
	return r.ResumeRecordStore.Save(rec)
}

func TestResumeCheckpointFailsClosedOnStoreErrors(t *testing.T) {
	requireFullSuite(t)
	boom := errors.New("disk on fire")
	for name, tc := range map[string]struct {
		row    func(*testing.T, string) ResumeInput
		flaky  func(*flakyRecords)
		coder  bool
		result ResumeStepOutcome
		reason ResumeStepReason
		// phase is what the record holds afterwards.
		phase store.ReviewPhase
	}{
		"read at the start":    {verdictRow, func(r *flakyRecords) { r.loadErr = func(int) error { return boom } }, false, ResumeStepRefused, ResumeStepCheckpoint, store.ReviewPhaseVerdict},
		"save of the start":    {verdictRow, func(r *flakyRecords) { r.saveErr = func(int) error { return boom } }, false, ResumeStepRefused, ResumeStepCheckpoint, store.ReviewPhaseVerdict},
		"read at the end":      {verdictRow, func(r *flakyRecords) { r.loadErr = func(n int) error { return errIf(n == 2, boom) } }, true, ResumeStepFailed, ResumeStepCheckpoint, store.ReviewPhaseFix},
		"save of the fix":      {verdictRow, func(r *flakyRecords) { r.saveErr = func(n int) error { return errIf(n == 2, boom) } }, true, ResumeStepFailed, ResumeStepCheckpoint, store.ReviewPhaseFix},
		"save of the fix only": {fixRow, func(r *flakyRecords) { r.saveErr = func(int) error { return boom } }, true, ResumeStepFailed, ResumeStepCheckpoint, store.ReviewPhaseFix},
	} {
		t.Run(name, func(t *testing.T) {
			k := newCkEnv(t, tc.row, 0)
			flaky := &flakyRecords{ResumeRecordStore: k.e.recs}
			tc.flaky(flaky)
			var err error
			if k.f.in.Checkpoint, err = NewResumeRecordCheckpoint(flaky, k.az, k.e.auth.Revalidate); err != nil {
				t.Fatal(err)
			}
			commitFixOnce(t, k.f)
			res := k.f.run(context.Background())
			wantOutcome(t, res, tc.result, tc.reason)
			if !errors.Is(res.Err, boom) || (k.f.coder.calls() == 1) != tc.coder {
				t.Errorf("err = %v, coder calls = %d", res.Err, k.f.coder.calls())
			}
			rec := k.record()
			if rec.Phase != tc.phase || rec.FixSHA != "" || len(rec.Effects) != 1 {
				t.Errorf("record = %+v", rec)
			}
			// What the store holds is still decidable: the fix is repeated, since
			// no push intent was saved.
			if d := k.decideAgain(); d.Action != ResumeActionFix {
				t.Errorf("decision = %+v", d)
			}
		})
	}
	t.Run("the review verdict is not saved", func(t *testing.T) {
		k := newCkEnv(t, reviewRow, 0)
		flaky := &flakyRecords{ResumeRecordStore: k.e.recs, saveErr: func(int) error { return boom }}
		var err error
		if k.f.in.Checkpoint, err = NewResumeRecordCheckpoint(flaky, k.az, k.e.auth.Revalidate); err != nil {
			t.Fatal(err)
		}
		k.f.reviewer.results = []*runner.ReviewResult{approve()}
		before := recordBytes(t, k.e)
		res := k.f.run(context.Background())
		wantOutcome(t, res, ResumeStepFailed, ResumeStepCheckpoint)
		if !errors.Is(res.Err, boom) || !bytes.Equal(before, recordBytes(t, k.e)) {
			t.Errorf("err = %v", res.Err)
		}
	})
	t.Run("a verdict beyond the record bounds", func(t *testing.T) {
		k := newCkEnv(t, reviewRow, 0)
		long := requestChanges()
		long.Summary = strings.Repeat("x", store.MaxReviewSummaryBytes+1)
		k.f.reviewer.results = []*runner.ReviewResult{long}
		before := recordBytes(t, k.e)
		res := k.f.run(context.Background())
		wantOutcome(t, res, ResumeStepFailed, ResumeStepCheckpoint)
		if !errors.Is(res.Err, store.ErrReviewRecordInvalid) || !bytes.Equal(before, recordBytes(t, k.e)) {
			t.Errorf("err = %v", res.Err)
		}
	})
}

func errIf(cond bool, err error) error {
	if cond {
		return err
	}
	return nil
}

func TestResumeCheckpointRevalidatesRightBeforeTheSave(t *testing.T) {
	// The authorization is the first read of each kind, the revalidation before
	// the intent the second, the one before the dispatch the third, the final
	// one of the step the fourth and the one of the checkpoint the fifth.
	for name, tc := range map[string]struct {
		row    func(*testing.T, string) ResumeInput
		kind   string
		change func(*authGH)
		// phase is what the record holds afterwards.
		phase store.ReviewPhase
	}{
		"review, a Draft promoted":  {reviewRow, "closing", func(g *authGH) { g.draft = false }, store.ReviewPhaseReview},
		"review, a competing claim": {reviewRow, "claim", func(g *authGH) { g.contenders = []int{117} }, store.ReviewPhaseReview},
		"fix, a hold label":         {verdictRow, "closing", func(g *authGH) { g.labels = append(g.labels, needsHumanReviewLabel) }, store.ReviewPhaseFix},
	} {
		t.Run(name, func(t *testing.T) {
			k := newCkEnv(t, tc.row, 0)
			k.f.reviewer.results = []*runner.ReviewResult{approve()}
			commitFixOnce(t, k.f)
			k.e.gh.hook = func(kind string, n int) {
				if kind == tc.kind && n == 5 {
					k.e.gh.set(tc.change)
				}
			}
			res := k.f.run(context.Background())
			wantOutcome(t, res, ResumeStepFailed, ResumeStepCheckpoint)
			var refusal *ResumeRefusal
			if !errors.As(res.Err, &refusal) {
				t.Errorf("err = %v, want the refusal of the authorizer", res.Err)
			}
			if rec := k.record(); rec.Phase != tc.phase || rec.Verdict != nil && rec.Phase == store.ReviewPhaseReview || rec.FixSHA != "" {
				t.Errorf("a result was saved after the evidence changed: %+v", rec)
			}
		})
	}
}

func TestResumeCheckpointCancellation(t *testing.T) {
	t.Run("before the start", func(t *testing.T) {
		k := newCkEnv(t, verdictRow, 0)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		before := recordBytes(t, k.e)
		if err := k.cp.StepStarted(ctx, k.az.Decision); !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v", err)
		}
		if !bytes.Equal(before, recordBytes(t, k.e)) {
			t.Error("a canceled start wrote the record")
		}
		if err := k.cp.StepStarted(context.Background(), k.az.Decision); err == nil {
			t.Error("a checkpoint whose start failed was used again")
		}
	})
	t.Run("the step ends canceled at the start", func(t *testing.T) {
		k := newCkEnv(t, verdictRow, 0)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		k.e.gh.hook = func(kind string, n int) {
			if kind == "closing" && n == 3 { // right before the dispatch
				cancel()
			}
		}
		res := k.f.run(ctx)
		wantOutcome(t, res, ResumeStepCanceled, ResumeStepStopRequested)
		// The intent was saved before the cancellation and keeps the decision.
		if rec := k.record(); rec.Phase != store.ReviewPhaseFix || k.f.coder.calls() != 0 {
			t.Errorf("record = %+v, coder calls = %d", rec, k.f.coder.calls())
		}
		if d := k.decideAgain(); !sameResumeStep(k.az.Decision, d) {
			t.Errorf("decision = %+v", d)
		}
	})
	t.Run("during the revalidation of the end", func(t *testing.T) {
		k := newCkEnv(t, reviewRow, 0)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		if err := k.cp.StepStarted(ctx, k.az.Decision); err != nil {
			t.Fatal(err)
		}
		k.e.gh.hook = func(kind string, n int) {
			if kind == "closing" && n == 2 {
				cancel()
			}
		}
		before := recordBytes(t, k.e)
		err := k.cp.StepDone(ctx, k.az.Decision, ckReviewDone(k, approve()))
		if !errors.Is(err, context.Canceled) || !bytes.Equal(before, recordBytes(t, k.e)) {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("before the end", func(t *testing.T) {
		k := newCkEnv(t, reviewRow, 0)
		ctx, cancel := context.WithCancel(context.Background())
		if err := k.cp.StepStarted(ctx, k.az.Decision); err != nil {
			t.Fatal(err)
		}
		cancel()
		before := recordBytes(t, k.e)
		if err := k.cp.StepDone(ctx, k.az.Decision, ckReviewDone(k, approve())); !errors.Is(err, context.Canceled) || !bytes.Equal(before, recordBytes(t, k.e)) {
			t.Errorf("err = %v", err)
		}
	})
}

// TestResumeCheckpointCancelsAfterEveryRead cancels the context right after a
// read of the record, so a save must not follow it.
func TestResumeCheckpointCancelsAfterEveryRead(t *testing.T) {
	for name, tc := range map[string]struct {
		row func(*testing.T, string) ResumeInput
		// at is the read after which the context ends: 1 the one of the start,
		// 2 the one of the end.
		at int
		// saves is how many saves precede the cancellation.
		saves int
	}{
		"start of a fix":    {verdictRow, 1, 0},
		"start of a review": {reviewRow, 1, 0},
		"end of a fix":      {verdictRow, 2, 1},
		"end of a review":   {reviewRow, 2, 0},
	} {
		t.Run(name, func(t *testing.T) {
			k := newCkEnv(t, tc.row, 0)
			flaky := &flakyRecords{ResumeRecordStore: k.e.recs}
			cp, err := NewResumeRecordCheckpoint(flaky, k.az, k.e.auth.Revalidate)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			flaky.afterLoad = func(n int) {
				if n == tc.at {
					cancel()
				}
			}
			d := k.az.Decision
			if tc.at == 2 {
				if err := cp.StepStarted(ctx, d); err != nil {
					t.Fatal(err)
				}
			}
			before := recordBytes(t, k.e)
			if tc.at == 1 {
				err = cp.StepStarted(ctx, d)
			} else if d.Action == ResumeActionFix {
				err = cp.StepDone(ctx, d, ckFixDone(k, strings.Repeat("c", 40)))
			} else {
				err = cp.StepDone(ctx, d, ckReviewDone(k, approve()))
			}
			if !errors.Is(err, context.Canceled) || flaky.saves != tc.saves || !bytes.Equal(before, recordBytes(t, k.e)) {
				t.Errorf("err = %v, saves = %d (want %d), record changed: %v", err, flaky.saves, tc.saves, !bytes.Equal(before, recordBytes(t, k.e)))
			}
		})
	}
}

// TestResumeCheckpointRefusesAVerdictThatCannotBePublished pins that a verdict
// with reserved marker text, which no marked comment can carry, is never saved:
// the record would refuse every later decision.
func TestResumeCheckpointRefusesAVerdictThatCannotBePublished(t *testing.T) {
	for name, mutate := range map[string]func(*runner.ReviewResult){
		"summary":         func(r *runner.ReviewResult) { r.Summary = "see <!-- " + reviewMarkerNamespace + " -->" },
		"finding comment": func(r *runner.ReviewResult) { r.Comments[0].Comment = "key " + reviewKeyPrefix + "review:x" },
	} {
		t.Run(name, func(t *testing.T) {
			k := newCkEnv(t, reviewRow, 0)
			v := requestChanges()
			mutate(v)
			k.f.reviewer.results = []*runner.ReviewResult{v}
			before := recordBytes(t, k.e)
			res := k.f.run(context.Background())
			wantOutcome(t, res, ResumeStepFailed, ResumeStepCheckpoint)
			if !errors.Is(res.Err, ErrResumeRecordVerdict) || !bytes.Equal(before, recordBytes(t, k.e)) {
				t.Fatalf("err = %v", res.Err)
			}
			// The record is not bricked: the same round can be reviewed again.
			if d := k.decideAgain(); d.Action != ResumeActionReview {
				t.Errorf("decision = %+v", d)
			}
		})
	}
}

func ckReviewDone(k *ckEnv, v *runner.ReviewResult) ResumeStepResult {
	return ResumeStepResult{Outcome: ResumeStepDone, Action: ResumeActionReview, Round: 1, HeadSHA: k.f.head, Review: v, Provider: "codex", Model: "m1"}
}

func ckFixDone(k *ckEnv, fix string) ResumeStepResult {
	return ResumeStepResult{Outcome: ResumeStepDone, Action: ResumeActionFix, Round: 1, HeadSHA: k.f.head, FixSHA: fix, PreservedRef: preservedRefPrefix + "resume-fix-" + fix}
}

func TestResumeCheckpointRejectsAMismatchedOutcome(t *testing.T) {
	fix := strings.Repeat("c", 40)
	for name, tc := range map[string]struct {
		row    func(*testing.T, string) ResumeInput
		result func(*ckEnv) ResumeStepResult
		// decision, when set, replaces the decision the step passes.
		decision func(*ResumeDecision)
	}{
		"review: no verdict": {reviewRow, func(k *ckEnv) ResumeStepResult { return ckReviewDone(k, nil) }, nil},
		"review: unknown verdict": {reviewRow, func(k *ckEnv) ResumeStepResult {
			return ckReviewDone(k, &runner.ReviewResult{Verdict: "maybe"})
		}, nil},
		"review: a fix commit": {reviewRow, func(k *ckEnv) ResumeStepResult {
			r := ckReviewDone(k, approve())
			r.FixSHA = fix
			return r
		}, nil},
		"review: another head": {reviewRow, func(k *ckEnv) ResumeStepResult {
			r := ckReviewDone(k, approve())
			r.HeadSHA = decB
			return r
		}, nil},
		"review: another round": {reviewRow, func(k *ckEnv) ResumeStepResult {
			r := ckReviewDone(k, approve())
			r.Round = 2
			return r
		}, nil},
		"review: not done": {reviewRow, func(k *ckEnv) ResumeStepResult {
			r := ckReviewDone(k, approve())
			r.Outcome = ResumeStepFailed
			return r
		}, nil},
		"review: a kept checkout": {reviewRow, func(k *ckEnv) ResumeStepResult {
			r := ckReviewDone(k, approve())
			r.Retained = &git.RetainedError{Path: "/x"}
			return r
		}, nil},
		"review: the result of a fix": {reviewRow, func(k *ckEnv) ResumeStepResult { return ckFixDone(k, fix) }, nil},
		"review: another decision":    {reviewRow, func(k *ckEnv) ResumeStepResult { return ckReviewDone(k, approve()) }, func(d *ResumeDecision) { d.Round = 2 }},
		"fix: no commit":              {verdictRow, func(k *ckEnv) ResumeStepResult { return ckFixDone(k, "") }, nil},
		"fix: the reviewed head":      {verdictRow, func(k *ckEnv) ResumeStepResult { return ckFixDone(k, k.f.head) }, nil},
		"fix: a short commit":         {verdictRow, func(k *ckEnv) ResumeStepResult { return ckFixDone(k, "abc123") }, nil},
		"fix: an upper case commit": {verdictRow, func(k *ckEnv) ResumeStepResult {
			return ckFixDone(k, strings.ToUpper(fix))
		}, nil},
		"fix: another ref": {verdictRow, func(k *ckEnv) ResumeStepResult {
			r := ckFixDone(k, fix)
			r.PreservedRef = preservedRefPrefix + "resume-fix-" + decB
			return r
		}, nil},
		"fix: no ref": {verdictRow, func(k *ckEnv) ResumeStepResult {
			r := ckFixDone(k, fix)
			r.PreservedRef = ""
			return r
		}, nil},
		"fix: a verdict": {verdictRow, func(k *ckEnv) ResumeStepResult {
			r := ckFixDone(k, fix)
			r.Review = approve()
			return r
		}, nil},
		"fix: the result of a review": {verdictRow, func(k *ckEnv) ResumeStepResult { return ckReviewDone(k, approve()) }, nil},
	} {
		t.Run(name, func(t *testing.T) {
			k := newCkEnv(t, tc.row, 0)
			d := k.az.Decision
			if err := k.cp.StepStarted(context.Background(), d); err != nil {
				t.Fatal(err)
			}
			before := recordBytes(t, k.e)
			if tc.decision != nil {
				tc.decision(&d)
			}
			err := k.cp.StepDone(context.Background(), d, tc.result(k))
			if !errors.Is(err, ErrResumeRecordChanged) {
				t.Errorf("err = %v, want a mismatched outcome", err)
			}
			if !bytes.Equal(before, recordBytes(t, k.e)) {
				t.Error("a mismatched outcome changed the record")
			}
			// The checkpoint is spent: even the right result is refused now.
			good := ckReviewDone(k, approve())
			if k.az.Decision.Action == ResumeActionFix {
				good = ckFixDone(k, fix)
			}
			if err := k.cp.StepDone(context.Background(), k.az.Decision, good); err == nil {
				t.Error("a spent checkpoint saved a result")
			}
		})
	}
	t.Run("a different step at the start", func(t *testing.T) {
		k := newCkEnv(t, verdictRow, 0)
		d := k.az.Decision
		d.HeadSHA = decB
		before := recordBytes(t, k.e)
		if err := k.cp.StepStarted(context.Background(), d); !errors.Is(err, ErrResumeRecordChanged) || !bytes.Equal(before, recordBytes(t, k.e)) {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("a result before the start", func(t *testing.T) {
		k := newCkEnv(t, reviewRow, 0)
		if err := k.cp.StepDone(context.Background(), k.az.Decision, ckReviewDone(k, approve())); err == nil {
			t.Error("a result was saved before the step started")
		}
	})
	t.Run("a second start", func(t *testing.T) {
		k := newCkEnv(t, reviewRow, 0)
		if err := k.cp.StepStarted(context.Background(), k.az.Decision); err != nil {
			t.Fatal(err)
		}
		if err := k.cp.StepStarted(context.Background(), k.az.Decision); err == nil {
			t.Error("a checkpoint started twice")
		}
	})
}

func TestResumeCheckpointKeepsTheBudgets(t *testing.T) {
	t.Run("a lower configured budget never rewrites the recorded one", func(t *testing.T) {
		k := newCkEnv(t, verdictRow, 2)
		if d := k.az.Decision; d.MaxRounds != 2 || d.RecordedMax != 3 {
			t.Fatalf("decision = %+v", d)
		}
		commitFixOnce(t, k.f)
		before := k.record()
		res := k.f.run(context.Background())
		wantOutcome(t, res, ResumeStepDone, "")
		after := k.record()
		if after.MaxRounds != 3 || before.MaxRounds != 3 {
			t.Errorf("recorded budget = %d, want 3", after.MaxRounds)
		}
		if d := k.decideAgain(); d.Action != ResumeActionPushFix || d.MaxRounds != 2 || d.RecordedMax != 3 {
			t.Errorf("decision = %+v", d)
		}
	})
	t.Run("a budget that no longer leaves a round saves nothing", func(t *testing.T) {
		k := newCkEnv(t, verdictRow, 2)
		if err := k.cp.StepStarted(context.Background(), k.az.Decision); err != nil {
			t.Fatal(err)
		}
		k.e.cfg.Reviewer.MaxRounds = 1 // lowered after the authorization
		before := recordBytes(t, k.e)
		err := k.cp.StepDone(context.Background(), k.az.Decision, ckFixDone(k, strings.Repeat("c", 40)))
		wantAuthRefusal(t, err, ResumeRefusedRounds)
		if !bytes.Equal(before, recordBytes(t, k.e)) {
			t.Error("the record changed")
		}
	})
	t.Run("the verdict of a review keeps the recorded budget for its comment", func(t *testing.T) {
		k := newCkEnv(t, reviewRow, 2)
		k.f.reviewer.results = []*runner.ReviewResult{requestChanges()}
		wantOutcome(t, k.f.run(context.Background()), ResumeStepDone, "")
		if rec := k.record(); rec.MaxRounds != 3 {
			t.Errorf("recorded budget = %d, want 3", rec.MaxRounds)
		}
		// The comment of the stored verdict is rendered with the recorded
		// maximum, as it would be published; the restart still refuses to post.
		if _, err := k.tryDecide(); err == nil {
			t.Error("a saved verdict authorized a step")
		}
	})
}

// TestResumeCheckpointRacingResultsSaveOnce finishes two checkpoints of the
// same authorization at the three orderings that matter, forced with barriers:
// the loser revalidates after the winner saved, the loser revalidated before
// but reads after, and both read before either saves. Each time exactly one
// result is saved.
func TestResumeCheckpointRacingResultsSaveOnce(t *testing.T) {
	two := func(t *testing.T, revalidate func(k *ckEnv, loser *bool) ResumeAuthorizer) (*ckEnv, []*ResumeRecordCheckpoint, []*flakyRecords) {
		k := newCkEnv(t, reviewRow, 0)
		var cps []*ResumeRecordCheckpoint
		var flakies []*flakyRecords
		for i := 0; i < 2; i++ {
			fl := &flakyRecords{ResumeRecordStore: k.e.recs}
			loser := i == 1
			cp, err := NewResumeRecordCheckpoint(fl, k.az, revalidate(k, &loser))
			if err != nil {
				t.Fatal(err)
			}
			if err := cp.StepStarted(context.Background(), k.az.Decision); err != nil {
				t.Fatal(err)
			}
			cps, flakies = append(cps, cp), append(flakies, fl)
		}
		return k, cps, flakies
	}
	done := func(k *ckEnv, cp *ResumeRecordCheckpoint, v *runner.ReviewResult) error {
		return cp.StepDone(context.Background(), k.az.Decision, ckReviewDone(k, v))
	}
	wantOneSave := func(t *testing.T, k *ckEnv, saves int, flakies []*flakyRecords) {
		t.Helper()
		got := 0
		for _, fl := range flakies {
			got += fl.saves
		}
		if rec := k.record(); rec.Revision != 2 || rec.Phase != store.ReviewPhaseVerdict || rec.Verdict.Verdict != runner.VerdictApprove || got != saves {
			t.Errorf("record %+v, save attempts %d (want %d)", rec, got, saves)
		}
	}
	plain := func(k *ckEnv, _ *bool) ResumeAuthorizer { return k.e.auth.Revalidate }

	t.Run("the loser revalidates after the winner saved", func(t *testing.T) {
		k, cps, fl := two(t, plain)
		if err := done(k, cps[0], approve()); err != nil {
			t.Fatal(err)
		}
		// The saved verdict makes the fresh decision a refusal; the loser never
		// reaches its own save.
		err := done(k, cps[1], requestChanges())
		wantAuthRefusal(t, err, ResumeRefusedUnsettled)
		wantOneSave(t, k, 1, fl)
	})
	t.Run("the loser reads the record after the winner saved", func(t *testing.T) {
		revalidated, winnerDone := make(chan struct{}), make(chan struct{})
		k, cps, fl := two(t, func(k *ckEnv, loser *bool) ResumeAuthorizer {
			if !*loser {
				return k.e.auth.Revalidate
			}
			return func(ctx context.Context) (ResumeDecision, error) {
				d, err := k.e.auth.Revalidate(ctx) // the authorized step still
				close(revalidated)
				<-winnerDone
				return d, err
			}
		})
		errs := make(chan error, 1)
		go func() { errs <- done(k, cps[1], requestChanges()) }()
		<-revalidated
		if err := done(k, cps[0], approve()); err != nil {
			t.Fatal(err)
		}
		close(winnerDone)
		if err := <-errs; !errors.Is(err, ErrResumeRecordChanged) {
			t.Errorf("loser err = %v", err)
		}
		wantOneSave(t, k, 1, fl)
	})
	t.Run("both read before either saves", func(t *testing.T) {
		k, cps, fl := two(t, plain)
		var read sync.WaitGroup
		read.Add(2)
		for _, f := range fl {
			f.afterLoad = func(n int) {
				if n == 2 { // the read of the end; the start read first
					read.Done()
					read.Wait()
				}
			}
		}
		errs := make(chan error, 2)
		for i, cp := range cps {
			v := approve()
			if i == 1 {
				v = requestChanges()
			}
			go func(cp *ResumeRecordCheckpoint, v *runner.ReviewResult) { errs <- done(k, cp, v) }(cp, v)
		}
		var failed []error
		for range cps {
			if err := <-errs; err != nil {
				failed = append(failed, err)
			}
		}
		if len(failed) != 1 || !errors.Is(failed[0], store.ErrReviewRecordStale) {
			t.Fatalf("errors = %v, want exactly one stale save", failed)
		}
		// Both reached the save; the revision check let exactly one through.
		if fl[0].saves != 1 || fl[1].saves != 1 {
			t.Errorf("save attempts = %d and %d", fl[0].saves, fl[1].saves)
		}
		if rec := k.record(); rec.Revision != 2 || rec.Phase != store.ReviewPhaseVerdict {
			t.Errorf("record = %+v", rec)
		}
	})
}

// TestResumeCheckpointRetryAfterAFailedResultStaysRefused follows a clean fix
// whose result could not be saved. The commit stays on the local branch and
// under its exact ref, the record stays at the fix phase, and the next decision
// is the fix again, but a real retry through Run refuses at the verified branch:
// the branch is ahead of origin and nothing proves that the commits are this
// factory's, so it is neither reset nor adopted, the coder does not run again
// and the ref survives. The diagnostic tells a person what to compare.
func TestResumeCheckpointRetryAfterAFailedResultStaysRefused(t *testing.T) {
	k := newCkEnv(t, verdictRow, 0)
	boom := errors.New("disk on fire")
	flaky := &flakyRecords{ResumeRecordStore: k.e.recs, saveErr: func(n int) error { return errIf(n == 2, boom) }}
	var err error
	if k.f.in.Checkpoint, err = NewResumeRecordCheckpoint(flaky, k.az, k.e.auth.Revalidate); err != nil {
		t.Fatal(err)
	}
	commitFixOnce(t, k.f)
	first := k.f.run(context.Background())
	wantOutcome(t, first, ResumeStepFailed, ResumeStepCheckpoint)
	if first.FixSHA == "" || first.PreservedRef != preservedRefPrefix+"resume-fix-"+first.FixSHA {
		t.Fatalf("diagnostics = %q, %q", first.FixSHA, first.PreservedRef)
	}
	before := recordBytes(t, k.e)

	// The store recovered: a restart decides the fix again and builds a new
	// checkpoint on the stored record.
	k.authorize()
	if k.az.Decision.Action != ResumeActionFix || k.az.Record.Phase != store.ReviewPhaseFix {
		t.Fatalf("restart decision = %+v at %s", k.az.Decision, k.az.Record.Phase)
	}
	second := k.f.run(context.Background())
	wantOutcome(t, second, ResumeStepRefused, ResumeStepCheckout)
	for _, want := range []string{rsBranch, "diverged", preservedRefPrefix, "nothing is reset or adopted"} {
		if second.Err == nil || !strings.Contains(second.Err.Error(), want) {
			t.Errorf("diagnostic %q lacks %q", second.Err, want)
		}
	}
	if k.f.coder.calls() != 1 || !bytes.Equal(before, recordBytes(t, k.e)) || second.FixSHA != "" {
		t.Errorf("coder calls = %d, record changed = %v, fix = %q", k.f.coder.calls(), !bytes.Equal(before, recordBytes(t, k.e)), second.FixSHA)
	}
	// Nothing was lost: the ref still holds the first commit and the local
	// branch was not touched; origin was not pushed to.
	if got := gitFixture(t, k.f.clone, "rev-parse", first.PreservedRef); got != first.FixSHA {
		t.Errorf("preserved ref = %s, want %s", got, first.FixSHA)
	}
	if got := gitFixture(t, k.f.clone, "rev-parse", "refs/heads/"+rsBranch); got != first.FixSHA {
		t.Errorf("local branch = %s, want the fix commit %s", got, first.FixSHA)
	}
	k.f.assertNothingPublished()
}

// TestResumeCheckpointCancellationEndsTheStepCanceled cuts the real step during
// the revalidation and the reads of its result save: the step is canceled, not
// failed, and nothing is saved.
func TestResumeCheckpointCancellationEndsTheStepCanceled(t *testing.T) {
	t.Run("during the revalidation of a review", func(t *testing.T) {
		k := newCkEnv(t, reviewRow, 0)
		k.f.reviewer.results = []*runner.ReviewResult{approve()}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		// The fifth closing read is the revalidation of the result save.
		k.e.gh.hook = func(kind string, n int) {
			if kind == "closing" && n == 5 {
				cancel()
			}
		}
		before := recordBytes(t, k.e)
		res := k.f.run(ctx)
		wantOutcome(t, res, ResumeStepCanceled, ResumeStepStopRequested)
		if !errors.Is(res.Err, context.Canceled) || res.Review != nil || !bytes.Equal(before, recordBytes(t, k.e)) {
			t.Errorf("err = %v, review = %+v", res.Err, res.Review)
		}
	})
	t.Run("right after the read of a fix result", func(t *testing.T) {
		k := newCkEnv(t, verdictRow, 0)
		flaky := &flakyRecords{ResumeRecordStore: k.e.recs}
		var err error
		if k.f.in.Checkpoint, err = NewResumeRecordCheckpoint(flaky, k.az, k.e.auth.Revalidate); err != nil {
			t.Fatal(err)
		}
		commitFixOnce(t, k.f)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		flaky.afterLoad = func(n int) {
			if n == 2 {
				cancel()
			}
		}
		res := k.f.run(ctx)
		wantOutcome(t, res, ResumeStepCanceled, ResumeStepStopRequested)
		if rec := k.record(); rec.Phase != store.ReviewPhaseFix || rec.FixSHA != "" || flaky.saves != 1 {
			t.Errorf("record = %+v after %d saves", rec, flaky.saves)
		}
		if res.FixSHA == "" || gitFixture(t, k.f.clone, "rev-parse", res.PreservedRef) != res.FixSHA {
			t.Errorf("the commit is not held by its ref: %q %q", res.FixSHA, res.PreservedRef)
		}
	})
}

func TestResumeAuthorizerRecordCheckpointBinding(t *testing.T) {
	k := newCkEnv(t, reviewRow, 0)
	t.Run("another authorization", func(t *testing.T) {
		az := k.az
		az.Branch = "feat/other"
		if _, err := k.e.auth.RecordCheckpoint(az); err == nil || errors.Is(err, ErrResumeRecordUnsupported) {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("before any authorization", func(t *testing.T) {
		a, err := NewResumeEvidenceAuthorizer(k.e.cfg, k.e.gh.client(), k.e.recs, ResumeTarget{Repo: "o/r", PR: handoffPR, Head: k.f.head})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.RecordCheckpoint(k.az); err == nil {
			t.Error("a checkpoint was built for an authorizer that bound nothing")
		}
	})
	t.Run("a record store that cannot save", func(t *testing.T) {
		a, err := newResumeEvidenceAuthorizer(k.e.cfg, k.e.gh.client(), readOnlyRecords{k.e.recs}, ResumeTarget{Repo: "o/r", PR: handoffPR, Head: k.f.head})
		if err != nil {
			t.Fatal(err)
		}
		az, err := a.Authorize(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.RecordCheckpoint(az); err == nil || errors.Is(err, ErrResumeRecordUnsupported) {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("the authorization carries its record", func(t *testing.T) {
		if k.az.Record.Revision != 1 || k.az.Record.Phase != store.ReviewPhaseReview || k.az.Record.PR != handoffPR {
			t.Errorf("record = %+v", k.az.Record)
		}
		if _, err := NewResumeRecordCheckpoint(nil, k.az, k.e.auth.Revalidate); err == nil {
			t.Error("no store was accepted")
		}
		if _, err := NewResumeRecordCheckpoint(k.e.recs, k.az, nil); err == nil {
			t.Error("no revalidation was accepted")
		}
	})
}

func TestResumeCheckpointRecordIdentity(t *testing.T) {
	ctx := context.Background()
	e := newAuthEnv(t, reviewRow(t, decA))
	az, err := e.auth.Authorize(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// PR #117 has a valid review record with the same head, round and budget.
	other := az.Record
	other.PR, other.Revision = handoffPR+1, 0
	if _, err := e.recs.Save(other); err != nil {
		t.Fatal(err)
	}
	load := func(t *testing.T, pr int) store.ReviewRecord {
		t.Helper()
		rec, err := e.recs.Load(pr)
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	before := load(t, handoffPR)
	other = load(t, other.PR)

	for name, tc := range map[string]struct {
		mutate func(*ResumeAuthorization)
		want   error
	}{
		"swapped PR record": {func(a *ResumeAuthorization) { a.Record = other }, ErrResumeRecordChanged},
		"repository":        {func(a *ResumeAuthorization) { a.Record.Repository = "o/other" }, ErrResumeRecordUnsupported},
		"branch":            {func(a *ResumeAuthorization) { a.Record.Branch = strings.ToUpper(a.Branch) }, ErrResumeRecordChanged},
		"issue":             {func(a *ResumeAuthorization) { a.Record.Issue++ }, ErrResumeRecordChanged},
		"head":              {func(a *ResumeAuthorization) { a.Record.HeadSHA = decB }, ErrResumeRecordUnsupported},
		"zero record":       {func(a *ResumeAuthorization) { a.Record = store.ReviewRecord{} }, ErrResumeRecordUnsupported},
		"legacy decision":   {func(a *ResumeAuthorization) { a.Decision.Legacy = true }, ErrResumeRecordUnsupported},
		"preserved fix without a push effect": {func(a *ResumeAuthorization) {
			a.Record.Phase, a.Record.HeadSHA, a.Record.FixSHA = store.ReviewPhasePush, decB, a.Decision.HeadSHA
			a.Record.PreservedFixRef = preservedRefPrefix + "resume-fix-" + a.Record.FixSHA
			a.Record.Effects = nil
			a.Decision.Round = a.Record.Round + 1
		}, ErrResumeRecordUnsupported},
	} {
		t.Run(name, func(t *testing.T) {
			candidate := az
			tc.mutate(&candidate)
			if cp, err := e.auth.RecordCheckpoint(candidate); cp != nil || !errors.Is(err, tc.want) {
				t.Errorf("RecordCheckpoint returned checkpoint %t and error %v, want %v", cp != nil, err, tc.want)
			}
			if cp, err := NewResumeRecordCheckpoint(e.recs, candidate, e.auth.Revalidate); cp != nil || !errors.Is(err, tc.want) {
				t.Errorf("NewResumeRecordCheckpoint returned checkpoint %t and error %v, want %v", cp != nil, err, tc.want)
			}
			if !reflect.DeepEqual(load(t, before.PR), before) || !reflect.DeepEqual(load(t, other.PR), other) {
				t.Error("refused authorization changed a stored record")
			}
		})
	}

	for name, url := range map[string]string{
		"another authorized repository": "https://github.com/o/other/pull/116",
		"invalid PR URL":                "https://example.com/o/r/pull/116",
	} {
		t.Run(name, func(t *testing.T) {
			candidate := az
			candidate.PRURL = url
			if cp, err := NewResumeRecordCheckpoint(e.recs, candidate, e.auth.Revalidate); cp != nil || !errors.Is(err, ErrResumeRecordChanged) {
				t.Errorf("NewResumeRecordCheckpoint returned checkpoint %t and error %v, want %v", cp != nil, err, ErrResumeRecordChanged)
			}
		})
	}

	t.Run("matching identity with uppercase repository", func(t *testing.T) {
		az.PRURL = "https://github.com/O/R/pull/116"
		cp, err := NewResumeRecordCheckpoint(e.recs, az, e.auth.Revalidate)
		if err != nil {
			t.Fatal(err)
		}
		d := az.Decision
		if err := cp.StepStarted(ctx, d); err != nil {
			t.Fatal(err)
		}
		result := ResumeStepResult{Outcome: ResumeStepDone, Action: d.Action, Round: d.Round, HeadSHA: d.HeadSHA,
			Review: approve(), Provider: "codex", Model: "m1"}
		if err := cp.StepDone(ctx, d, result); err != nil {
			t.Fatal(err)
		}
		after := load(t, before.PR)
		wantKept(t, before, after)
		if after.Phase != store.ReviewPhaseVerdict || after.Verdict == nil || after.Verdict.Verdict != store.ReviewVerdictApprove {
			t.Error("the authorized record did not receive the review verdict")
		}
		if !reflect.DeepEqual(load(t, other.PR), other) {
			t.Error("the checkpoint changed the other record")
		}
	})
}

// readOnlyRecords hides the Save of a record store.
type readOnlyRecords struct{ r ResumeRecordReader }

func (r readOnlyRecords) Repository() string                      { return r.r.Repository() }
func (r readOnlyRecords) Load(pr int) (store.ReviewRecord, error) { return r.r.Load(pr) }
