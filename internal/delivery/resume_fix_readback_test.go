package delivery

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

// ordinaryFixReadback runs the ordinary writer through the actual comment
// boundary. The fake post can land before the interrupted call returns.
func ordinaryFixReadback(t *testing.T, failIntent, landed, shutdown bool) *ckEnv {
	t.Helper()
	f := newResumeStepFixture(t)
	f.step.Config.Reviewer.MaxRounds = 2
	in := retarget(decisionInputAt(t, store.ReviewPhaseReview, "", 1, f.head))
	in.Record, in.RecordErr = store.ReviewRecord{}, store.ErrReviewRecordMissing
	e := newAuthEnv(t, in)
	e.cfg = f.step.Config
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	postErr := errors.New("comment response lost")
	posts := 0
	l := &reviewLoop{repo: "o/r", prURL: rsPR, branch: rsBranch, issue: &github.Issue{Number: 97}}
	l.comment = func(_ context.Context, _, _, body string) error {
		posts++
		if landed {
			e.gh.set(func(g *authGH) { g.comments = append(g.comments, legacyComment(1, handoffBy, body)) })
		}
		if shutdown {
			cancel()
		}
		return postErr
	}
	rl := withCheckpoint(l, e.lock, e.recs)
	client := e.gh.client()
	l.checkpoint.reads = commentReads{evidence: client.FetchPREligibilityEvidence, history: client.FetchPRHistory}
	v := requestChanges()
	l.checkpoint.roundStarted(1, 3, f.head)
	l.checkpoint.verdictReached(1, 3, f.head, "codex", "m1", v)
	body := formatReviewComment(1, 3, "codex", "m1", f.head, v.Verdict, v.Summary, v.Comments)
	restore := func() {}
	if failIntent {
		restore = breakRecordDir(t, e) // both the intent and the coverage lapse fail
	}
	err := rl.postComment(ctx, ReviewMarkerReview, 1, body)
	restore()
	if posts != 1 || !errors.Is(err, postErr) || !l.checkpoint.disabled {
		t.Fatalf("ordinary comment calls = %d, error = %v, checkpoint disabled = %t", posts, err, l.checkpoint.disabled)
	}
	k := &ckEnv{t: t, f: f, e: e}
	rec := k.record()
	coverage := store.ReviewCoverageIntentsV1
	if !shutdown && !failIntent {
		coverage = store.ReviewCoverageLapsed
	}
	if rec.Phase != store.ReviewPhaseVerdict || rec.Coverage != coverage {
		t.Fatalf("ordinary writer left %+v", rec)
	}
	if failIntent {
		wantEffects(t, "ordinary verdict after failed intent save", rec)
	} else {
		m := ReviewMarker{Repo: "o/r", PR: handoffPR, HeadSHA: f.head, Round: 1, Kind: ReviewMarkerReview}
		wantEffects(t, "ordinary verdict after interrupted comment", rec, commentEffect(t, m, store.ReviewEffectPending, ""))
	}
	return k
}

func TestResumeFixConfirmsOrdinaryReviewByReadback(t *testing.T) {
	for name, failIntent := range map[string]bool{"pending effect": false, "missing effect": true} {
		t.Run(name, func(t *testing.T) {
			k := ordinaryFixReadback(t, failIntent, true, true)
			k.authorize()
			first, before := k.az.Decision, k.record()
			if first.Action != ResumeActionFix || first.reviewCommentID != "IC_1" || first.Round != 1 ||
				first.MaxRounds != 2 || first.RecordedMax != 3 || first.HeadSHA != k.f.head {
				t.Fatalf("decision = %+v", first)
			}
			m := ReviewMarker{Repo: before.Repository, PR: before.PR, HeadSHA: before.HeadSHA, Round: before.Round, Kind: ReviewMarkerReview}
			confirmed := commentEffect(t, m, store.ReviewEffectConfirmed, first.reviewCommentID)
			k.f.step.WaitProvider = nil
			k.f.coderDoes(func(_ int, prompt, dir string) (*runner.CoderResult, error) {
				started := k.record()
				expected := before
				expected.Effects = []store.ReviewEffect{confirmed}
				wantKept(t, expected, started)
				wantEffects(t, "before dispatch", started, confirmed)
				if started.Phase != store.ReviewPhaseFix || !reflect.DeepEqual(before.Verdict, started.Verdict) ||
					!strings.Contains(prompt, "review round 1/2") || !strings.Contains(prompt, first.Review.Comments[0].Comment) ||
					gitFixture(t, dir, "rev-parse", "HEAD") != k.f.head {
					t.Fatalf("wrong fix intent or checkout before dispatch: %+v", started)
				}
				return nil, quotaErr(time.Time{})
			})
			wantOutcome(t, k.f.run(context.Background()), ResumeStepPaused, ResumeStepQuota)

			// A new authorizer reloads the strict fix phase and still pins the
			// exact same comment. A replacement must also fail after restart.
			comment := k.e.gh.comments[0]
			k.e.gh.set(substituteFixReview)
			_, err := k.tryDecide()
			wantAuthRefusal(t, err, ResumeRefusedUnsettled)
			k.e.gh.set(func(g *authGH) { g.comments[0] = comment })
			k.authorize()
			if !sameResumeStep(first, k.az.Decision) || k.az.Record.Revision != before.Revision+1 {
				t.Fatalf("restart authorized %+v from revision %d", k.az.Decision, k.az.Record.Revision)
			}
			started := k.record()
			k.f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
				commitFix(t, dir, "fix.txt")
				return fixSuccess()
			})
			result := k.f.run(context.Background())
			wantOutcome(t, result, ResumeStepDone, "")
			after := k.record()
			wantKept(t, started, after)
			wantEffects(t, "after local fix", after, confirmed, pushEffect(1, k.f.head, result.FixSHA, store.ReviewEffectPending))
			if after.Phase != store.ReviewPhasePush || after.FixSHA != result.FixSHA ||
				gitFixture(t, k.f.clone, "rev-parse", result.PreservedRef) != result.FixSHA {
				t.Fatalf("record = %+v, result = %+v", after, result)
			}
			if d := k.decideAgain(); d.Action != ResumeActionPushFix || d.FixSHA != result.FixSHA {
				t.Fatalf("restart decision = %+v", d)
			}
			k.f.assertNothingPublished()
			k.f.assertGone(k.f.wtPath())
		})
	}
}

func substituteFixReview(g *authGH) { g.comments[0].ID = "IC_2" }

func TestResumeFixReadbackRevalidatesEvidence(t *testing.T) {
	for _, tc := range []struct {
		name        string
		read        int // history reads after initial authorization
		change      func(*authGH)
		outcome     ResumeStepOutcome
		reason      ResumeStepReason
		saves, runs int
		quota       bool
	}{
		{"substitution before intent", 2, substituteFixReview, ResumeStepRefused, ResumeStepCheckpoint, 0, 0, false},
		{"edit before intent", 2, editedReview, ResumeStepRefused, ResumeStepCheckpoint, 0, 0, false},
		{"substitution before dispatch", 3, substituteFixReview, ResumeStepRefused, ResumeStepUnauthorized, 1, 0, false},
		{"substitution after quota", 4, substituteFixReview, ResumeStepRefused, ResumeStepUnauthorized, 1, 1, true},
		{"duplicate after the fix", 4, func(g *authGH) {
			g.comments = append(g.comments, legacyComment(2, handoffBy, g.comments[0].Body))
		}, ResumeStepRefused, ResumeStepUnauthorized, 1, 1, false},
		{"superseding review before result save", 5, func(g *authGH) {
			g.comments = append(g.comments, reviewComment(t, 2, decB, true))
		}, ResumeStepFailed, ResumeStepCheckpoint, 1, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := ordinaryFixReadback(t, false, true, true)
			k.authorize()
			before := k.record()
			history := k.e.gh.count("history") + tc.read
			k.e.gh.hook = func(kind string, n int) {
				if kind == "history" && n == history {
					k.e.gh.set(tc.change)
				}
			}
			commitFixOnce(t, k.f)
			if tc.quota {
				k.f.coderDoes(func(int, string, string) (*runner.CoderResult, error) { return nil, quotaErr(time.Time{}) })
			}
			res := k.f.run(context.Background())
			wantOutcome(t, res, tc.outcome, tc.reason)
			after := k.record()
			wantPhase := store.ReviewPhaseVerdict
			if tc.saves == 1 {
				wantPhase = store.ReviewPhaseFix
			}
			if after.Revision != before.Revision+uint64(tc.saves) || after.FixSHA != "" ||
				after.Phase != wantPhase || k.f.coder.calls() != tc.runs {
				t.Fatalf("record = %+v, result = %+v", after, res)
			}
			if tc.runs == 1 && !tc.quota {
				if res.FixSHA == "" || gitFixture(t, k.f.clone, "rev-parse", res.PreservedRef) != res.FixSHA {
					t.Fatalf("fix was not retained: %+v", res)
				}
			}
			k.f.assertNothingPublished()
		})
	}
}

func TestResumeFixReadbackStartSaveStopsOnError(t *testing.T) {
	for _, name := range []string{"canceled", "stale revision", "failed write"} {
		t.Run(name, func(t *testing.T) {
			k := ordinaryFixReadback(t, false, true, true)
			k.authorize()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			before := k.record()
			outcome, reason := ResumeStepRefused, ResumeStepCheckpoint
			wantErr := errors.New("cannot write the review record")
			r := &flakyRecords{ResumeRecordStore: k.e.recs}
			switch name {
			case "canceled":
				closing := k.e.gh.count("closing") + 2
				k.e.gh.hook = func(kind string, n int) {
					if kind == "closing" && n == closing {
						cancel()
					}
				}
				outcome, reason, wantErr = ResumeStepCanceled, ResumeStepStopRequested, context.Canceled
			case "stale revision":
				r.afterLoad = func(int) {
					var err error
					if before, err = k.e.recs.Save(before); err != nil {
						t.Fatal(err)
					}
				}
				wantErr = store.ErrReviewRecordStale
			default:
				r.saveErr = func(int) error { return wantErr }
			}
			var err error
			k.f.in.Checkpoint, err = NewResumeRecordCheckpoint(r, k.az, k.e.auth.Revalidate)
			if err != nil {
				t.Fatal(err)
			}
			res := k.f.run(ctx)
			wantOutcome(t, res, outcome, reason)
			if !errors.Is(res.Err, wantErr) || !reflect.DeepEqual(before, k.record()) || k.f.coder.calls() != 0 {
				t.Fatalf("unexpected save or dispatch: %+v", res)
			}
			k.f.assertGone(k.f.wtPath())
			k.f.assertNothingPublished()
		})
	}
}

func TestResumeFixReadbackRefusesWithoutFreshProof(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		failIntent, landed, shutdown bool
		code                         ResumeRefusalCode
	}{
		{"pending with no visible post", false, false, true, ResumeRefusedUnsettled},
		{"missing with no visible post", true, false, true, ResumeRefusedUnsettled},
		{"lapsed despite visible post", false, true, false, ResumeRefusedRecord},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := ordinaryFixReadback(t, tc.failIntent, tc.landed, tc.shutdown)
			before := k.record()
			_, err := k.tryDecide()
			wantAuthRefusal(t, err, tc.code)
			if !reflect.DeepEqual(before, k.record()) {
				t.Fatal("refusal changed the record")
			}
			k.f.assertNothingPublished()
		})
	}
}
