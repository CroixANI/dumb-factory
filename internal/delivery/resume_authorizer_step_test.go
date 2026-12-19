package delivery

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/runner"
)

// These tests run the real ResumeStep (local Git, fake harnesses) with the real
// evidence authorizer (real GitHub client on a fake gh, real record store) as
// its revalidation, and change the pull request while the step runs.

// newAuthStep wires the authorizer into the #116 fix step of the step fixture
// and takes the initial authorization.
func newAuthStep(t *testing.T) (*resumeStepFixture, *authEnv) {
	t.Helper()
	f := newResumeStepFixture(t)
	e := newAuthEnv(t, authLegacy(f.head, rsBranch, 97))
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
	// whole evidence again (the history twice per decision).
	if got := e.gh.count("history"); got != 8 {
		t.Errorf("history reads = %d, want 8", got)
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
	// The opening history read of the second revalidation, right before the
	// dispatch (the authorization and the first revalidation read it four times).
	e.gh.hook = func(kind string, n int) {
		if kind == "history" && n == 5 {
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

// TestResumeStepRefusesALateClaimOrHoldTimeline changes the pull request during
// the long reads of a revalidation. Neither change can authorize the Developer.
func TestResumeStepRefusesALateClaimOrHoldTimeline(t *testing.T) {
	t.Run("a competing claim lands during the history read", func(t *testing.T) {
		f, e := newAuthStep(t)
		commitingCoder(t, f)
		// The authorization read the history twice; this is the opening read of
		// the first revalidation, before the intent.
		e.gh.hook = func(kind string, n int) {
			if kind == "history" && n == 3 {
				e.gh.set(func(g *authGH) { g.contenders = []int{117} })
			}
		}
		res := f.run(context.Background())
		wantOutcome(t, res, ResumeStepRefused, ResumeStepUnauthorized)
		wantAuthRefusal(t, res.Err, ResumeRefusedClaim)
		if f.coder.calls() != 0 || len(f.cp.started) != 0 || len(f.cp.done) != 0 {
			t.Errorf("coder calls = %d, intents = %d, results = %d", f.coder.calls(), len(f.cp.started), len(f.cp.done))
		}
		f.assertNothingPublished()
	})
	t.Run("a competing claim lands during the history read before the dispatch", func(t *testing.T) {
		f, e := newAuthStep(t)
		commitingCoder(t, f)
		e.gh.hook = func(kind string, n int) {
			if kind == "history" && n == 5 {
				e.gh.set(func(g *authGH) { g.contenders = []int{117} })
			}
		}
		res := f.run(context.Background())
		wantOutcome(t, res, ResumeStepRefused, ResumeStepUnauthorized)
		wantAuthRefusal(t, res.Err, ResumeRefusedClaim)
		if f.coder.calls() != 0 || len(f.cp.done) != 0 {
			t.Errorf("coder calls = %d, results = %d", f.coder.calls(), len(f.cp.done))
		}
	})
	t.Run("a person removes and adds the hold again during the last eligibility read", func(t *testing.T) {
		f, e := newAuthStep(t)
		commitingCoder(t, f)
		// The closing eligibility read of the revalidation before the dispatch:
		// the authorization used two reads, each revalidation two more.
		e.gh.hook = func(kind string, n int) {
			if kind == "eligibility" && n == 6 {
				e.gh.set(func(g *authGH) {
					at := g.events[0].CreatedAt.Add(time.Hour)
					removed := labelEvent("LE_2", handoffAuto, handoffMe, at)
					removed.Removed = true
					g.events = append(g.events, removed, labelEvent("LE_3", handoffAuto, handoffMe, at.Add(time.Second)))
				})
			}
		}
		res := f.run(context.Background())
		wantOutcome(t, res, ResumeStepRefused, ResumeStepUnauthorized)
		wantAuthRefusal(t, res.Err, ResumeRefusedHandoff)
		if f.coder.calls() != 0 || len(f.cp.done) != 0 {
			t.Errorf("coder calls = %d, results = %d", f.coder.calls(), len(f.cp.done))
		}
		f.assertNothingPublished()
	})
}
