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

func landedLegacy116(t *testing.T) *ckEnv {
	t.Helper()
	k := newCkEnv(t, legacy116Row, 2)
	commitFixOnce(t, k.f)
	fix := k.f.run(context.Background())
	wantOutcome(t, fix, ResumeStepDone, "")
	k.f.assertNothingPublished()
	gitFixture(t, k.f.clone, "push", "-q", "origin", rsBranch)
	k.f.head = fix.FixSHA
	k.e.gh.set(func(g *authGH) { g.head = fix.FixSHA })
	k.confirmFixturePush()
	k.authorize()
	return k
}

func TestResumeLegacy116ReviewsLandedFixAfterRestart(t *testing.T) {
	k := landedLegacy116(t)
	push, next := k.record(), k.az.Decision
	if !next.Legacy || next.Action != ResumeActionReview || next.HeadSHA != push.FixSHA ||
		next.Round != 2 || next.MaxRounds != 2 || next.RecordedMax != 3 {
		t.Fatalf("next review = %+v", next)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	k.f.in.Checkpoint = stopAfterResumeIntent{k.cp, cancel}
	wantOutcome(t, k.f.run(ctx), ResumeStepCanceled, ResumeStepStopRequested)
	started := k.record()
	binding := *push.ResumeHandoff
	binding.LandedFix = &store.ReviewResumeLandedFix{ReviewedSHA: push.HeadSHA, FixSHA: push.FixSHA, Preserved: true}
	want := push
	want.Revision++
	want.UpdatedAt = started.UpdatedAt
	want.HeadSHA, want.Round, want.Phase = push.FixSHA, 2, store.ReviewPhaseReview
	want.Effects, want.FixSHA, want.PreservedFixRef, want.Verdict, want.ResumeHandoff = nil, "", "", nil, &binding
	if k.f.reviewer.calls != 0 || !reflect.DeepEqual(started, want) {
		t.Fatalf("review intent = %+v, want %+v; reviewer calls = %d", started, want, k.f.reviewer.calls)
	}
	k.f.assertGone(k.f.wtPath())
	reopenLegacyRecords(t, k.e)

	original := legacy116Row(t, push.HeadSHA)
	for name, change := range map[string]func(*authGH){
		"original head returned": func(g *authGH) { g.head = push.HeadSHA },
		"foreign head":           func(g *authGH) { g.head = decB },
		"changed original bytes": func(g *authGH) {
			g.comments[1].Body = strings.TrimSuffix(g.comments[1].Body, "\n")
		},
		"edited review": func(g *authGH) {
			g.comments[0].Edited, g.comments[0].LastEditedAt = true, g.events[0].CreatedAt
		},
		"changed event": func(g *authGH) { g.events[0].ID = "LE_replaced" },
		"new hold":      func(g *authGH) { g.labels = append(g.labels, automationStoppedLabel) },
		"competing review": func(g *authGH) {
			c := legacyComment(1, mallory, formatReviewComment(2, 3, "codex", "m1", push.FixSHA, runner.VerdictApprove, approve().Summary, nil))
			c.ID, c.CreatedAt = "IC_other", g.comments[0].CreatedAt.Add(-time.Second)
			g.comments = append([]github.PRComment{c}, g.comments...)
		},
		"competing escalation": func(g *authGH) {
			g.comments = append(g.comments, legacyComment(9, handoffBy, escalationNote(2, 3, fixFailed)))
		},
	} {
		t.Run(name, func(t *testing.T) {
			k.e.gh.set(change)
			k.f.head = k.e.gh.head
			if d, err := k.tryDecide(); err == nil {
				t.Fatalf("changed evidence still decided %+v", d)
			}
			k.f.head = push.FixSHA
			k.e.gh.set(func(g *authGH) {
				g.head = push.FixSHA
				g.labels = append([]string(nil), original.Candidate.Evidence.Labels...)
				g.comments = append([]github.PRComment(nil), original.History.Comments...)
				g.events = append([]github.PRLabelEvent(nil), original.History.LabelEvents...)
			})
		})
	}
	k.e.cfg.Reviewer.MaxRounds = 1
	if d, err := k.tryDecide(); err == nil {
		t.Fatalf("exhausted budget still decided %+v", d)
	}
	k.e.cfg.Reviewer.MaxRounds = 4
	if d := k.decideAgain(); d.MaxRounds != 3 || d.RecordedMax != 3 {
		t.Fatalf("higher configured budget changed recorded limit: %+v", d)
	}
	k.e.cfg.Reviewer.MaxRounds = 2
	k.authorize()
	if !sameResumeStep(next, k.az.Decision) || !reflect.DeepEqual(k.az.Record, started) {
		t.Fatalf("restart authorization = %+v", k.az)
	}
	k.f.reviewer.results = []*runner.ReviewResult{requestChanges()}
	k.f.reviewer.onCall = func() {
		if got := gitFixture(t, k.f.wtPath(), "rev-parse", "HEAD"); got != push.FixSHA {
			t.Errorf("reviewer checkout = %s, want %s", got, push.FixSHA)
		}
		if !reflect.DeepEqual(k.record(), started) {
			t.Error("dispatch rewrote the existing review intent")
		}
	}
	wantOutcome(t, k.f.run(context.Background()), ResumeStepDone, "")
	reopenLegacyRecords(t, k.e)
	verdict := k.record()
	wantKept(t, started, verdict)
	reviewed := requestChanges()
	reviewed.BaseSHA, reviewed.BaseMayAdvance = gitFixture(t, k.f.clone, "rev-parse", reviewBaseRef), true
	if verdict.Phase != store.ReviewPhaseVerdict || !reflect.DeepEqual(verdict.ResumeHandoff, &binding) ||
		!reflect.DeepEqual(verdict.Verdict, storedResumeVerdict(reviewed, "codex", "m1")) || len(verdict.Effects) != 0 {
		t.Fatalf("reloaded local verdict = %+v", verdict)
	}
	_, err := k.tryDecide()
	wantAuthRefusal(t, err, ResumeRefusedUnsettled)
	if k.f.coder.calls() != 1 || k.f.reviewer.calls != 1 || !strings.Contains(k.f.reviewer.prompts[0], "2/2") {
		t.Fatalf("Developer calls = %d, reviewer prompts = %v", k.f.coder.calls(), k.f.reviewer.prompts)
	}
	k.f.assertNothingPublished()
}

func TestResumeLegacyNextReviewRevalidatesBeforeCAS(t *testing.T) {
	for _, name := range []string{"changed event", "stale revision"} {
		t.Run(name, func(t *testing.T) {
			k := landedLegacy116(t)
			ctx := context.Background()
			want := k.record()
			other, err := k.e.auth.RecordCheckpoint(k.az)
			if err != nil {
				t.Fatal(err)
			}
			closing := k.e.gh.count("closing") + 2
			k.e.gh.hook = func(kind string, n int) {
				if kind == "closing" && n == closing && name == "stale revision" {
					if err := other.StepStarted(ctx, k.az.Decision); err != nil {
						t.Fatal(err)
					}
					want = k.record()
				}
			}
			if name == "changed event" {
				history := k.e.gh.count("history") + 2
				k.e.gh.hook = func(kind string, n int) {
					if kind == "history" && n == history {
						k.e.gh.set(func(g *authGH) { g.events[0].ID = "LE_replaced" })
					}
				}
			}
			res := k.f.run(ctx)
			wantOutcome(t, res, ResumeStepRefused, ResumeStepCheckpoint)
			if name == "stale revision" {
				if !errors.Is(res.Err, store.ErrReviewRecordStale) {
					t.Fatalf("save error = %v, want a stale revision", res.Err)
				}
			} else {
				wantAuthRefusal(t, res.Err, ResumeRefusedHandoff)
			}
			if !reflect.DeepEqual(k.record(), want) || k.f.reviewer.calls != 0 || k.f.coder.calls() != 1 {
				t.Fatal("the refused step changed the record or dispatched a harness")
			}
			k.f.assertNothingPublished()
		})
	}
}

func TestResumeLegacyNextReviewKeepsIntentOnPartialExecution(t *testing.T) {
	k := landedLegacy116(t)
	k.f.reviewer.results = []*runner.ReviewResult{approve()}
	var started store.ReviewRecord
	k.f.reviewer.onCall = func() {
		started = k.record()
		writeFixture(t, k.f.wtPath(), "partial.txt", "unexpected reviewer edit\n")
	}
	res := k.f.run(context.Background())
	wantOutcome(t, res, ResumeStepFailed, ResumeStepBadResult)
	if res.Retained == nil || res.Review != nil || started.Phase != store.ReviewPhaseReview || !reflect.DeepEqual(k.record(), started) {
		t.Fatalf("partial review result = %+v, record = %+v", res, k.record())
	}
	k.f.assertNothingPublished()
}
