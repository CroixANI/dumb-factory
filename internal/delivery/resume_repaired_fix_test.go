package delivery

import (
	"context"
	"errors"
	"log/slog"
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

type repairedFixStop int

const (
	stopAtFix repairedFixStop = iota
	stopAtReviewComment
	stopAfterPush
	stopAfterPendingPush
	stopBeforePendingPushLands
	stopAtHeldFix
	stopAtHeldIncompleteFix
	stopAtHeldWrongFixBranch
	stopAtHeldReview
	stopAtHeldGate
)

const unexpectedFixBranch = "unexpected-fix"

// ordinaryRepairedFix runs the ordinary loop through one repair per prior
// approval, then (when requested) through the fix and the next conflict gate.
func ordinaryRepairedFix(t *testing.T, approvals, after int, stop repairedFixStop) *ckEnv {
	t.Helper()
	return ordinaryRepairedFixAtRound(t, 1, approvals, after, stop).ckEnv
}

func ordinaryRepairedFixAtRound(t *testing.T, round, approvals, after int, stop repairedFixStop) *ordinaryRepairFixture {
	t.Helper()
	reviewer := &fakeReviewer{}
	for i := 1; i < round; i++ {
		reviewer.results = append(reviewer.results, requestChanges())
	}
	for i := 0; i < approvals; i++ {
		reviewer.results = append(reviewer.results, approve())
	}
	reviewer.results = append(reviewer.results, requestChanges())
	developer := successCoder()
	developer.result.Branch = strPtr(rsBranch)
	k := newOrdinaryRepairFixture(t, reviewer, developer)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	l, r := k.loop, k.loop.conflicts
	l.newCoder = func(int) runner.Coder { return developer }
	l.checkoutHead = func(context.Context, string, string, string) (string, error) {
		return gitFixture(t, k.dir, "rev-parse", "HEAD"), nil
	}
	developer.onCall = func() {
		if developer.calls < round {
			commitFix(t, k.dir, "earlier-fix.txt")
			return
		}
		switch stop {
		case stopAtFix:
			developer.err = context.Canceled
		case stopAtHeldFix:
			developer.err = errors.New("ordinary Developer failed")
		case stopAtHeldIncompleteFix:
			developer.result.Status = "failed"
		case stopAtHeldWrongFixBranch:
			gitFixture(t, k.dir, "switch", "-q", "-c", unexpectedFixBranch)
			commitFix(t, k.dir, "wrong-branch.txt")
			developer.result.Branch = strPtr(unexpectedFixBranch)
			return
		}
		commitFix(t, k.dir, "ordinary-fix.txt")
	}
	if stop == stopAtHeldReview {
		reviewer.errs = make([]error, round+approvals)
		reviewer.errs[round+approvals-1] = errors.New("ordinary reviewer failed")
	}
	comment := l.comment
	l.comment = func(ctx context.Context, repo, url, body string) error {
		err := comment(ctx, repo, url, body)
		if stop == stopAtReviewComment && len(k.e.gh.comments) == round+approvals {
			cancel()
			return ctx.Err()
		}
		return err
	}
	l.addLabel = func(ctx context.Context, repo, url, label string, guard func(context.Context) error) error {
		if err := k.gh.addLabelIf(ctx, repo, url, label, guard); err != nil {
			return err
		}
		k.e.gh.set(func(g *authGH) {
			at := g.comments[len(g.comments)-1].CreatedAt.Add(time.Second)
			g.labels = append(g.labels, label)
			g.events = append(g.events, labelEvent("LE_1", label, g.viewer, at))
		})
		return nil
	}
	r.maxRepairs = approvals + after
	check := r.check
	r.check = func(ctx context.Context, dir, base, head string) (git.MergeCheck, error) {
		repairs := len(k.host.coderPrompts)
		if stop == stopAtHeldGate && repairs == approvals+after {
			// Fail the refreshed merge check at the new head, before round 2.
			return git.MergeCheck{}, git.ErrMergeCheck
		}
		started := min(approvals, reviewer.calls-(round-1))
		k.host.conflicts[head] = repairs < started || developer.calls >= round && repairs < approvals+after
		return check(ctx, dir, base, head)
	}
	push := r.push
	l.push = func(ctx context.Context, repo, dir, branch, head string, logger *slog.Logger) (string, error) {
		pushed, err := push(ctx, repo, dir, branch, head, logger)
		k.host.head = pushed
		if developer.calls == round && after == 0 {
			cancel()
			if stop == stopAfterPendingPush {
				return "", ctx.Err()
			}
		}
		return pushed, err
	}
	r.push = func(ctx context.Context, repo, dir, branch, head string, logger *slog.Logger) (string, error) {
		last := developer.calls >= round && len(k.host.coderPrompts) == approvals+after
		if last && stop == stopBeforePendingPushLands {
			cancel()
			return "", ctx.Err()
		}
		pushed, err := push(ctx, repo, dir, branch, head, logger)
		if last && stop != stopAtHeldGate {
			cancel()
			if stop == stopAfterPendingPush {
				return "", ctx.Err()
			}
		}
		return pushed, err
	}
	want := reviewCanceled
	if stop >= stopAtHeldFix {
		want = reviewEscalated
	}
	if got := l.run(ctx); got != want {
		t.Fatalf("ordinary review ended %v, want %v", got, want)
	}
	k.f.head = k.f.remoteHead()
	if l.warnings() != 0 && stop != stopAtHeldGate || k.gh.readies != 0 ||
		k.f.head != k.e.gh.head || k.f.head == k.gh.initialHead {
		t.Fatalf("unexpected ordinary writer state: %+v", k.record())
	}
	return k
}

func TestResumeFixAfterOrdinaryRepair(t *testing.T) {
	for name, stop := range map[string]repairedFixStop{
		"confirmed review": stopAtFix, "pending review with exact readback": stopAtReviewComment,
	} {
		t.Run(name, func(t *testing.T) {
			k := ordinaryRepairedFix(t, 2, 0, stop)
			k.authorize()
			before, d := k.record(), k.az.Decision
			if d.Action != ResumeActionFix || d.Round != 1 || d.MaxRounds != 2 || d.RecordedMax != 3 ||
				d.HeadSHA != k.f.head || d.reviewCommentID != "IC_3" || len(before.Effects) != 5 {
				t.Fatalf("unexpected Fix at repaired head: %+v, %+v", d, before)
			}
			k.f.step.WaitProvider = nil
			k.f.coderDoes(func(_ int, prompt, dir string) (*runner.CoderResult, error) {
				if !strings.Contains(prompt, "review round 1/2") || !strings.Contains(prompt, d.Review.Comments[0].Comment) ||
					gitFixture(t, dir, "rev-parse", "HEAD") != k.f.head {
					t.Fatal("wrong fix prompt or checkout")
				}
				return nil, quotaErr(time.Time{})
			})
			wantOutcome(t, k.f.run(context.Background()), ResumeStepPaused, ResumeStepQuota)
			started := k.record()
			want := before
			want.Effects = slices.Clone(before.Effects)
			if stop == stopAtReviewComment {
				want.Revision++
				want.UpdatedAt = started.UpdatedAt
				want.Phase = store.ReviewPhaseFix
				want.Effects[4].State, want.Effects[4].CommentID = store.ReviewEffectConfirmed, d.reviewCommentID
			}
			if !reflect.DeepEqual(started, want) {
				t.Fatalf("fix intent %+v, want %+v", started, want)
			}

			k.authorize()
			if !sameResumeStep(d, k.az.Decision) {
				t.Fatalf("fix at restart = %+v, want %+v", k.az.Decision, d)
			}
			commitFixOnce(t, k.f)
			result := k.f.run(context.Background())
			wantOutcome(t, result, ResumeStepDone, "")
			after := k.record()
			wantKept(t, started, after)
			wantEffects(t, "fix result", after, append(want.Effects, pushEffect(1, k.f.head, result.FixSHA, store.ReviewEffectAbsent))...)
			push := k.decideAgain()
			if push.Action != ResumeActionPushFix || push.FixSHA != result.FixSHA ||
				gitFixture(t, k.f.clone, "rev-parse", result.PreservedRef) != result.FixSHA {
				t.Fatalf("restart lost the fix proof: %+v, %+v", push, result)
			}
			k.e.gh.set(editedReview)
			_, err := k.tryDecide()
			wantAuthRefusal(t, err, ResumeRefusedUnsettled)
			k.f.assertNothingPublished()
		})
	}
}

func TestResumeNextReviewAfterOrdinaryRepairedFix(t *testing.T) {
	for _, tc := range []struct {
		name          string
		before, after int
		stop          repairedFixStop
	}{
		{"repair before the fix", 1, 0, stopAfterPush},
		{"pending fix landed after repair", 1, 0, stopAfterPendingPush},
		{"repair after the fix", 0, 1, stopAfterPush},
		{"repairs on both sides and final pending repair landed", 2, 2, stopAfterPendingPush},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := ordinaryRepairedFix(t, tc.before, tc.after, tc.stop)
			k.authorize()
			before, d := k.record(), k.az.Decision
			if before.Phase != store.ReviewPhasePush || d.Action != ResumeActionReview || d.HeadSHA != k.f.head ||
				d.Round != 2 || d.MaxRounds != 2 || d.RecordedMax != 3 || d.Review != nil || len(d.repairEffects) != 2*tc.before+2+tc.after {
				t.Fatalf("next review = %+v from %+v", d, before)
			}
			k.f.step.WaitProvider = nil
			k.f.reviewer.errs = []error{quotaErr(time.Time{})}
			k.f.reviewer.results = []*runner.ReviewResult{nil, approve()}
			k.f.reviewer.onCall = func() {
				if head := gitFixture(t, k.f.wtPath(), "rev-parse", "HEAD"); head != d.HeadSHA {
					t.Errorf("reviewer dispatched at %s, want %s", head, d.HeadSHA)
				}
			}
			wantOutcome(t, k.f.run(context.Background()), ResumeStepPaused, ResumeStepQuota)
			started := k.record()
			proof := started.PreviousRepairedFix
			effects := slices.Clone(before.Effects)
			effects[len(effects)-1].State = store.ReviewEffectConfirmed
			want := before
			want.Revision++
			want.UpdatedAt = started.UpdatedAt
			want.HeadSHA, want.Round, want.Phase = d.HeadSHA, 2, store.ReviewPhaseReview
			want.Verdict, want.Effects, want.FixSHA, want.PreviousRepairedFix = nil, nil, "", proof
			if !reflect.DeepEqual(started, want) || proof == nil || !slices.Equal(proof.Effects, effects) ||
				proof.ReviewedSHA != before.HeadSHA || proof.FixSHA != before.FixSHA {
				t.Fatalf("next round start = %+v, proof = %+v, want %+v", started, proof, effects)
			}
			k.authorize()
			if !sameResumeStep(d, k.az.Decision) {
				t.Fatalf("restart picked %+v, want %+v", k.az.Decision, d)
			}
			wantOutcome(t, k.f.run(context.Background()), ResumeStepDone, "")
			after := k.record()
			wantKept(t, started, after)
			if after.Phase != store.ReviewPhaseVerdict || after.Verdict == nil ||
				!reflect.DeepEqual(proof, after.PreviousRepairedFix) || len(after.Effects) != 0 ||
				k.f.coder.calls() != 0 || !strings.Contains(k.f.reviewer.prompts[1], "2/2") {
				t.Fatalf("next review result = %+v", after)
			}
			k.f.assertNothingPublished()
		})
	}
}

func TestResumeRepairedFixRefusesChangedHistory(t *testing.T) {
	for name, change := range map[string]func(*authGH){
		"missing pending comment": func(g *authGH) { g.comments = g.comments[:1] },
		"replaced prior approval": editedReview,
		"prior approval shares the actionable review second": func(g *authGH) {
			g.comments[0].CreatedAt = g.comments[1].CreatedAt
		},
		"competing prior approval": func(g *authGH) {
			g.comments = append(g.comments, legacyComment(3, g.viewer, g.comments[0].Body))
		},
	} {
		t.Run(name, func(t *testing.T) {
			k := ordinaryRepairedFix(t, 1, 0, stopAtReviewComment)
			before := k.record()
			k.e.gh.set(change)
			_, err := k.tryDecide()
			wantAuthRefusal(t, err, ResumeRefusedUnsettled)
			if !reflect.DeepEqual(before, k.record()) {
				t.Fatal("refusal changed the record")
			}
		})
	}
}

func TestResumeRepairedFixRefusesAnUnprovenTip(t *testing.T) {
	for _, tc := range []struct {
		name string
		code ResumeRefusalCode
		stop repairedFixStop
		head func(store.ReviewRecord) string
	}{
		{"intermediate fix", ResumeRefusedUnsettled, stopAfterPendingPush, func(r store.ReviewRecord) string { return r.FixSHA }},
		{"rolled back before the reviewed head", ResumeRefusedForeign, stopAfterPush, func(r store.ReviewRecord) string { return r.Effects[0].HeadSHA }},
		{"foreign head", ResumeRefusedForeign, stopAfterPush, func(store.ReviewRecord) string { return decG }},
		{"repair push did not land", ResumeRefusedUnsettled, stopBeforePendingPushLands, func(r store.ReviewRecord) string { return r.FixSHA }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := ordinaryRepairedFix(t, 1, 1, tc.stop)
			before := k.record()
			k.f.head = tc.head(before)
			k.e.gh.set(func(g *authGH) { g.head = k.f.head })
			_, err := k.tryDecide()
			wantAuthRefusal(t, err, tc.code)
			if !reflect.DeepEqual(before, k.record()) {
				t.Fatal("refusal changed the record")
			}
		})
	}
}

func TestResumeRepairedFixRevalidatesBeforeStartSave(t *testing.T) {
	for _, stop := range []repairedFixStop{stopAtReviewComment, stopAfterPendingPush} {
		name := "fix"
		after := 0
		if stop == stopAfterPendingPush {
			name, after = "next review", 1
		}
		t.Run(name, func(t *testing.T) {
			for _, failure := range []string{"stale revision", "canceled", "prior approval edited"} {
				t.Run(failure, func(t *testing.T) {
					k := ordinaryRepairedFix(t, 1, after, stop)
					k.authorize()
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					want := k.record()
					r := &flakyRecords{ResumeRecordStore: k.e.recs}
					outcome, reason := ResumeStepRefused, ResumeStepCheckpoint
					var wantErr error
					r.afterLoad = func(int) {
						switch failure {
						case "stale revision":
							var err error
							if want, err = k.e.recs.Save(want); err != nil {
								t.Fatal(err)
							}
							wantErr = store.ErrReviewRecordStale
						case "prior approval edited":
							k.e.gh.set(editedReview)
						}
					}
					if failure == "canceled" {
						outcome, reason, wantErr = ResumeStepCanceled, ResumeStepStopRequested, context.Canceled
						closing := k.e.gh.count("closing") + 2
						k.e.gh.hook = func(kind string, n int) {
							if kind == "closing" && n == closing {
								cancel()
							}
						}
					}
					var err error
					k.f.in.Checkpoint, err = NewResumeRecordCheckpoint(r, k.az, k.e.auth.Revalidate)
					if err != nil {
						t.Fatal(err)
					}
					res := k.f.run(ctx)
					wantOutcome(t, res, outcome, reason)
					if wantErr != nil && !errors.Is(res.Err, wantErr) {
						t.Fatalf("error = %v, want %v", res.Err, wantErr)
					}
					if !reflect.DeepEqual(want, k.record()) || k.f.reviewer.calls != 0 || k.f.coder.calls() != 0 {
						t.Fatalf("unauthorized save or dispatch: %+v", res)
					}
					k.f.assertGone(k.f.wtPath())
					k.f.assertNothingPublished()
				})
			}
		})
	}
}

func TestResumeNextReviewKeepsProofAfterIntent(t *testing.T) {
	k := ordinaryRepairedFix(t, 1, 1, stopAfterPush)
	k.authorize()
	k.f.step.WaitProvider = nil
	k.f.reviewer.results = []*runner.ReviewResult{nil, approve()}
	k.f.reviewer.errs = []error{quotaErr(time.Time{})}
	wantOutcome(t, k.f.run(context.Background()), ResumeStepPaused, ResumeStepQuota)
	started := k.record()
	tampered := k.record()
	tampered.PreviousRepairedFix.Effects[0].CommentID = "IC_reposted"
	if _, err := k.e.recs.Save(tampered); !errors.Is(err, store.ErrReviewRecordInvalid) {
		t.Fatalf("the store allowed the carried proof to change: %v", err)
	}
	// The fix and the prior approval still matter to a restarted reviewer.
	actionable := k.e.gh.comments[1]
	k.e.gh.set(func(g *authGH) { g.comments[1].ID = "IC_reposted" })
	_, err := k.tryDecide()
	wantAuthRefusal(t, err, ResumeRefusedUnsettled)
	k.e.gh.set(func(g *authGH) {
		g.comments[1] = actionable
		g.comments = append(g.comments, reviewComment(t, 1, started.PreviousRepairedFix.FixSHA, true))
	})
	_, err = k.tryDecide()
	wantAuthRefusal(t, err, ResumeRefusedUnsettled)
	k.e.gh.set(func(g *authGH) { g.comments = g.comments[:2] })
	k.authorize()
	// A later edit between the review and the final save voids its result.
	read := k.e.gh.count("history") + 4
	k.e.gh.hook = func(kind string, n int) {
		if kind == "history" && n == read {
			k.e.gh.set(editedReview)
		}
	}
	res := k.f.run(context.Background())
	wantOutcome(t, res, ResumeStepFailed, ResumeStepCheckpoint)
	if res.Review != nil || !reflect.DeepEqual(started, k.record()) {
		t.Fatalf("stale review result was saved: %+v", res)
	}
	k.f.assertNothingPublished()
}

func TestOrdinaryRepairHandoffReachability(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stop   repairedFixStop
		after  int
		phase  store.ReviewPhase
		action ResumeAction
	}{
		{"technical stop after repaired round start", stopAtHeldReview, 0, store.ReviewPhaseReview, ResumeActionReview},
		{"technical fix failure at repaired head", stopAtHeldFix, 0, store.ReviewPhaseFix, ResumeActionFix},
		{"unsuccessful fix at repaired head", stopAtHeldIncompleteFix, 0, store.ReviewPhaseFix, ResumeActionFix},
		{"technical gate failure after fix and repair before round start", stopAtHeldGate, 1, store.ReviewPhasePush, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := ordinaryRepairedFix(t, 1, tc.after, tc.stop)
			before := k.record()
			if before.Phase != tc.phase || !slices.Contains(k.e.gh.labels, automationStoppedLabel) {
				t.Fatalf("ordinary writer did not reach the held state: %+v", before)
			}
			a, err := NewResumeEvidenceAuthorizer(k.e.cfg, k.e.gh.client(), k.e.recs, ResumeTarget{Repo: "o/r", PR: handoffPR, Head: k.f.head})
			if err != nil {
				t.Fatal(err)
			}
			az, err := a.Authorize(context.Background())
			if tc.action == "" {
				if before.Escalation != nil || before.Coverage != store.ReviewCoverageLapsed {
					t.Fatalf("superseded gate incorrectly proved a handoff: %+v", before)
				}
				wantAuthRefusal(t, err, ResumeRefusedHandoff)
			} else {
				if err != nil || az.Decision.Action != tc.action || az.Decision.Handoff == nil ||
					before.Escalation == nil || before.Escalation.Kind != store.ReviewEscalationTechnical {
					t.Fatalf("expected a proven handoff and a local decision, got %+v, %v", az.Decision, err)
				}
				if _, err := a.RecordCheckpoint(az); err != nil {
					t.Fatalf("proven repaired handoff could not checkpoint: %v", err)
				}
			}
			if !reflect.DeepEqual(before, k.record()) {
				t.Fatal("authorization changed the record")
			}
		})
	}
}

func TestRepairedFixRefusesCyclesAndPrematureEffects(t *testing.T) {
	base := func(t *testing.T) ResumeInput {
		in := atPush(t)
		in.Record.Effects = append([]store.ReviewEffect{repairEffect(1, decB, decA, store.ReviewEffectConfirmed)}, in.Record.Effects...)
		in.Record.Effects[2].State = store.ReviewEffectConfirmed
		in.Record.Effects = append(in.Record.Effects, repairEffect(1, decF, legacySHA(4), store.ReviewEffectConfirmed))
		moveHead(&in, legacySHA(4))
		return in
	}
	runDecisionCases(t, []decisionCase{
		{name: "cycle", base: base, mutate: func(in *ResumeInput) {
			in.Record.Effects[3] = repairEffect(1, decF, decB, store.ReviewEffectConfirmed)
			moveHead(in, decB)
		}, code: ResumeRefusedRecord},
		{name: "earlier pending fix even at final target", base: base, mutate: func(in *ResumeInput) {
			in.Record.Effects[2].State = store.ReviewEffectPending
		}, code: ResumeRefusedUnsettled},
		{name: "earlier pending repair at the reviewed head", base: base, mutate: func(in *ResumeInput) {
			in.Record.Effects[0].State = store.ReviewEffectPending
			in.Record.Effects = in.Record.Effects[:2]
			in.Record.Phase, in.Record.FixSHA = store.ReviewPhaseFix, ""
			moveHead(in, decA)
		}, code: ResumeRefusedUnsettled},
		{name: "already reviewed an intermediate head", base: base, mutate: func(in *ResumeInput) {
			c := reviewComment(t, 2, decF, true)
			c.ID, c.CreatedAt = "IC_extra", in.History.Comments[0].CreatedAt.Add(-time.Hour)
			in.History.Comments = append([]github.PRComment{c}, in.History.Comments...)
		}, code: ResumeRefusedUnsettled},
		{name: "actionable review summary quotes an intermediate head", base: func(t *testing.T) ResumeInput {
			in := base(t)
			rec := in.Record
			rec.Verdict.Summary = "Compare with commit " + decF
			m := ReviewMarker{Repo: rec.Repository, PR: rec.PR, HeadSHA: rec.HeadSHA, Round: rec.Round, Kind: ReviewMarkerReview}
			body, err := recordedReviewBody(rec, m)
			if err != nil {
				t.Fatal(err)
			}
			in.History.Comments[0].Body = body
			return in
		}, code: ResumeRefusedUnsettled},
		{name: "budget lowered", base: base, mutate: func(in *ResumeInput) {
			in.ConfiguredMaxRounds = 1
		}, code: ResumeRefusedRounds},
	})
}

func TestResumeRepairedFixConfirmsMissingCommentIntent(t *testing.T) {
	k := ordinaryRepair(t, true, true, false, 1)
	c := k.loop.checkpoint
	v := requestChanges()
	c.verdictReached(1, 3, k.f.head, "codex", "m1", v)
	before := k.record()
	body := formatReviewComment(1, 3, "codex", "m1", k.f.head, v.Verdict, v.Summary, v.Comments)
	restore := breakRecordDir(t, k.e)
	err := k.loop.postComment(context.Background(), ReviewMarkerReview, 1, body)
	restore()
	if err != nil || !c.disabled || !reflect.DeepEqual(before, k.record()) || len(k.e.gh.comments) != 2 {
		t.Fatalf("ordinary writer did not leave the marked review without its intent: %v", err)
	}

	k.authorize()
	if d := k.az.Decision; d.Action != ResumeActionFix || d.reviewCommentID != "IC_2" {
		t.Fatalf("the exact readback did not select Fix: %+v", d)
	}
	commitFixOnce(t, k.f)
	result := k.f.run(context.Background())
	wantOutcome(t, result, ResumeStepDone, "")
	m := ReviewMarker{Repo: before.Repository, PR: before.PR, HeadSHA: before.HeadSHA, Round: before.Round, Kind: ReviewMarkerReview}
	want := append(slices.Clone(before.Effects), commentEffect(t, m, store.ReviewEffectConfirmed, "IC_2"),
		pushEffect(1, k.f.head, result.FixSHA, store.ReviewEffectAbsent))
	wantEffects(t, "fix result after missing intent", k.record(), want...)
	k.f.assertNothingPublished()
}

func TestCheckpointRepairedFixRequiresLandedHeadForNextReview(t *testing.T) {
	in := atPreservedPush(t)
	in.Record.Effects = append([]store.ReviewEffect{repairEffect(1, decB, decA, store.ReviewEffectConfirmed)}, in.Record.Effects...)
	push, err := DecideResume(in)
	if err != nil || push.Action != ResumeActionPushFix || push.HeadSHA != decA || push.FixSHA != decF ||
		len(push.repairEffects) != 3 || push.repairEffects[2].State != store.ReviewEffectAbsent {
		t.Fatalf("unsent preserved fix should select PushFix: %+v, %v", push, err)
	}
	inconsistent := push
	inconsistent.Action, inconsistent.Round, inconsistent.FixSHA = ResumeActionReview, 2, ""
	if err := checkpointRow(inconsistent, in.Record, in.Record.Repository); !errors.Is(err, ErrResumeRecordUnsupported) {
		t.Fatalf("checkpoint of next review at the original head = %v, want unsupported", err)
	}

	moveHead(&in, decF)
	review, err := DecideResume(in)
	if err != nil || review.Action != ResumeActionReview || review.Round != 2 || review.HeadSHA != decF {
		t.Fatalf("landed fix should select the next Review: %+v, %v", review, err)
	}
	if err := checkpointRow(review, in.Record, in.Record.Repository); !errors.Is(err, ErrResumeRecordUnsupported) {
		t.Fatalf("unconfirmed landed fix admitted a review: %v", err)
	}
	in.Record.Effects[2].State = store.ReviewEffectConfirmed
	if err := checkpointRow(review, in.Record, in.Record.Repository); err != nil {
		t.Fatalf("checkpoint of next review at the exact landed head: %v", err)
	}
}
