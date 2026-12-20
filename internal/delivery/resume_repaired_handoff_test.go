package delivery

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

func reopenRepairedHandoffStore(t *testing.T, k *ckEnv) {
	t.Helper()
	root := filepath.Join(filepath.Dir(k.e.lock.Path()), "..", "..", "..")
	if err := k.e.lock.Release(); err != nil {
		t.Fatal(err)
	}
	lock, err := store.AcquireRepoLock(root, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Release() })
	k.e.lock = lock
	k.e.recs, err = lock.ReviewRecords()
	if err != nil {
		t.Fatal(err)
	}
}

func cancelAfterRepairedHandoffIntent(t *testing.T, k *ckEnv) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	k.f.in.Checkpoint = stopAfterResumeIntent{k.cp, cancel}
	wantOutcome(t, k.f.run(ctx), ResumeStepCanceled, ResumeStepStopRequested)
	k.f.assertGone(k.f.wtPath())
}

func TestResumeReviewAfterOrdinaryRepairedHandoff(t *testing.T) {
	k := ordinaryRepairedFix(t, 2, 0, stopAtHeldReview)
	k.authorize()
	before, d := k.record(), k.az.Decision
	if d.Action != ResumeActionReview || d.Round != 1 || d.MaxRounds != 2 || d.RecordedMax != 3 ||
		d.HeadSHA != k.f.head || d.Handoff == nil || len(d.repairEffects) != 4 {
		t.Fatalf("same-round decision = %+v", d)
	}
	cancelAfterRepairedHandoffIntent(t, k)
	started := k.record()
	wantKept(t, before, started)
	if !slices.Equal(started.Effects, before.Effects) || started.Verdict != nil ||
		started.Phase != store.ReviewPhaseReview || k.f.reviewer.calls != 0 ||
		!matchesBoundHandoff(started.ResumeHandoff, d.Handoff, d.Round, d.HeadSHA) {
		t.Fatalf("same-round intent = %+v", started)
	}

	reopenRepairedHandoffStore(t, k)
	verifyRepairedHandoffRefusals(t, k)
	k.authorize()
	if !sameResumeStep(d, k.az.Decision) {
		t.Fatalf("restart selected %+v, want %+v", k.az.Decision, d)
	}
	k.f.reviewer.results = []*runner.ReviewResult{approve()}
	k.f.reviewer.onCall = func() {
		if got := gitFixture(t, k.f.wtPath(), "rev-parse", "HEAD"); got != d.HeadSHA {
			t.Errorf("reviewer head = %s, want %s", got, d.HeadSHA)
		}
	}
	wantOutcome(t, k.f.run(context.Background()), ResumeStepDone, "")
	after := k.record()
	wantKept(t, started, after)
	if after.Phase != store.ReviewPhaseVerdict || after.Verdict.Verdict != runner.VerdictApprove ||
		!reflect.DeepEqual(after.ResumeHandoff, started.ResumeHandoff) || !slices.Equal(after.Effects, started.Effects) ||
		k.f.coder.calls() != 0 || !strings.Contains(k.f.reviewer.prompts[0], "1/2") {
		t.Fatalf("same-round verdict = %+v", after)
	}
	_, err := k.tryDecide()
	wantAuthRefusal(t, err, ResumeRefusedUnsettled) // No evidence of a published verdict.
	k.e.gh.set(func(g *authGH) { g.events[0].ID = "LE_replaced" })
	_, err = k.tryDecide()
	wantAuthRefusal(t, err, ResumeRefusedHandoff)
	k.f.assertNothingPublished()
}

func TestResumeFixAndNextReviewAfterOrdinaryRepairedHandoff(t *testing.T) {
	k := ordinaryRepairedFix(t, 2, 0, stopAtHeldFix)
	k.authorize()
	before, d := k.record(), k.az.Decision
	if d.Action != ResumeActionFix || d.Round != 1 || d.MaxRounds != 2 || d.RecordedMax != 3 ||
		d.HeadSHA != k.f.head || d.Handoff == nil || d.reviewCommentID != "IC_3" || len(d.repairEffects) != 5 {
		t.Fatalf("repaired Fix decision = %+v", d)
	}
	cancelAfterRepairedHandoffIntent(t, k)
	started := k.record()
	wantKept(t, before, started)
	if !slices.Equal(started.Effects, before.Effects) || !reflect.DeepEqual(started.Verdict, before.Verdict) ||
		started.Phase != store.ReviewPhaseFix || k.f.coder.calls() != 0 ||
		!matchesBoundHandoff(started.ResumeHandoff, d.Handoff, d.Round, d.HeadSHA) {
		t.Fatalf("fix intent = %+v", started)
	}

	reopenRepairedHandoffStore(t, k)
	k.authorize()
	if !sameResumeStep(d, k.az.Decision) {
		t.Fatalf("restart selected %+v, want %+v", k.az.Decision, d)
	}
	k.f.coderDoes(func(_ int, prompt, dir string) (*runner.CoderResult, error) {
		if !strings.Contains(prompt, "review round 1/2") || !strings.Contains(prompt, d.Review.Comments[0].Comment) ||
			gitFixture(t, dir, "rev-parse", "HEAD") != d.HeadSHA {
			t.Fatal("Developer received the wrong prompt or checkout")
		}
		commitFix(t, dir, "fix.txt")
		return fixSuccess()
	})
	res := k.f.run(context.Background())
	wantOutcome(t, res, ResumeStepDone, "")
	fixed := k.record()
	wantKept(t, started, fixed)
	wantEffects(t, "held fix result", fixed, append(slices.Clone(started.Effects),
		pushEffect(1, d.HeadSHA, res.FixSHA, store.ReviewEffectAbsent))...)
	if fixed.Phase != store.ReviewPhasePush || fixed.FixSHA != res.FixSHA ||
		!reflect.DeepEqual(fixed.ResumeHandoff, started.ResumeHandoff) ||
		gitFixture(t, k.f.clone, "rev-parse", res.PreservedRef) != res.FixSHA || k.f.remoteHead() != d.HeadSHA {
		t.Fatalf("local fix result = %+v, record = %+v", res, fixed)
	}
	reopenRepairedHandoffStore(t, k)
	push := k.decideAgain()
	if push.Action != ResumeActionPushFix || push.HeadSHA != d.HeadSHA || push.FixSHA != res.FixSHA ||
		!reflect.DeepEqual(push.Handoff, d.Handoff) {
		t.Fatalf("pending push after restart = %+v", push)
	}
	k.e.gh.set(func(g *authGH) {
		c := g.comments[0]
		c.ID, c.CreatedAt = "IC_foreign", c.CreatedAt.Add(-time.Second)
		c.Body = formatReviewComment(2, 3, "codex", "m1", res.FixSHA, runner.VerdictApprove, approve().Summary, nil)
		g.comments = append([]github.PRComment{c}, g.comments...)
	})
	_, err := k.tryDecide()
	wantAuthRefusal(t, err, ResumeRefusedUnsettled)
	k.e.gh.set(func(g *authGH) { g.comments = g.comments[1:] })
	k.f.assertNothingPublished()

	// Advance only the test's bare origin and fake gh to simulate readback.
	gitFixture(t, k.f.clone, "push", "-q", "origin", res.PreservedRef+":refs/heads/"+rsBranch)
	k.f.head = res.FixSHA
	k.e.gh.set(func(g *authGH) { g.head = res.FixSHA })
	k.confirmFixturePush()
	k.authorize()
	next := k.az.Decision
	if next.Action != ResumeActionReview || next.HeadSHA != res.FixSHA || next.Round != 2 ||
		next.MaxRounds != 2 || next.RecordedMax != 3 || !reflect.DeepEqual(next.Handoff, d.Handoff) {
		t.Fatalf("landed next review = %+v", next)
	}
	cancelAfterRepairedHandoffIntent(t, k)
	review := k.record()
	settled := append(slices.Clone(d.repairEffects), pushEffect(1, d.HeadSHA, res.FixSHA, store.ReviewEffectConfirmed))
	if review.Revision != fixed.Revision+2 || review.Round != 2 || review.HeadSHA != res.FixSHA ||
		review.PreviousRepairedFix == nil || !slices.Equal(review.PreviousRepairedFix.Effects, settled) ||
		review.ResumeHandoff.LandedFix.ReviewCommentID != d.reviewCommentID || len(review.Effects) != 0 ||
		review.FixSHA != "" || review.Escalation != nil || review.Verdict != nil || k.f.reviewer.calls != 0 {
		t.Fatalf("next round intent = %+v", review)
	}

	reopenRepairedHandoffStore(t, k)
	verifyRepairedHandoffRefusals(t, k)
	k.e.cfg.Reviewer.MaxRounds = 1
	_, err = k.tryDecide()
	wantAuthRefusal(t, err, ResumeRefusedRounds)
	k.e.cfg.Reviewer.MaxRounds = 2
	k.f.head = d.HeadSHA
	k.e.gh.set(func(g *authGH) { g.head = d.HeadSHA })
	_, err = k.tryDecide()
	wantAuthRefusal(t, err, ResumeRefusedForeign)
	k.f.head = res.FixSHA
	k.e.gh.set(func(g *authGH) { g.head = res.FixSHA })
	k.authorize()
	if !sameResumeStep(next, k.az.Decision) {
		t.Fatalf("restart selected %+v, want %+v", k.az.Decision, next)
	}
	k.f.reviewer.results = []*runner.ReviewResult{approve()}
	k.f.reviewer.onCall = func() {
		if got := gitFixture(t, k.f.wtPath(), "rev-parse", "HEAD"); got != res.FixSHA {
			t.Errorf("reviewer head = %s, want %s", got, res.FixSHA)
		}
	}
	wantOutcome(t, k.f.run(context.Background()), ResumeStepDone, "")
	after := k.record()
	wantKept(t, review, after)
	if after.Phase != store.ReviewPhaseVerdict || after.Verdict.Verdict != runner.VerdictApprove ||
		!reflect.DeepEqual(after.ResumeHandoff, review.ResumeHandoff) ||
		!reflect.DeepEqual(after.PreviousRepairedFix, review.PreviousRepairedFix) || len(after.Effects) != 0 ||
		k.f.coder.calls() != 1 || !strings.Contains(k.f.reviewer.prompts[0], "2/2") {
		t.Fatalf("next round verdict = %+v", after)
	}
	_, err = k.tryDecide()
	wantAuthRefusal(t, err, ResumeRefusedUnsettled)
	if err := k.e.auth.PromoteRecordedHandoff(context.Background()); !errors.Is(err, ErrResumeRecordUnsupported) {
		t.Fatalf("repaired predecessor authorized promotion: %v", err)
	}
	k.e.gh.set(func(g *authGH) { g.comments[0].ID = "IC_replaced" })
	_, err = k.tryDecide()
	var refusal *ResumeRefusal
	if !errors.As(err, &refusal) || !strings.Contains(refusal.Detail, "carried review comment") {
		t.Fatalf("the stored verdict did not reprove the repair evidence: %v", err)
	}
	k.f.assertNothingPublished()
}

func TestResumeRepairedFixRefusesAheadLocalPRBranch(t *testing.T) {
	writer := ordinaryRepairedFixAtRound(t, 1, 1, 0, stopAtHeldFix)
	k := writer.ckEnv
	ref := "refs/heads/" + rsBranch
	local := gitFixture(t, writer.dir, "rev-parse", ref)
	if local == k.f.head || gitFixture(t, writer.dir, "rev-parse", ref+"^") != k.f.head {
		t.Fatal("the stopped Developer did not leave an unpublished commit on the PR branch")
	}
	// Import the ahead local ref into the resume clone to model the ordinary
	// and resumed worktrees sharing one repository. Origin stays at the
	// reviewed SHA, and no worktree holds the PR branch when resume starts.
	gitFixture(t, k.f.clone, "fetch", "-q", writer.dir, ref+":"+ref)

	k.authorize()
	before, d := k.record(), k.az.Decision
	if before.Phase != store.ReviewPhaseFix || d.Action != ResumeActionFix || d.Handoff == nil || d.HeadSHA != k.f.head {
		t.Fatalf("the remote evidence did not authorize the pending fix: %+v", d)
	}
	res := k.f.run(context.Background())
	wantOutcome(t, res, ResumeStepRefused, ResumeStepCheckout)
	if !errors.Is(res.Err, git.ErrBranchDiverged) || k.f.coder.calls() != 0 || k.f.reviewer.calls != 0 ||
		res.FixSHA != "" || res.PreservedRef != "" {
		t.Fatalf("the checkout refusal dispatched a harness or adopted the stopped Developer's commit: %+v", res)
	}
	if got := gitFixture(t, k.f.clone, "rev-parse", ref); got != local {
		t.Fatalf("local PR branch moved from %s to %s", local, got)
	}
	after := k.record()
	wantKept(t, before, after)
	if after.Phase != store.ReviewPhaseFix || after.FixSHA != "" || !slices.Equal(after.Effects, before.Effects) ||
		!matchesBoundHandoff(after.ResumeHandoff, d.Handoff, d.Round, d.HeadSHA) {
		t.Fatalf("checkout refusal recorded more than the fix intent: %+v", after)
	}
	k.f.assertGone(k.f.wtPath())
	k.f.assertNothingPublished()
}

func TestResumeRepairedRoundTwoFixAfterWrongBranchReport(t *testing.T) {
	writer := ordinaryRepairedFixAtRound(t, 2, 1, 0, stopAtHeldWrongFixBranch)
	k := writer.ckEnv
	k.e.cfg.Reviewer.MaxRounds = 3
	before := k.record()
	if before.Round != 2 || before.Phase != store.ReviewPhaseFix || before.FixSHA != "" || before.Escalation == nil ||
		before.Escalation.Kind != store.ReviewEscalationTechnical || before.Escalation.Reason != string(wrongFixBranch) ||
		!hasRecordedRepair(before) || len(writer.gh.pushes) != 2 || len(k.e.gh.comments) != 4 {
		t.Fatalf("ordinary writer did not reach the round-two wrong-branch stop: %+v", before)
	}
	wrongRef := "refs/heads/" + unexpectedFixBranch
	wrongSHA := gitFixture(t, writer.dir, "rev-parse", wrongRef)
	// Make the stopped coder's branch visible locally, as it would be in a
	// repo shared by the ordinary and resumed worktrees.
	gitFixture(t, k.f.clone, "fetch", "-q", writer.dir, wrongRef+":"+wrongRef)
	k.authorize()
	d := k.az.Decision
	if d.Action != ResumeActionFix || d.Round != 2 || d.HeadSHA != before.HeadSHA ||
		d.reviewCommentID != "IC_3" || k.f.in.Branch != rsBranch {
		t.Fatalf("wrong-branch recovery selected %+v on %s", d, k.f.in.Branch)
	}
	cancelAfterRepairedHandoffIntent(t, k)
	started := k.record()
	wantKept(t, before, started)
	if !reflect.DeepEqual(before.Effects, started.Effects) || !matchesBoundHandoff(started.ResumeHandoff, d.Handoff, d.Round, d.HeadSHA) {
		t.Fatalf("recovered start = %+v", started)
	}
	reopenRepairedHandoffStore(t, k)
	k.authorize()
	labels := slices.Clone(k.e.gh.labels)
	k.e.gh.set(func(g *authGH) { g.labels = append(g.labels, needsHumanReviewLabel) })
	wantOutcome(t, k.f.run(context.Background()), ResumeStepRefused, ResumeStepUnauthorized)
	if k.f.coder.calls() != 0 || !reflect.DeepEqual(started, k.record()) {
		t.Fatal("human hold allowed the resumed fix to start")
	}
	k.e.gh.set(func(g *authGH) { g.labels = labels })
	k.authorize()
	if !sameResumeStep(d, k.az.Decision) {
		t.Fatalf("restart selected %+v, want %+v", k.az.Decision, d)
	}
	k.f.coderDoes(func(_ int, prompt, dir string) (*runner.CoderResult, error) {
		if !strings.Contains(prompt, "review round 2/3") ||
			gitFixture(t, dir, "symbolic-ref", "--short", "HEAD") != rsBranch ||
			gitFixture(t, dir, "rev-parse", "HEAD") != d.HeadSHA ||
			gitFixture(t, dir, "status", "--porcelain", "--untracked-files=all") != "" ||
			gitFixture(t, dir, "ls-tree", "HEAD", "--", "wrong-branch.txt") != "" {
			t.Fatal("the resumed coder did not receive a clean checkout of the original reviewed branch")
		}
		commitFix(t, dir, "resumed-round-two.txt")
		return fixSuccess()
	})
	res := k.f.run(context.Background())
	wantOutcome(t, res, ResumeStepDone, "")
	fixed := k.record()
	wantKept(t, started, fixed)
	wantEffects(t, "wrong-branch fix retry", fixed, append(slices.Clone(started.Effects),
		pushEffect(2, d.HeadSHA, res.FixSHA, store.ReviewEffectAbsent))...)
	if fixed.FixSHA != res.FixSHA || fixed.FixSHA == wrongSHA ||
		gitFixture(t, k.f.clone, "rev-parse", res.PreservedRef+"^") != d.HeadSHA ||
		gitFixture(t, k.f.clone, "rev-parse", wrongRef) != wrongSHA {
		t.Fatalf("retry adopted or changed the stopped coder's work: %+v", res)
	}
	k.f.assertNothingPublished()
	reopenRepairedHandoffStore(t, k)
	push := k.decideAgain()
	if push.Action != ResumeActionPushFix || push.FixSHA != res.FixSHA || !reflect.DeepEqual(push.Handoff, d.Handoff) {
		t.Fatalf("pending fix after restart = %+v", push)
	}

	// Simulate the exact fix landing on the test origin and in fake gh.
	gitFixture(t, k.f.clone, "push", "-q", "origin", res.PreservedRef+":refs/heads/"+rsBranch)
	k.f.head = res.FixSHA
	k.e.gh.set(func(g *authGH) { g.head = res.FixSHA })
	k.confirmFixturePush()
	k.authorize()
	next := k.az.Decision
	if next.Action != ResumeActionReview || next.Round != 3 || next.HeadSHA != res.FixSHA ||
		!reflect.DeepEqual(next.Handoff, d.Handoff) {
		t.Fatalf("landed round-three decision = %+v", next)
	}
	cancelAfterRepairedHandoffIntent(t, k)
	reopenRepairedHandoffStore(t, k)
	review := k.record()
	if !sameResumeStep(k.decideAgain(), next) || review.ResumeHandoff.LandedFix.EscalationReason != string(wrongFixBranch) ||
		review.PreviousRepairedFix == nil || !slices.Equal(review.PreviousRepairedFix.Effects, next.repairEffects) {
		t.Fatalf("round-three checkpoint lost the original stop or repair chain: %+v", review)
	}
	k.f.assertNothingPublished()
}

func verifyRepairedHandoffRefusals(t *testing.T, k *ckEnv) {
	t.Helper()
	g := k.e.gh
	comments, labels, events := slices.Clone(g.comments), slices.Clone(g.labels), slices.Clone(g.events)
	before := k.record()
	for _, tc := range []struct {
		name string
		edit func(*authGH)
		code ResumeRefusalCode
	}{
		{"prior review replaced", func(g *authGH) { g.comments[0].ID = "IC_replaced" }, ResumeRefusedUnsettled},
		{"prior review edited", editedReview, ResumeRefusedHandoff},
		{"two prior reviews share a second", func(g *authGH) { g.comments[1].CreatedAt = g.comments[0].CreatedAt }, ResumeRefusedUnsettled},
		{"original label event replaced", func(g *authGH) { g.events[0].ID = "LE_replaced" }, ResumeRefusedHandoff},
		{"hold removed and reapplied", func(g *authGH) {
			e := g.events[0]
			e.ID, e.Removed, e.CreatedAt = "LE_removed", true, e.CreatedAt.Add(time.Second)
			g.events = append(g.events, e, labelEvent("LE_new", e.Label, g.viewer, e.CreatedAt.Add(time.Second)))
		}, ResumeRefusedHandoff},
		{"human hold", func(g *authGH) { g.labels = append(g.labels, needsHumanReviewLabel) }, ResumeRefusedAutomationStopped},
		{"label gone", func(g *authGH) { g.labels = []string{"agent:claude"} }, ResumeRefusedHandoff},
		{"competing old review", func(g *authGH) {
			c := g.comments[0]
			c.ID, c.CreatedAt = "IC_spoof", c.CreatedAt.Add(-time.Second)
			g.comments = append([]github.PRComment{c}, g.comments...)
		}, ResumeRefusedUnsettled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g.set(tc.edit)
			defer g.set(func(g *authGH) {
				g.comments, g.labels, g.events = slices.Clone(comments), slices.Clone(labels), slices.Clone(events)
			})
			_, err := k.tryDecide()
			wantAuthRefusal(t, err, tc.code)
			if !reflect.DeepEqual(before, k.record()) {
				t.Fatal("refusal changed the checkpoint")
			}
		})
	}
}

func TestRepairedHandoffRevalidatesBeforeDispatchAndVerdictSave(t *testing.T) {
	k := ordinaryRepairedFix(t, 1, 0, stopAtHeldReview)
	k.authorize()
	before := k.record()
	r := &flakyRecords{ResumeRecordStore: k.e.recs}
	r.afterLoad = func(int) {
		var err error
		before, err = k.e.recs.Save(before)
		if err != nil {
			t.Fatal(err)
		}
	}
	var err error
	k.f.in.Checkpoint, err = NewResumeRecordCheckpoint(r, k.az, k.e.auth.Revalidate)
	if err != nil {
		t.Fatal(err)
	}
	res := k.f.run(context.Background())
	wantOutcome(t, res, ResumeStepRefused, ResumeStepCheckpoint)
	if !errors.Is(res.Err, store.ErrReviewRecordStale) || k.f.reviewer.calls != 0 || !reflect.DeepEqual(before, k.record()) {
		t.Fatalf("raced save changed the checkpoint or dispatched: %+v", res)
	}

	k.authorize()
	cancelAfterRepairedHandoffIntent(t, k)
	started := k.record()
	k.authorize()
	k.f.reviewer.results = []*runner.ReviewResult{approve()}
	k.f.reviewer.onCall = func() {
		// Leave the SHA, label set and comment count intact.
		k.e.gh.set(func(g *authGH) { g.events[0].ID = "LE_replaced" })
	}
	res = k.f.run(context.Background())
	wantOutcome(t, res, ResumeStepRefused, ResumeStepUnauthorized)
	if res.Review != nil || !reflect.DeepEqual(started, k.record()) {
		t.Fatalf("changed handoff saved a verdict: %+v", res)
	}
	k.f.assertNothingPublished()
}

func TestRepairedHandoffRefusesUnsupportedEvidence(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*store.ReviewRecord)
		code ResumeRefusalCode
	}{
		{"lapsed coverage", func(r *store.ReviewRecord) { r.Coverage = store.ReviewCoverageLapsed }, ResumeRefusedHandoff},
		{"unconfirmed repair", func(r *store.ReviewRecord) { r.Effects[1].State = store.ReviewEffectPending }, ResumeRefusedHandoff},
		{"another effect after the label", func(r *store.ReviewRecord) {
			r.Effects = append(r.Effects, repairEffect(r.Round, r.HeadSHA, decG, store.ReviewEffectPending))
		}, ResumeRefusedHandoff},
		{"fix after the stop without a resume binding", func(r *store.ReviewRecord) {
			r.Phase, r.FixSHA = store.ReviewPhasePush, decG
			r.Effects = append(r.Effects, pushEffect(r.Round, r.HeadSHA, decG, store.ReviewEffectConfirmed))
		}, ResumeRefusedRecord},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := ordinaryRepairedFix(t, 1, 0, stopAtHeldFix)
			before := k.record()
			// Inject the input to the pure decision without mutating the
			// immutable effects that the ordinary writer already confirmed.
			k.authorize()
			snap, err := k.e.auth.snapshot(context.Background(), k.e.recs.Load, k.e.gh.client().FetchPRClosingEvidence)
			if err != nil {
				t.Fatal(err)
			}
			in := ResumeInput{
				Candidate: ResumeCandidate{Repo: "o/r", Number: handoffPR, Head: k.f.head, Evidence: snap.ev, Claim: snap.claim},
				History:   snap.history, Record: snap.record, ConfiguredMaxRounds: 2,
			}
			tc.edit(&in.Record)
			_, err = DecideResume(in)
			wantAuthRefusal(t, err, tc.code)
			if !reflect.DeepEqual(before, k.record()) {
				t.Fatal("refusal changed the record")
			}
		})
	}
}
