package delivery

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/runner/codex"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

type appServerEvidence struct {
	mu        sync.Mutex
	closed    bool
	unread    bool
	ready     bool
	headMoved string
	base      string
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
		s.BaseSHA = e.base
		return s, err
	}
}

func revisionChanges() map[string]func(t *testing.T, dir string, e *appServerEvidence) {
	return map[string]func(t *testing.T, dir string, e *appServerEvidence){
		"moved local base": func(t *testing.T, dir string, _ *appServerEvidence) { advanceReviewBase(t, dir) },
		"remote-only base movement": func(_ *testing.T, _ string, e *appServerEvidence) {
			e.change(func(e *appServerEvidence) { e.base = publishedSHA(5) })
		},
		"missing base evidence": func(_ *testing.T, _ string, e *appServerEvidence) {
			e.change(func(e *appServerEvidence) { e.base = "" })
		},
		"changed head": func(_ *testing.T, _ string, e *appServerEvidence) {
			e.change(func(e *appServerEvidence) { e.headMoved = publishedSHA(3) })
		},
		"closed PR": func(_ *testing.T, _ string, e *appServerEvidence) {
			e.change(func(e *appServerEvidence) { e.closed = true })
		},
		"uncertain readback": func(_ *testing.T, _ string, e *appServerEvidence) {
			e.change(func(e *appServerEvidence) { e.unread = true })
		},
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
	evidence := &appServerEvidence{base: gitFixture(t, a.workDir, "rev-parse", reviewBaseRef)}
	l.snapshot = evidence.read(gh.snapshot)
	return l, gh, headless, evidence
}

func loopEscalation(change string) (reviewOutcome, escalationReason) {
	switch change {
	case "changed head":
		return reviewEscalated, headChanged
	case "closed PR":
		return reviewClosed, ""
	case "uncertain readback":
		return reviewEscalated, publishedUnread
	}
	return reviewEscalated, prWriteBlocked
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

type appServerLoopCase struct {
	before, during func(t *testing.T, dir string, e *appServerEvidence)
	answer         error
	want           reviewOutcome
	escalation     escalationReason
	ready          int
	verdicts       int
	attempts       int
}

func appServerLoopCases() map[string]appServerLoopCase {
	cases := map[string]appServerLoopCase{
		"verified approval": {want: reviewApproved, ready: 1, verdicts: 1, attempts: 1},
		"marked Ready by someone else": {
			during: func(_ *testing.T, _ string, e *appServerEvidence) {
				e.change(func(e *appServerEvidence) { e.ready = true })
			},
			want: reviewEscalated, escalation: prWriteBlocked, attempts: 1,
		},
		"failed attempt": {answer: errors.New("peer closed the stream"), want: reviewEscalated, escalation: reviewerFailed, attempts: 1},
	}
	for name, change := range revisionChanges() {
		want, escalation := loopEscalation(name)
		cases[name+" before dispatch"] = appServerLoopCase{before: change, want: want, escalation: escalation}
		cases[name+" during review"] = appServerLoopCase{during: change, want: want, escalation: escalation, attempts: 1}
	}
	return cases
}

func TestAppServerReviewLoopDiscardsChangedRevisions(t *testing.T) {
	for name, tc := range appServerLoopCases() {
		t.Run(name, func(t *testing.T) {
			l, gh, headless, evidence := appServerLoop(t, 2)
			l.prepareReview = func(ctx context.Context, a reviewAssignment, provider, transport string) (preparedReview, error) {
				p, err := prepareSimulatedReview(ctx, a, provider, transport)
				if err == nil && tc.before != nil {
					tc.before(t, l.workDir, evidence)
				}
				return p, err
			}
			calls := &appServerCalls{}
			l.reviewAppServer = calls.reviewer(func(int, preparedReview) (*runner.ReviewResult, error) {
				if tc.during != nil {
					tc.during(t, l.workDir, evidence)
				}
				if tc.answer != nil {
					return nil, tc.answer
				}
				result := suggestionApproval()
				result.Summary = "Synthetic App Server verdict"
				return result, nil
			})
			got := l.run(context.Background())
			if got != tc.want || gh.readies != tc.ready || verdictComments(gh) != tc.verdicts || len(gh.pushes) != 0 {
				t.Fatalf("outcome %v, Ready %d, verdicts %d, actions %v", got, gh.readies, verdictComments(gh), gh.actionLog)
			}
			if tc.escalation != "" && l.escalation != tc.escalation {
				t.Fatalf("escalation = %q, want %q", l.escalation, tc.escalation)
			}
			if len(calls.prepared) != tc.attempts || headless.calls != 0 {
				t.Fatalf("App Server attempts %d, headless reviews %d", len(calls.prepared), headless.calls)
			}
		})
	}
}

func TestAppServerVerdictPinsTheReviewedBase(t *testing.T) {
	l, gh, _, evidence := appServerLoop(t, 2)
	var pinned *runner.ReviewResult
	l.reviewAppServer = func(context.Context, preparedReview) (*runner.ReviewResult, error) {
		pinned = requestChanges()
		pinned.BaseMayAdvance = true
		return pinned, nil
	}
	coder := successCoder()
	l.newCoder = func(int) runner.Coder { return fixCoder{inner: coder, gh: gh} }
	l.comment = func(ctx context.Context, repo, prURL, body string) error {
		evidence.change(func(e *appServerEvidence) { e.base = publishedSHA(5) })
		return gh.comment(ctx, repo, prURL, body)
	}
	if got := l.run(context.Background()); got != reviewEscalated || l.escalation != prWriteBlocked || coder.calls != 0 || len(gh.pushes) != 0 {
		t.Fatalf("outcome %v, escalation %q, coder calls %d, actions %v", got, l.escalation, coder.calls, gh.actionLog)
	}
	if pinned.BaseMayAdvance || pinned.PinnedBase() != gitFixture(t, l.workDir, "rev-parse", reviewBaseRef) {
		t.Fatalf("the verdict does not pin the reviewed base: %+v", pinned)
	}
}

func TestAppServerFixWaitsForAFreshRevisionCheck(t *testing.T) {
	for name, change := range revisionChanges() {
		t.Run(name, func(t *testing.T) {
			l, gh, _, evidence := appServerLoop(t, 2)
			l.reviewAppServer = func(context.Context, preparedReview) (*runner.ReviewResult, error) { return requestChanges(), nil }
			coder := successCoder()
			l.newCoder = func(int) runner.Coder { return fixCoder{inner: coder, gh: gh} }
			l.comment = func(ctx context.Context, repo, prURL, body string) error {
				err := gh.comment(ctx, repo, prURL, body)
				change(t, l.workDir, evidence)
				return err
			}
			want, escalation := loopEscalation(name)
			if got := l.run(context.Background()); got != want || coder.calls != 0 || len(gh.pushes) != 0 || gh.readies != 0 {
				t.Fatalf("outcome %v, coder calls %d, actions %v", got, coder.calls, gh.actionLog)
			}
			if escalation != "" && l.escalation != escalation {
				t.Fatalf("escalation = %q, want %q", l.escalation, escalation)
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

func newResumeAppServerFixture(t *testing.T) (*resumeStepFixture, *appServerEvidence) {
	t.Helper()
	f := newResumeStepFixture(t)
	gitFixture(t, f.clone, "checkout", "-qb", rsBranch, "origin/"+rsBranch)
	writeFixture(t, f.clone, "AGENTS.md", "review rules")
	writeFixture(t, f.clone, "openspec/config.yaml", "schema: spec-driven")
	gitFixture(t, f.clone, "add", "AGENTS.md", "openspec/config.yaml")
	gitFixture(t, f.clone, "commit", "-qm", "add requirements")
	gitFixture(t, f.clone, "push", "-q", "origin", rsBranch)
	f.head = gitFixture(t, f.clone, "rev-parse", "HEAD")
	gitFixture(t, f.clone, "checkout", "-q", "main")
	f.in.Decision = f.reviewDecision(f.head)
	rc := f.step.Config.Reviewer
	rc.Provider, rc.Transport = runner.ProviderCodex, transportAppServer
	evidence := &appServerEvidence{base: gitFixture(t, f.clone, "rev-parse", reviewBaseRef)}
	f.step.snapshot = evidence.read(func(context.Context, string, string) (github.PRSnapshot, error) {
		s := draftSnapshot(f.head)
		s.URL, s.Number, s.HeadRefName = rsPR, 116, rsBranch
		return s, nil
	})
	return f, evidence
}

type resumeAppServerCase struct {
	before, during func(t *testing.T, dir string, e *appServerEvidence)
	answer         error
	outcome        ResumeStepOutcome
	attempts       int
	retained       bool
}

func resumeAppServerCases() map[string]resumeAppServerCase {
	cases := map[string]resumeAppServerCase{
		"verified verdict": {outcome: ResumeStepDone, attempts: 1},
		"failed attempt":   {answer: errors.New("peer closed the stream"), outcome: ResumeStepFailed, attempts: 1, retained: true},
	}
	for name, change := range revisionChanges() {
		cases[name+" during review"] = resumeAppServerCase{during: change, outcome: ResumeStepRefused, attempts: 1}
		if name != "moved local base" {
			cases[name+" before dispatch"] = resumeAppServerCase{before: change, outcome: ResumeStepRefused}
		}
	}
	return cases
}

func TestResumeAppServerReview(t *testing.T) {
	for name, tc := range resumeAppServerCases() {
		t.Run(name, func(t *testing.T) {
			f, evidence := newResumeAppServerFixture(t)
			base := evidence.base
			if tc.before != nil {
				tc.before(t, f.clone, evidence)
			}
			calls := &appServerCalls{}
			f.step.appServer = calls.reviewer(func(int, preparedReview) (*runner.ReviewResult, error) {
				if tc.during != nil {
					tc.during(t, f.clone, evidence)
				}
				if tc.answer != nil {
					return nil, tc.answer
				}
				result := requestChanges()
				result.BaseMayAdvance = true
				return result, nil
			})
			res := f.run(context.Background())
			if res.Outcome != tc.outcome || len(calls.prepared) != tc.attempts || f.reviewer.calls != 0 {
				t.Fatalf("resumed review: %+v, App Server attempts %d, headless reviews %d", res, len(calls.prepared), f.reviewer.calls)
			}
			if tc.retained {
				if res.Retained == nil {
					t.Fatalf("released the worktree although the harness may still write: %+v", res)
				}
			} else {
				if res.Retained != nil {
					t.Fatalf("retained the worktree after a clean stop: %+v", res.Retained)
				}
				f.assertGone(f.wtPath())
			}
			if tc.attempts == 1 {
				r := calls.prepared[0].appServer
				if r.round != f.in.Decision.Round || r.head != f.head || r.base != base || r.pr != 116 || !strings.Contains(calls.prepared[0].prompt, "2/3") {
					t.Fatalf("resumed assignment = %+v", *r)
				}
			}
			if tc.outcome != ResumeStepDone {
				if res.Review != nil || len(f.cp.done) != 0 {
					t.Fatalf("kept a discarded verdict: %+v", res.Review)
				}
				return
			}
			if res.Review == nil || res.Review.Verdict != runner.VerdictRequestChanges || res.Review.PinnedBase() != base || res.Provider != runner.ProviderCodex {
				t.Fatalf("resumed verdict = %+v", res.Review)
			}
			if len(f.cp.done) != 1 || f.cp.done[0].Review == nil || f.cp.done[0].Review.PinnedBase() != base {
				t.Fatalf("recorded step results = %+v", f.cp.done)
			}
		})
	}
}

func TestResumeAppServerCancellationReleasesTheCheckout(t *testing.T) {
	for name, cancelAt := range map[string]int{"before the review": 0, "after the review": 1} {
		t.Run(name, func(t *testing.T) {
			f, _ := newResumeAppServerFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls := &appServerCalls{}
			read := f.step.snapshot
			f.step.snapshot = func(readCtx context.Context, repo, url string) (github.PRSnapshot, error) {
				calls.mu.Lock()
				attempts := len(calls.prepared)
				calls.mu.Unlock()
				if ctx.Err() == nil && attempts == cancelAt {
					cancel()
				}
				return read(readCtx, repo, url)
			}
			f.step.appServer = calls.reviewer(func(int, preparedReview) (*runner.ReviewResult, error) { return requestChanges(), nil })
			res := f.run(ctx)
			if res.Outcome != ResumeStepCanceled || res.Retained != nil || res.Review != nil || len(f.cp.done) != 0 || len(calls.prepared) != cancelAt {
				t.Fatalf("canceled resume: %+v, App Server attempts %d", res, len(calls.prepared))
			}
			f.assertGone(f.wtPath())
			again := f.run(context.Background())
			if again.Outcome != ResumeStepDone || again.Review == nil || len(calls.prepared) != cancelAt+1 || f.reviewer.calls != 0 {
				t.Fatalf("next resume: %+v, App Server attempts %d", again, len(calls.prepared))
			}
		})
	}
}

func TestStoredAppServerVerdictKeepsItsBasePin(t *testing.T) {
	base := publishedSHA(5)
	pinned := requestChanges()
	pinned.BaseSHA = base
	if v := storedResumeVerdict(pinned, runner.ProviderCodex, "m1"); !v.BasePinned || v.BaseSHA != base || !pinsReviewedBase(*v) {
		t.Fatalf("App Server verdict = %+v", v)
	}
	if v := storedResumeVerdict(pinned, runner.ProviderAntigravity, "m1"); v.BasePinned || !pinsReviewedBase(*v) {
		t.Fatalf("Antigravity verdict = %+v", v)
	}
	headless := requestChanges()
	headless.BaseSHA, headless.BaseMayAdvance = base, true
	if v := storedResumeVerdict(headless, runner.ProviderCodex, "m1"); v.BasePinned || pinsReviewedBase(*v) {
		t.Fatalf("headless Codex verdict = %+v", v)
	}
}

func TestResumeDoesNotPublishAnAppServerCommentAfterTheBaseMoved(t *testing.T) {
	for name, moved := range map[string]bool{"pinned base": false, "moved base": true} {
		t.Run(name, func(t *testing.T) {
			in := atVerdict(t)
			reviewedBy(t, &in, runner.ProviderCodex, publishedSHA(5))
			in.Record.Verdict.BasePinned = true
			in.Record.Effects[0].State, in.Record.Effects[0].CommentID = store.ReviewEffectAbsent, ""
			in.History.Comments = nil
			in.Candidate.Evidence.BaseSHA = in.Record.Verdict.BaseSHA
			e := newAuthEnv(t, in)
			posts := 0
			client := github.NewClient(func(ctx context.Context, args ...string) (string, error) {
				if !slices.Equal(args[:min(2, len(args))], []string{"pr", "comment"}) {
					return e.gh.run(ctx, args...)
				}
				posts++
				return "", errors.New("lost response")
			})
			auth, err := NewResumeEvidenceAuthorizer(e.cfg, client, e.recs, ResumeTarget{Repo: "o/r", PR: in.Candidate.Number, Head: in.Candidate.Head})
			if err != nil {
				t.Fatal(err)
			}
			az, err := auth.Authorize(context.Background())
			if err != nil || az.Decision.Action != ResumeActionPublishReview {
				t.Fatalf("authorize = %+v, %v", az.Decision, err)
			}
			if moved {
				e.gh.set(func(g *authGH) { g.base = publishedSHA(4) })
			}
			_, err = auth.PublishReview(context.Background(), az)
			if !moved {
				if posts != 1 {
					t.Fatalf("posts with the pinned base = %d, %v", posts, err)
				}
				return
			}
			wantAuthRefusal(t, err, ResumeRefusedBase)
			if posts != 0 {
				t.Fatalf("posts after the base moved = %d", posts)
			}
		})
	}
}

func TestResumeRejectsAMovedAppServerBaseBeforeEachAction(t *testing.T) {
	for name, input := range map[string]func(*testing.T) ResumeInput{
		"Ready": atApproval,
		"fix":   atFix,
	} {
		t.Run(name, func(t *testing.T) {
			in := input(t)
			reviewedBy(t, &in, runner.ProviderCodex, publishedSHA(5))
			in.Record.Verdict.BasePinned = true
			in.Candidate.Evidence.BaseSHA = in.Record.Verdict.BaseSHA
			e := newAuthEnv(t, in)
			rec, err := e.recs.Load(in.Candidate.Number)
			if err != nil || rec.Verdict == nil || !rec.Verdict.BasePinned {
				t.Fatalf("reloaded verdict = %+v, %v", rec.Verdict, err)
			}
			if _, err := e.auth.Authorize(context.Background()); err != nil {
				t.Fatal(err)
			}
			e.gh.set(func(g *authGH) { g.base = publishedSHA(4) })
			_, err = e.auth.Authorize(context.Background())
			wantAuthRefusal(t, err, ResumeRefusedBase)
		})
	}
}

func survivingCodexProcess(cause error) codexRun {
	return func(context.Context, codex.Attempt, string) (codex.Turn, codex.Report, error) {
		return codex.Turn{}, codex.Report{}, errors.Join(cause, fmt.Errorf("%w: %w", codex.ErrProcessCleanup, hostcmd.ErrSurvivors))
	}
}

func survivingCodexCauses() map[string]error {
	return map[string]error{"shutdown": shutdown.ErrStopped, "failed turn": errors.New("peer closed the stream")}
}

func TestAppServerReviewHoldsTheCheckoutOfASurvivingProcess(t *testing.T) {
	for name, cause := range survivingCodexCauses() {
		t.Run(name, func(t *testing.T) {
			l, gh, headless, _ := appServerLoop(t, 2)
			t.Setenv("XDG_CACHE_HOME", t.TempDir())
			wm, err := git.NewWorktreeManager(l.workDir, "o", "r")
			if err != nil {
				t.Fatal(err)
			}
			w := &issueWorker{wm: wm, runCodex: survivingCodexProcess(cause)}
			l.reviewAppServer = w.reviewAppServer
			got := l.run(context.Background())
			if got == reviewApproved || gh.readies != 0 || len(gh.pushes) != 0 || headless.calls != 0 {
				t.Fatalf("outcome %v, actions %v", got, gh.actionLog)
			}
			var held *git.HeldError
			if err := wm.CloseWithoutPrune(); !errors.As(err, &held) || held.Path != l.workDir {
				t.Fatalf("the checkout is not held: %v", err)
			}
		})
	}
}

func TestResumeAppServerReviewKeepsTheCheckoutOfASurvivingProcess(t *testing.T) {
	for name, cause := range survivingCodexCauses() {
		t.Run(name, func(t *testing.T) {
			f, _ := newResumeAppServerFixture(t)
			w := &issueWorker{wm: f.wm, runCodex: survivingCodexProcess(cause)}
			f.step.appServer = w.reviewAppServer
			res := f.run(context.Background())
			if res.Outcome == ResumeStepDone || res.Retained == nil || res.Review != nil || res.Calls != 1 {
				t.Fatalf("resumed review with a surviving process: %+v", res)
			}
			if _, err := os.Lstat(f.wtPath()); err != nil {
				t.Fatalf("released the checkout: %v", err)
			}
			if err := f.wm.CloseWithoutPrune(); !errors.Is(err, git.ErrWorktreeRetained) {
				t.Fatalf("the checkout is not held at close: %v", err)
			}
		})
	}
}

func TestResumeAppServerReviewRetriesAfterAMissingExecutable(t *testing.T) {
	f, _ := newResumeAppServerFixture(t)
	t.Setenv("CODEX_HOME", filepath.Join(t.TempDir(), "codex home"))
	w := &issueWorker{wm: f.wm}
	f.step.appServer = w.reviewAppServer
	f.step.Config.Reviewer.Model = "gpt-fixture"
	f.step.Config.Reviewer.Binary = filepath.Join(t.TempDir(), "codex")
	res := f.run(context.Background())
	if !runner.IsNotStarted(res.Err) || res.Outcome != ResumeStepFailed || res.Reason != ResumeStepHarness || res.Retained != nil {
		t.Fatalf("resumed review without an executable: %+v", res)
	}
	f.assertGone(f.wtPath())
	f.step.Config.Reviewer.Binary = testcmd.Install(t, filepath.Join(t.TempDir(), "codex"), codexReviewPeerMode, `{"verdict":"approve","summary":"Synthetic approval.","comments":[]}`)
	again := f.run(context.Background())
	if again.Outcome != ResumeStepDone || again.Review == nil || again.Review.Verdict != runner.VerdictApprove {
		t.Fatalf("next resume: %+v", again)
	}
	f.assertGone(f.wtPath())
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

func TestAppServerReviewRefusedByAPauseAtLaunchWaitsAgain(t *testing.T) {
	refuseFirst := func(call int, _ preparedReview) (*runner.ReviewResult, error) {
		if call == 1 {
			return nil, &runner.NotStartedError{Err: skipped(runner.ProviderCodex, nil)}
		}
		return approve(), nil
	}
	t.Run("review loop", func(t *testing.T) {
		l, gh, headless, _ := appServerLoop(t, 2)
		calls, waits := &appServerCalls{}, 0
		l.reviewAppServer = calls.reviewer(refuseFirst)
		l.waitProvider = func(context.Context, string) error { waits++; return nil }
		if got := l.run(context.Background()); got != reviewApproved || gh.readies != 1 {
			t.Fatalf("outcome %v, Ready %d, escalation %q", got, gh.readies, l.escalation)
		}
		if waits != 1 || len(calls.prepared) != 2 || headless.calls != 0 {
			t.Fatalf("waits %d, App Server attempts %d, headless reviews %d", waits, len(calls.prepared), headless.calls)
		}
	})
	t.Run("resumed step", func(t *testing.T) {
		f, _ := newResumeAppServerFixture(t)
		calls := &appServerCalls{}
		f.step.appServer = calls.reviewer(refuseFirst)
		f.step.WaitProvider = func(context.Context, string) error { return nil }
		res := f.run(context.Background())
		if res.Outcome != ResumeStepDone || res.Waits != 1 || len(calls.prepared) != 2 || f.reviewer.calls != 0 {
			t.Fatalf("resumed review: %+v, App Server attempts %d", res, len(calls.prepared))
		}
	})
}
