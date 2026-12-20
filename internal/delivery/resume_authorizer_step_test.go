package delivery

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

// These tests run the real ResumeStep (local Git, fake harnesses) with the real
// evidence authorizer (real GitHub client on a fake gh, real record store) as
// its revalidation, and change the pull request while the step runs.

// newAuthStep wires the authorizer into the #116 fix step of the step fixture
// and takes the initial authorization.
func newAuthStep(t *testing.T) (*resumeStepFixture, *authEnv) {
	t.Helper()
	return newAuthStepWith(t, func(in ResumeInput) ResumeInput { return in })
}

// newAuthStepWith is newAuthStep for a legacy history that tweak changes.
func newAuthStepWith(t *testing.T, tweak func(ResumeInput) ResumeInput) (*resumeStepFixture, *authEnv) {
	t.Helper()
	f := newResumeStepFixture(t)
	e := newAuthEnv(t, tweak(authLegacy(f.head, rsBranch, 97)))
	e.cfg = f.step.Config
	var err error
	e.auth, err = NewResumeEvidenceAuthorizer(e.cfg, e.gh.client(), e.recs, ResumeTarget{Repo: "o/r", PR: handoffPR, Head: f.head})
	if err != nil {
		t.Fatal(err)
	}
	az, err := e.auth.Authorize(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if f.in, err = e.auth.StepInput(az, f.cp); err != nil {
		t.Fatal(err)
	}
	if f.in.Issue.Number != 97 || f.in.Branch != rsBranch || f.in.PRURL != rsPR {
		t.Fatalf("step input = %+v", f.in)
	}
	return f, e
}

func commitingCoder(t *testing.T, f *resumeStepFixture) {
	f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
		commitFix(t, dir, "fix.txt")
		return fixSuccess()
	})
}

func TestResumeStepWithEvidenceAuthorizerFixesLegacy116(t *testing.T) {
	f, e := newAuthStep(t)
	commitingCoder(t, f)
	res := f.run(context.Background())
	wantOutcome(t, res, ResumeStepDone, "")
	if res.Action != ResumeActionFix || res.Round != 1 || res.FixSHA == "" {
		t.Fatalf("result = %+v", res)
	}
	// The authorization and the three revalidations of the step each read the
	// whole evidence again.
	if got := e.gh.count("history"); got != 4 || e.gh.count("closing") != 4 {
		t.Errorf("history reads = %d, closing reads = %d, want 4 each", got, e.gh.count("closing"))
	}
	f.assertNothingPublished()
}

func TestResumeStepRefusesEvidenceThatChangedAfterTheStart(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*authGH)
		// at is where the pull request changes: after the intent was saved, or
		// while the Developer works.
		duringFix bool
	}{
		"a hold label after the intent": {func(g *authGH) { g.labels = append(g.labels, needsHumanReviewLabel) }, false},
		"a person comments after the intent": {func(g *authGH) {
			g.comments = append(g.comments, legacyComment(9, handoffMe, "stop"))
			g.comments[len(g.comments)-1].CreatedAt = g.comments[len(g.comments)-2].CreatedAt.Add(time.Hour)
		}, false},
		"the pull request is Ready after the intent": {func(g *authGH) { g.draft = false }, false},
		"conflicts while the Developer works":        {func(g *authGH) { g.mergeable = "CONFLICTING" }, true},
		"a competing claim while the Developer works": {func(g *authGH) {
			g.contenders = []int{117}
		}, true},
		"the hold label removed while the Developer works": {func(g *authGH) {
			g.labels = []string{"agent:claude"}
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			f, e := newAuthStep(t)
			if tc.duringFix {
				f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
					commitFix(t, dir, "fix.txt")
					e.gh.set(tc.change)
					return fixSuccess()
				})
			} else {
				commitingCoder(t, f)
				f.cp.onStart = func() { e.gh.set(tc.change) }
			}
			res := f.run(context.Background())
			wantOutcome(t, res, ResumeStepRefused, ResumeStepUnauthorized)
			var refusal *ResumeRefusal
			if !errors.As(res.Err, &refusal) {
				t.Fatalf("err = %v, want a refusal of the authorizer", res.Err)
			}
			if !tc.duringFix && f.coder.calls() != 0 {
				t.Errorf("the Developer ran %d times after the evidence changed", f.coder.calls())
			}
			if len(f.cp.done) != 0 {
				t.Error("a result of a refused step was saved")
			}
			f.assertNothingPublished()
		})
	}
}

func TestResumeStepQuotaWaitRevalidatesChangedEvidence(t *testing.T) {
	f, e := newAuthStep(t)
	f.coderDoes(func(n int, _, dir string) (*runner.CoderResult, error) {
		if n == 1 {
			return nil, quotaErr(time.Time{})
		}
		commitFix(t, dir, "fix.txt")
		return fixSuccess()
	})
	f.step.WaitProvider = func(ctx context.Context, _ string) error {
		f.waits++
		e.gh.set(func(g *authGH) { g.draft = false }) // somebody promoted the Draft during the pause
		return ctx.Err()
	}
	res := f.run(context.Background())
	wantOutcome(t, res, ResumeStepRefused, ResumeStepUnauthorized)
	wantAuthRefusal(t, res.Err, ResumeRefusedNotDraft)
	if f.coder.calls() != 1 || f.waits != 1 {
		t.Errorf("coder calls = %d, waits = %d; want the interrupted call not repeated", f.coder.calls(), f.waits)
	}
}

func TestResumeStepQuotaWaitRetriesTransientReadsOnly(t *testing.T) {
	t.Run("a gh outage after the wait is retried", func(t *testing.T) {
		f, e := newAuthStep(t)
		f.coderDoes(func(n int, _, dir string) (*runner.CoderResult, error) {
			if n == 1 {
				return nil, quotaErr(time.Time{})
			}
			commitFix(t, dir, "fix.txt")
			return fixSuccess()
		})
		var failures atomic.Int32
		f.step.WaitProvider = func(ctx context.Context, _ string) error {
			e.gh.set(func(g *authGH) {
				g.fail = func(kind string, _ int) error {
					if kind == "eligibility" && failures.Add(1) <= 3 {
						return errors.New("gh: connection reset")
					}
					return nil
				}
			})
			return ctx.Err()
		}
		wantOutcome(t, f.run(context.Background()), ResumeStepDone, "")
		if f.coder.calls() != 2 || failures.Load() < 4 {
			t.Errorf("coder calls = %d, failed reads = %d", f.coder.calls(), failures.Load())
		}
	})
	t.Run("a refusal after the wait is final and not read again", func(t *testing.T) {
		f, e := newAuthStep(t)
		f.coderDoes(func(int, string, string) (*runner.CoderResult, error) { return nil, quotaErr(time.Time{}) })
		before := 0
		f.step.WaitProvider = func(ctx context.Context, _ string) error {
			before = e.gh.count("claim")
			e.gh.set(func(g *authGH) { g.contenders = []int{117} })
			return ctx.Err()
		}
		res := f.run(context.Background())
		wantOutcome(t, res, ResumeStepRefused, ResumeStepUnauthorized)
		wantAuthRefusal(t, res.Err, ResumeRefusedClaim)
		if got := e.gh.count("claim"); got != before+1 {
			t.Errorf("claim reads after the wait = %d, want exactly one", got-before)
		}
	})
	t.Run("an unreadable state that never recovers ends", func(t *testing.T) {
		f, e := newAuthStep(t)
		e.auth.maxUnreadable = 4
		f.coderDoes(func(int, string, string) (*runner.CoderResult, error) { return nil, quotaErr(time.Time{}) })
		before := 0
		f.step.WaitProvider = func(ctx context.Context, _ string) error {
			before = e.gh.count("history")
			e.gh.set(func(g *authGH) {
				g.fail = func(kind string, _ int) error {
					if kind == "history" {
						return errors.New("gh: HTTP 502")
					}
					return nil
				}
			})
			return ctx.Err()
		}
		res := f.run(context.Background())
		wantOutcome(t, res, ResumeStepRefused, ResumeStepUnauthorized)
		wantAuthRefusal(t, res.Err, ResumeRefusedEvidence)
		// Exactly maxUnreadable failed reads after the wait, then the refusal.
		if got := e.gh.count("history") - before; got != 4 {
			t.Errorf("history reads after the wait = %d, want 4", got)
		}
		if f.coder.calls() != 1 {
			t.Errorf("coder calls = %d", f.coder.calls())
		}
	})
}

func TestResumeStepCancelsDuringRevalidation(t *testing.T) {
	f, e := newAuthStep(t)
	commitingCoder(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// The history read of the second revalidation, right before the dispatch
	// (the authorization and the first revalidation read it before).
	e.gh.hook = func(kind string, n int) {
		if kind == "history" && n == 3 {
			cancel()
		}
	}
	res := f.run(ctx)
	wantOutcome(t, res, ResumeStepCanceled, ResumeStepStopRequested)
	if f.coder.calls() != 0 || len(f.cp.done) != 0 {
		t.Errorf("coder calls = %d, saved results = %d", f.coder.calls(), len(f.cp.done))
	}
	if !errors.Is(res.Err, context.Canceled) || strings.Contains(res.Err.Error(), "resume refused") {
		t.Errorf("err = %v", res.Err)
	}
	f.assertNothingPublished()
}

// TestResumeStepRefusesLateChangesDuringTheLongReads changes the pull request
// during the long reads of a revalidation. The closing read settles the state
// after them, so none of it can start the Developer.
func TestResumeStepRefusesLateChangesDuringTheLongReads(t *testing.T) {
	// The authorization is the first read of each kind; the revalidation before
	// the intent the second and the one before the dispatch the third.
	for name, tc := range map[string]struct {
		during string
		n      int
		change func(*authGH)
		code   ResumeRefusalCode
		// intent is whether the step saved its intent before the refusal.
		intent bool
	}{
		"a competitor claims during the history, before the intent":       {"history", 2, func(g *authGH) { g.contenders = []int{117} }, ResumeRefusedClaim, false},
		"a competitor claims during the history, before the dispatch":     {"history", 3, func(g *authGH) { g.contenders = []int{117} }, ResumeRefusedClaim, true},
		"a competitor claims during the label pages, before the dispatch": {"history-labels", 3, func(g *authGH) { g.contenders = []int{117} }, ResumeRefusedClaim, true},
		"promoted to Ready during the history, before the dispatch":       {"history", 3, func(g *authGH) { g.draft = false }, ResumeRefusedNotDraft, true},
		"promoted to Ready during the claim, before the dispatch":         {"claim", 3, func(g *authGH) { g.draft = false }, ResumeRefusedNotDraft, true},
		"the hold added again before the closing read":                    {"closing", 3, readdedHold, ResumeRefusedHandoff, true},
		"the review edited before the closing read, count unchanged":      {"closing", 3, editedReview, ResumeRefusedHandoff, true},
		"the review edited during the claim, count unchanged":             {"claim", 3, editedReview, ResumeRefusedHandoff, true},
		"the review edited during the label pages, before the intent":     {"history-labels", 2, editedReview, ResumeRefusedHandoff, false},
	} {
		t.Run(name, func(t *testing.T) {
			f, e := newAuthStep(t)
			commitingCoder(t, f)
			e.gh.hook = func(kind string, n int) {
				if kind == tc.during && n == tc.n {
					e.gh.set(tc.change)
				}
			}
			res := f.run(context.Background())
			wantOutcome(t, res, ResumeStepRefused, ResumeStepUnauthorized)
			wantAuthRefusal(t, res.Err, tc.code)
			if f.coder.calls() != 0 || len(f.cp.done) != 0 || (len(f.cp.started) == 1) != tc.intent {
				t.Errorf("coder calls = %d, intents = %d, results = %d", f.coder.calls(), len(f.cp.started), len(f.cp.done))
			}
			f.assertNothingPublished()
		})
	}
}

// TestResumeStepRefusesAnEditOfAnOlderCommentOfAnotherAuthor runs the #116 fix
// with an older comment of a person in the history. The handoff proof refuses an
// edit of any earlier comment made after the escalation, so an edit that lands
// before the pre-dispatch closing read, with the counts and IDs unchanged, must
// stop the Developer; an edit from before the escalation does not.
func TestResumeStepRefusesAnEditOfAnOlderCommentOfAnotherAuthor(t *testing.T) {
	withPerson := func(in ResumeInput) ResumeInput {
		person := legacyComment(0, handoffMe, "looks fine so far")
		in.History.Comments = append([]github.PRComment{person}, in.History.Comments...)
		return in
	}
	t.Run("edited after the escalation", func(t *testing.T) {
		f, e := newAuthStepWith(t, withPerson)
		commitingCoder(t, f)
		// The authorization is the first closing read, the revalidation before
		// the intent the second and the one before the dispatch the third.
		e.gh.hook = func(kind string, n int) {
			if kind == "closing" && n == 3 {
				e.gh.set(editedPerson)
			}
		}
		res := f.run(context.Background())
		wantOutcome(t, res, ResumeStepRefused, ResumeStepUnauthorized)
		wantAuthRefusal(t, res.Err, ResumeRefusedHandoff)
		if f.coder.calls() != 0 || len(f.cp.done) != 0 || len(f.cp.started) != 1 {
			t.Errorf("coder calls = %d, intents = %d, results = %d", f.coder.calls(), len(f.cp.started), len(f.cp.done))
		}
		f.assertNothingPublished()
	})
	t.Run("edited before the escalation", func(t *testing.T) {
		f, _ := newAuthStepWith(t, func(in ResumeInput) ResumeInput {
			in = withPerson(in)
			in.History.Comments[0].Edited = true
			in.History.Comments[0].LastEditedAt = in.History.Comments[0].CreatedAt.Add(time.Second)
			return in
		})
		commitingCoder(t, f)
		wantOutcome(t, f.run(context.Background()), ResumeStepDone, "")
	})
}
