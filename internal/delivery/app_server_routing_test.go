package delivery

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

type appServerEvidence struct {
	mu          sync.Mutex
	closed      bool
	unread      bool
	ready       bool
	headMoved   string
	staleBaseID string
}

func (e *appServerEvidence) read(read snapshotReader) snapshotReader {
	return func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
		s, err := read(ctx, repo, url)
		e.mu.Lock()
		defer e.mu.Unlock()
		switch {
		case e.unread:
			return github.PRSnapshot{}, errors.New("GitHub read timed out")
		case e.closed:
			s.State = "CLOSED"
		case e.ready:
			s.IsDraft = false
		}
		if e.headMoved != "" {
			s.HeadSHA = e.headMoved
		}
		if e.staleBaseID != "" {
			s.BaseSHA = e.staleBaseID
		}
		return s, err
	}
}

func (e *appServerEvidence) change(apply func(*appServerEvidence)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	apply(e)
}

func advanceReviewBase(t *testing.T, dir string) {
	t.Helper()
	base := gitFixture(t, dir, "rev-parse", reviewBaseRef)
	moved := gitFixture(t, dir, "commit-tree", base+"^{tree}", "-p", base, "-m", "main advanced")
	reviewGit(t, dir, "update-ref", reviewBaseRef, moved)
}

type appServerCalls struct {
	mu       sync.Mutex
	prepared []preparedReview
}

func (c *appServerCalls) reviewer(answer func(call int, p preparedReview) (*runner.ReviewResult, error)) appServerReviewer {
	return func(_ context.Context, p preparedReview) (*runner.ReviewResult, error) {
		c.mu.Lock()
		c.prepared = append(c.prepared, p)
		call := len(c.prepared)
		c.mu.Unlock()
		return answer(call, p)
	}
}

func appServerLoop(t *testing.T, maxRounds int) (*reviewLoop, *fakeGH, *fakeReviewer, *appServerEvidence) {
	t.Helper()
	a := pinnedReviewFixture(t)
	gh := &fakeGH{initialHead: a.head}
	headless := &fakeReviewer{results: []*runner.ReviewResult{approve(), approve()}}
	l := newTestLoop(t, maxRounds, headless, successCoder(), gh)
	l.workDir, l.branch = a.workDir, a.branch
	l.reviewerCfg.Provider, l.reviewerCfg.Transport = runner.ProviderCodex, transportAppServer
	evidence := &appServerEvidence{}
	l.snapshot = evidence.read(gh.snapshot)
	return l, gh, headless, evidence
}

func verdictComments(gh *fakeGH) int {
	n := 0
	for _, body := range gh.comments {
		if strings.Contains(body, "Synthetic App Server verdict") {
			n++
		}
	}
	return n
}

func TestAppServerReviewLoopDiscardsChangedRevisions(t *testing.T) {
	for name, tc := range map[string]struct {
		during     func(t *testing.T, l *reviewLoop, gh *fakeGH, e *appServerEvidence)
		answer     error
		want       reviewOutcome
		escalation escalationReason
		ready      int
		verdicts   int
	}{
		"verified approval": {want: reviewApproved, ready: 1, verdicts: 1},
		"GitHub keeps an older base ID": {
			during: func(_ *testing.T, _ *reviewLoop, _ *fakeGH, e *appServerEvidence) {
				e.change(func(e *appServerEvidence) { e.staleBaseID = publishedSHA(5) })
			},
			want: reviewApproved, ready: 1, verdicts: 1,
		},
		"moved base": {
			during: func(t *testing.T, l *reviewLoop, _ *fakeGH, _ *appServerEvidence) { advanceReviewBase(t, l.workDir) },
			want:   reviewEscalated, escalation: prWriteBlocked,
		},
		"changed head": {
			during: func(_ *testing.T, _ *reviewLoop, _ *fakeGH, e *appServerEvidence) {
				e.change(func(e *appServerEvidence) { e.headMoved = publishedSHA(3) })
			},
			want: reviewEscalated, escalation: headChanged,
		},
		"closed PR": {
			during: func(_ *testing.T, _ *reviewLoop, _ *fakeGH, e *appServerEvidence) {
				e.change(func(e *appServerEvidence) { e.closed = true })
			},
			want: reviewClosed,
		},
		"marked Ready by someone else": {
			during: func(_ *testing.T, _ *reviewLoop, _ *fakeGH, e *appServerEvidence) {
				e.change(func(e *appServerEvidence) { e.ready = true })
			},
			want: reviewEscalated, escalation: prWriteBlocked,
		},
		"uncertain readback": {
			during: func(_ *testing.T, _ *reviewLoop, _ *fakeGH, e *appServerEvidence) {
				e.change(func(e *appServerEvidence) { e.unread = true })
			},
			want: reviewEscalated, escalation: publishedUnread,
		},
		"failed attempt": {answer: errors.New("peer closed the stream"), want: reviewEscalated, escalation: reviewerFailed},
	} {
		t.Run(name, func(t *testing.T) {
			l, gh, headless, evidence := appServerLoop(t, 2)
			calls := &appServerCalls{}
			l.reviewAppServer = calls.reviewer(func(_ int, p preparedReview) (*runner.ReviewResult, error) {
				if tc.during != nil {
					tc.during(t, l, gh, evidence)
				}
				if tc.answer != nil {
					return nil, tc.answer
				}
				result := suggestionApproval()
				result.Summary = "Synthetic App Server verdict"
				result.BaseSHA, result.BaseMayAdvance = p.appServer.base, true
				return result, nil
			})
			got := l.run(context.Background())
			if got != tc.want || gh.readies != tc.ready || verdictComments(gh) != tc.verdicts || len(gh.pushes) != 0 {
				t.Fatalf("outcome %v, Ready %d, verdicts %d, actions %v", got, gh.readies, verdictComments(gh), gh.actionLog)
			}
			if tc.escalation != "" && l.escalation != tc.escalation {
				t.Fatalf("escalation = %q, want %q", l.escalation, tc.escalation)
			}
			if len(calls.prepared) != 1 || headless.calls != 0 {
				t.Fatalf("App Server attempts %d, headless reviews %d", len(calls.prepared), headless.calls)
			}
		})
	}
}

func TestAppServerReviewLoopReviewsTheFixInTheNextRound(t *testing.T) {
	l, gh, headless, _ := appServerLoop(t, 2)
	coder := successCoder()
	coder.onCall = func() {
		reviewCommit(t, l.workDir, "fixed")
		gh.pushHead = gitFixture(t, l.workDir, "rev-parse", "HEAD")
	}
	l.newCoder = func(int) runner.Coder { return fixCoder{inner: coder, gh: gh} }
	calls := &appServerCalls{}
	l.reviewAppServer = calls.reviewer(func(call int, _ preparedReview) (*runner.ReviewResult, error) {
		if call == 1 {
			return requestChanges(), nil
		}
		return approve(), nil
	})
	if got := l.run(context.Background()); got != reviewApproved || gh.readies != 1 || len(gh.pushes) != 1 || headless.calls != 0 {
		t.Fatalf("outcome %v, actions %v, headless reviews %d", got, gh.actionLog, headless.calls)
	}
	if len(calls.prepared) != 2 {
		t.Fatalf("App Server attempts = %d", len(calls.prepared))
	}
	first, second := calls.prepared[0].appServer, calls.prepared[1].appServer
	if first.round != 1 || second.round != 2 || first.head != gh.initialHead || second.head != gh.pushHead || second.base != first.base {
		t.Fatalf("rounds %d and %d, heads %s and %s", first.round, second.round, first.head, second.head)
	}
	if !strings.Contains(calls.prepared[0].prompt, "1/2") || !strings.Contains(calls.prepared[1].prompt, "2/2") {
		t.Fatal("the assignments do not carry the round budget")
	}
}

func TestAppServerReviewNeverFallsBackToHeadless(t *testing.T) {
	for name, configure := range map[string]func(l *reviewLoop){
		"missing adapter": func(l *reviewLoop) { l.reviewAppServer = nil },
		"missing verified revision": func(l *reviewLoop) {
			l.prepareReview = func(context.Context, reviewAssignment, string, string) (preparedReview, error) {
				return preparedReview{prompt: "unpinned"}, nil
			}
			l.reviewAppServer = func(context.Context, preparedReview) (*runner.ReviewResult, error) {
				t.Fatal("dispatched an unpinned assignment")
				return nil, nil
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			l, gh, headless, _ := appServerLoop(t, 2)
			configure(l)
			if got := l.run(context.Background()); got != reviewEscalated || l.escalation != reviewerFailed || headless.calls != 0 || gh.readies != 0 || verdictComments(gh) != 0 {
				t.Fatalf("outcome %v, escalation %q, headless reviews %d, actions %v", got, l.escalation, headless.calls, gh.actionLog)
			}
		})
	}
}

func TestAppServerReviewRoutesOnlyCodex(t *testing.T) {
	a := pinnedReviewFixture(t)
	if p, err := a.prepare(context.Background(), runner.ProviderCodex, transportAppServer); err != nil || p.appServer == nil || p.appServer.head != a.head {
		t.Fatalf("Codex App Server assignment = %+v, %v", p.appServer, err)
	}
	for _, provider := range []string{runner.ProviderClaude, runner.ProviderAntigravity} {
		if p, err := a.prepare(context.Background(), provider, transportAppServer); err == nil || p.appServer != nil {
			t.Fatalf("%s prepared an App Server assignment", provider)
		}
	}
	if p, err := a.prepare(context.Background(), runner.ProviderCodex, "headless"); err != nil || p.appServer != nil {
		t.Fatalf("headless Codex assignment = %+v, %v", p.appServer, err)
	}
}

func TestResumeAppServerReview(t *testing.T) {
	for name, tc := range map[string]struct {
		during  func(t *testing.T, f *resumeStepFixture, e *appServerEvidence)
		answer  error
		outcome ResumeStepOutcome
	}{
		"verified verdict": {outcome: ResumeStepDone},
		"moved base": {
			during:  func(t *testing.T, f *resumeStepFixture, _ *appServerEvidence) { advanceReviewBase(t, f.clone) },
			outcome: ResumeStepRefused,
		},
		"changed head": {
			during: func(_ *testing.T, _ *resumeStepFixture, e *appServerEvidence) {
				e.change(func(e *appServerEvidence) { e.headMoved = publishedSHA(3) })
			},
			outcome: ResumeStepRefused,
		},
		"closed PR": {
			during: func(_ *testing.T, _ *resumeStepFixture, e *appServerEvidence) {
				e.change(func(e *appServerEvidence) { e.closed = true })
			},
			outcome: ResumeStepRefused,
		},
		"uncertain readback": {
			during: func(_ *testing.T, _ *resumeStepFixture, e *appServerEvidence) {
				e.change(func(e *appServerEvidence) { e.unread = true })
			},
			outcome: ResumeStepRefused,
		},
		"failed attempt": {answer: errors.New("peer closed the stream"), outcome: ResumeStepFailed},
	} {
		t.Run(name, func(t *testing.T) {
			f, wt, base := newResumeACPFixture(t)
			rc := f.step.Config.Reviewer
			rc.Provider, rc.Transport = runner.ProviderCodex, transportAppServer
			published := func(context.Context, string, string) (github.PRSnapshot, error) {
				s := draftSnapshot(f.head)
				s.URL, s.Number, s.HeadRefName, s.BaseSHA = rsPR, 116, rsBranch, publishedSHA(5)
				return s, nil
			}
			evidence := &appServerEvidence{}
			f.step.snapshot = evidence.read(published)
			calls := &appServerCalls{}
			f.step.appServer = calls.reviewer(func(_ int, p preparedReview) (*runner.ReviewResult, error) {
				if tc.during != nil {
					tc.during(t, f, evidence)
				}
				if tc.answer != nil {
					return nil, tc.answer
				}
				result := requestChanges()
				result.BaseSHA, result.BaseMayAdvance = p.appServer.base, true
				return result, nil
			})
			res := ResumeStepResult{}
			f.step.review(context.Background(), discardLogger(), f.in, wt, &res)
			if res.Outcome != tc.outcome || len(calls.prepared) != 1 || f.reviewer.calls != 0 {
				t.Fatalf("resumed review: %+v, App Server attempts %d, headless reviews %d", res, len(calls.prepared), f.reviewer.calls)
			}
			r := calls.prepared[0].appServer
			if r.round != f.in.Decision.Round || r.head != f.head || r.base != base || r.pr != 116 || !strings.Contains(calls.prepared[0].prompt, "2/3") {
				t.Fatalf("resumed assignment = %+v", *r)
			}
			if tc.outcome != ResumeStepDone {
				if res.Review != nil {
					t.Fatalf("kept a discarded verdict: %+v", res.Review)
				}
				return
			}
			if res.Review == nil || res.Review.Verdict != runner.VerdictRequestChanges || res.Review.BaseSHA != base || res.Provider != runner.ProviderCodex {
				t.Fatalf("resumed verdict = %+v", res.Review)
			}
		})
	}
}

func TestWorkerRoutesAppServerReviews(t *testing.T) {
	w := &issueWorker{cfg: &config.Config{Repo: "o/r", Reviewer: &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: runner.ProviderCodex}}}}
	loop := w.newReviewLoop(&github.Issue{Number: 1}, taskPrompts{}, t.TempDir(), rsBranch, rsPR, discardLogger())
	step := w.resumeStep(discardLogger())
	if loop.reviewAppServer == nil || step.appServer == nil {
		t.Fatal("the issue review or resumed review has no App Server route")
	}
	if result, err := w.reviewAppServer(context.Background(), preparedReview{}); result != nil || !runner.IsNotStarted(err) {
		t.Fatalf("review without a runtime directory = %+v, %v", result, err)
	}
}
