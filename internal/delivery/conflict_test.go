package delivery

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

const testBaseSHA = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

// repairEnv is a scripted host for conflictRepairer: a local head, the
// heads that conflict with main, failing checks and recorded writes.
type repairEnv struct {
	mu              sync.Mutex
	head            string
	conflicts       map[string]bool
	checkErrs       int
	checks          int
	syncs           int
	pushes          []string
	sleeps          []time.Duration
	remoteHead      string
	publishedBranch string
	draft           bool
	resolutionErr   error
	pushErr         error
	coderStatus     string
	coderBranch     string
	coderErr        error
	// coderErrs are returned by the first coder runs, one per run, before
	// coderErr applies.
	coderErrs    []error
	coderPrompts []string
	nextHead     func(n int) string
	onCoder      func(ctx context.Context)
	actions      []string
}

func newRepairEnv(head string, conflicting ...string) *repairEnv {
	e := &repairEnv{head: head, remoteHead: head, publishedBranch: "feat/issue-7-x", conflicts: map[string]bool{}, coderStatus: "success", coderBranch: "feat/issue-7-x"}
	for _, h := range conflicting {
		e.conflicts[h] = true
	}
	return e
}

func (e *repairEnv) log(a string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.actions = append(e.actions, a)
}

func (e *repairEnv) snapshot(_ context.Context, _, url string) (github.PRSnapshot, error) {
	s := snap("CONFLICTING", "OPEN", e.remoteHead)
	_, s.Number, _ = github.ParsePRURL(url)
	s.URL = url
	s.HeadRefName = e.publishedBranch
	s.MilestoneNumber = github.ParseArchiveBranch(s.HeadRefName)
	s.IsDraft = e.draft
	return s, nil
}

func (e *repairEnv) repairer(prURL string) *conflictRepairer {
	r := &conflictRepairer{
		prRepairState:  &prRepairState{},
		repo:           "o/r",
		workDir:        "/w",
		branch:         "feat/issue-7-x",
		prURL:          prURL,
		subject:        "issue #7: Do X",
		workflowPrompt: "WORKFLOW PROMPT",
		retryDelay:     time.Millisecond,
		logger:         discardLogger(),
		refreshMain: func(context.Context) (string, error) {
			e.syncs++
			e.log("sync")
			return testBaseSHA, nil
		},
		check: func(_ context.Context, _, base, headRef string) (git.MergeCheck, error) {
			e.checks++
			e.log("check")
			if e.checkErrs > 0 {
				e.checkErrs--
				return git.MergeCheck{}, git.ErrMergeCheck
			}
			return git.MergeCheck{BaseSHA: base, HeadSHA: headRef, Conflict: e.conflicts[headRef]}, nil
		},
		verifyCheckout: func(context.Context, string, string, string) (git.VerifiedCheckout, error) {
			return git.VerifiedCheckout{Branch: e.coderBranch, HeadSHA: e.head}, nil
		},
		snapshot: func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
			e.log("snapshot")
			return e.snapshot(ctx, repo, url)
		},
		verifyResolution: func(context.Context, string, string, string, string) error {
			e.log("verify-resolution")
			return e.resolutionErr
		},
		push: func(_ context.Context, _, _, branch, head string, _ *slog.Logger) (string, error) {
			e.log("push")
			if e.pushErr == nil {
				e.pushes = append(e.pushes, branch)
				e.remoteHead = head
				return head, nil
			}
			return "", e.pushErr
		},
		newCoder: func(int) runner.Coder { return repairCoder{e} },
		sleep: func(ctx context.Context, d time.Duration) error {
			e.sleeps = append(e.sleeps, d)
			return ctx.Err()
		},
	}
	if prURL != "" {
		r.expectedHead = e.head
	}
	r.draft = e.draft
	return r
}

// repairCoder simulates the coder integrating main: it moves the local head.
type repairCoder struct{ e *repairEnv }

func (c repairCoder) Run(ctx context.Context, prompt, _ string) (*runner.CoderResult, error) {
	e := c.e
	e.log("coder")
	e.coderPrompts = append(e.coderPrompts, prompt)
	if e.onCoder != nil {
		e.onCoder(ctx)
	}
	if len(e.coderErrs) > 0 {
		err := e.coderErrs[0]
		e.coderErrs = e.coderErrs[1:]
		return nil, err
	}
	if e.coderErr != nil {
		return nil, e.coderErr
	}
	if e.coderStatus == "success" {
		n := len(e.coderPrompts)
		if e.nextHead != nil {
			e.head = e.nextHead(n)
		} else {
			e.head = publishedSHA(n)
		}
	}
	return &runner.CoderResult{Status: e.coderStatus, Branch: strPtr(e.coderBranch), Summary: "merged main"}, nil
}

func TestRepairerCleanHeadNeedsNoRepair(t *testing.T) {
	e := newRepairEnv(publishedSHA(0))
	r := e.repairer("")
	if got := r.ensureClean(context.Background(), nil); got != gateClean {
		t.Fatalf("gate = %v, want clean", got)
	}
	if len(e.coderPrompts) != 0 || len(e.pushes) != 0 || e.syncs != 1 {
		t.Fatalf("coder=%d pushes=%v syncs=%d", len(e.coderPrompts), e.pushes, e.syncs)
	}
}

func TestRepairerRoutesConflictToCoderAndPushes(t *testing.T) {
	e := newRepairEnv(publishedSHA(0), publishedSHA(0))
	r := e.repairer("https://github.com/o/r/pull/9")
	if got := r.ensureClean(context.Background(), nil); got != gateRepaired {
		t.Fatalf("gate = %v, want repaired", got)
	}
	want := "sync,check,snapshot,coder,verify-resolution,snapshot,push,sync,check"
	if got := strings.Join(e.actions, ","); got != want {
		t.Fatalf("actions = %s, want %s", got, want)
	}
	if r.head != publishedSHA(1) || r.repairs != 1 {
		t.Fatalf("head=%s repairs=%d", r.head, r.repairs)
	}
	p := e.coderPrompts[0]
	for _, s := range []string{"WORKFLOW PROMPT", "Merge conflict repair (attempt 1/3)", "issue #7: Do X",
		"git merge --no-ff --no-edit " + testBaseSHA, "keep every completion", "Do NOT push", "pull/9", "AGENTS.md"} {
		if !strings.Contains(p, s) {
			t.Errorf("conflict prompt missing %q", s)
		}
	}
}

func TestRepairPromptsRespectProjectToolchain(t *testing.T) {
	const workflow = "Run the project's acceptance checks."
	for _, prompt := range []string{
		buildConflictPrompt(workflow, "", "feature", "", git.MergeCheck{}, 1, 1),
		buildReviewFixPrompt(workflow, "feature", "", 1, 1, nil),
	} {
		if !strings.Contains(prompt, workflow) || !strings.Contains(prompt, "return failed") {
			t.Fatal("repair prompt must preserve required checks and report a failure")
		}
		for _, command := range []string{"go test", "go vet", "go build", "gofmt", "golangci-lint"} {
			if strings.Contains(prompt, command) {
				t.Errorf("repair prompt added project-specific command %q", command)
			}
		}
	}
}

func TestRepairerBeforePublicationDoesNotPush(t *testing.T) {
	e := newRepairEnv(publishedSHA(0), publishedSHA(0))
	r := e.repairer("")
	if got := r.ensureClean(context.Background(), nil); got != gateRepaired {
		t.Fatalf("gate = %v", got)
	}
	if len(e.pushes) != 0 || strings.Contains(strings.Join(e.actions, ","), "snapshot") {
		t.Fatalf("unpublished repair wrote remotely: %v", e.actions)
	}
}

func TestRepairerRetryExhaustion(t *testing.T) {
	// Main keeps conflicting after every resolution.
	e := newRepairEnv(publishedSHA(0))
	for i := 0; i <= maxConflictRepairs+1; i++ {
		e.conflicts[publishedSHA(i)] = true
	}
	r := e.repairer("https://github.com/o/r/pull/9")
	if got := r.ensureClean(context.Background(), nil); got != gateFailed || r.failure != conflictRepairsExhausted {
		t.Fatalf("gate = %v (%s), want exhausted", got, r.failure)
	}
	if len(e.coderPrompts) != maxConflictRepairs || len(e.pushes) != maxConflictRepairs {
		t.Fatalf("coder runs=%d pushes=%d, want %d", len(e.coderPrompts), len(e.pushes), maxConflictRepairs)
	}
	// The budget spans gates: a later gate cannot repair again.
	e.head = publishedSHA(9)
	e.conflicts[publishedSHA(9)] = true
	if got := r.ensureClean(context.Background(), nil); got != gateFailed || len(e.coderPrompts) != maxConflictRepairs {
		t.Fatalf("second gate = %v, coder runs = %d", got, len(e.coderPrompts))
	}
}

func TestRepairerCheckFailuresAreNotConflicts(t *testing.T) {
	e := newRepairEnv(publishedSHA(0), publishedSHA(0))
	e.checkErrs = mergeCheckAttempts
	r := e.repairer("https://github.com/o/r/pull/9")
	if got := r.ensureClean(context.Background(), nil); got != gateFailed || r.failure != conflictCheckFailed {
		t.Fatalf("gate = %v (%s)", got, r.failure)
	}
	if len(e.coderPrompts) != 0 || len(e.pushes) != 0 {
		t.Fatal("a failed check started a repair")
	}
	if len(e.sleeps) != mergeCheckAttempts-1 || e.sleeps[1] <= e.sleeps[0] {
		t.Fatalf("backoff = %v", e.sleeps)
	}

	// A transient failure is retried and then succeeds.
	e2 := newRepairEnv(publishedSHA(0))
	e2.checkErrs = 1
	if got := e2.repairer("").ensureClean(context.Background(), nil); got != gateClean {
		t.Fatalf("transient failure: gate = %v", got)
	}
}

func TestRepairerUnsafeCases(t *testing.T) {
	cases := []struct {
		name   string
		setup  func(e *repairEnv)
		reason escalationReason
		coder  int
	}{
		{"external head change", func(e *repairEnv) { e.remoteHead = publishedSHA(5) }, conflictUnsafe, 0},
		{"ambiguous resolution", func(e *repairEnv) {
			e.resolutionErr = git.ErrUnsafeResolution
		}, conflictAmbiguous, 1},
		{"coder needs human", func(e *repairEnv) { e.coderStatus = "failed" }, conflictAmbiguous, 1},
		{"coder crashed", func(e *repairEnv) { e.coderErr = errors.New("exit 1") }, conflictRepairFailed, 1},
		{"push rejected", func(e *repairEnv) { e.pushErr = errors.New("non-fast-forward") }, conflictPushFailed, 1},
		{"wrong branch", func(e *repairEnv) { e.coderBranch = "feat/other" }, wrongFixBranch, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newRepairEnv(publishedSHA(0), publishedSHA(0))
			c.setup(e)
			r := e.repairer("https://github.com/o/r/pull/9")
			if got := r.ensureClean(context.Background(), nil); got != gateFailed || r.failure != c.reason {
				t.Fatalf("gate = %v (%s), want failed (%s)", got, r.failure, c.reason)
			}
			if len(e.coderPrompts) != c.coder || len(e.pushes) != 0 {
				t.Fatalf("coder runs=%d pushes=%v", len(e.coderPrompts), e.pushes)
			}
		})
	}
}

func TestRepairerCancellationDuringCoder(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want gateResult
	}{
		{"interrupted", context.Canceled, gateCanceled},
		{"failed", context.DeadlineExceeded, gateFailed},
		{"quota in once mode", quotaErr(time.Time{}), gatePaused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newRepairEnv(publishedSHA(0), publishedSHA(0))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			e.onCoder = func(context.Context) { cancel() }
			e.coderErr = tc.err
			r := e.repairer(testPRURL)
			if got := r.ensureClean(ctx, nil); got != tc.want {
				t.Fatalf("gate = %v, want %v", got, tc.want)
			}
			if len(e.pushes) != 0 {
				t.Fatal("pushed after cancellation")
			}
		})
	}
}

func TestRepairerBeforeRepairRunsOnce(t *testing.T) {
	e := newRepairEnv(publishedSHA(0), publishedSHA(0), publishedSHA(1))
	r := e.repairer("https://github.com/o/r/pull/9")
	calls := 0
	if got := r.ensureClean(context.Background(), func(context.Context) escalationReason {
		calls++
		return ""
	}); got != gateRepaired || calls != 1 || r.repairs != 2 {
		t.Fatalf("gate=%v beforeRepair calls=%d repairs=%d", got, calls, r.repairs)
	}

	e2 := newRepairEnv(publishedSHA(0), publishedSHA(0))
	r2 := e2.repairer("https://github.com/o/r/pull/9")
	if got := r2.ensureClean(context.Background(), func(context.Context) escalationReason { return conflictDraftFailed }); got != gateFailed ||
		r2.failure != conflictDraftFailed || len(e2.coderPrompts) != 0 {
		t.Fatalf("gate=%v failure=%s coder=%d", got, r2.failure, len(e2.coderPrompts))
	}
}

// TestReviewLoopConflictAfterApprovalRepeatsReview covers main advancing
// while the reviewer approves: the approval is invalidated, the conflict is
// repaired and pushed, and the new head is reviewed before Ready.
func TestReviewLoopConflictAfterApprovalRepeatsReview(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{approve(), approve()}}
	gh := &fakeGH{}
	l := newTestLoop(t, 3, rev, successCoder(), gh)
	e := newRepairEnv(publishedSHA(0))
	r := e.repairer(l.prURL)
	r.push = func(ctx context.Context, repo, workDir, branch, head string, logger *slog.Logger) (string, error) {
		e.log("push")
		return gh.push(ctx, repo, workDir, branch, head, logger)
	}
	checks := 0
	r.check = func(_ context.Context, _, _, head string) (git.MergeCheck, error) {
		checks++
		// Second check (before Ready) sees main advanced with a conflict.
		return git.MergeCheck{BaseSHA: testBaseSHA, HeadSHA: head, Conflict: checks == 2}, nil
	}
	e.draft, r.draft = true, true
	l.conflicts = r

	if got := l.run(context.Background()); got != reviewApproved {
		t.Fatalf("outcome = %v, want approved", got)
	}
	if rev.calls != 2 || len(e.coderPrompts) != 1 || len(gh.pushes) != 1 || gh.readies != 1 {
		t.Fatalf("reviews=%d repairs=%d pushes=%v readies=%d", rev.calls, len(e.coderPrompts), gh.pushes, gh.readies)
	}
	if !strings.Contains(gh.comments[1], publishedSHA(1)) {
		t.Fatalf("second review not bound to the repaired head: %q", gh.comments[1])
	}
}

func TestFirstReviewRereadsPreviousHeadAfterConflictRepair(t *testing.T) {
	a, b := publishedSHA(0), publishedSHA(1)
	for _, tc := range []struct {
		name string
		end  error
		want reviewOutcome
	}{
		{"catch up", nil, reviewApproved},
		{"merged while stale", &github.PRNotOpenError{URL: testPRURL, State: "MERGED"}, reviewMerged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newRepairEnv(a, a)
			r := e.repairer(testPRURL)
			r.expectedHead = a
			gh := &fakeGH{initialHead: b}
			rev := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
			l := newTestLoop(t, 3, rev, successCoder(), gh)
			l.conflicts = r
			e.draft, r.draft = true, true
			reads := 0
			l.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
				if len(e.pushes) != 1 {
					t.Fatalf("head verification ran before the repair was pushed: %v", e.pushes)
				}
				reads++
				if reads == 1 {
					return draftSnapshot(a), nil
				}
				s := draftSnapshot(b)
				if tc.end != nil {
					s.State = "MERGED"
				}
				return s, nil
			}

			if got := l.run(context.Background()); got != tc.want || len(gh.labels) != 0 {
				t.Fatalf("review=%v want=%v labels=%v", got, tc.want, gh.labels)
			}
			if tc.end == nil {
				if gh.verifies != 4 || rev.calls != 1 || gh.readies != 1 || len(gh.comments) != 1 || !strings.Contains(gh.comments[0], b) {
					t.Fatalf("reviews=%d verifies=%d readies=%d comments=%q", rev.calls, gh.verifies, gh.readies, gh.comments)
				}
			} else if gh.verifies != 2 || rev.calls != 0 || len(gh.comments) != 0 || gh.readies != 0 {
				t.Fatalf("terminal PR: reviews=%d verifies=%d comments=%q readies=%d", rev.calls, gh.verifies, gh.comments, gh.readies)
			}
		})
	}
}

func TestRepairerConfirmsPushedHeadBeforeAnotherRepair(t *testing.T) {
	a, b := publishedSHA(0), publishedSHA(1)
	e := newRepairEnv(a, a, b)
	r := e.repairer(testPRURL)
	r.expectedHead = a
	reads := 0
	r.snapshot = func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
		s, err := e.snapshot(ctx, repo, url)
		if s.HeadSHA == b {
			reads++
			if reads == 1 {
				s.HeadSHA = a
			}
		}
		return s, err
	}
	if got := r.ensureClean(context.Background(), nil); got != gateRepaired ||
		reads != 3 || len(e.pushes) != 2 || r.previousHead != b || r.expectedHead != publishedSHA(2) {
		t.Fatalf("gate=%v reads=%d pushes=%v previous=%s expected=%s", got, reads, e.pushes, r.previousHead, r.expectedHead)
	}
}

func TestReviewLoopConflictGateFailureEscalates(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
	gh := &fakeGH{}
	l := newTestLoop(t, 3, rev, successCoder(), gh)
	e := newRepairEnv(publishedSHA(0), publishedSHA(0))
	e.remoteHead = publishedSHA(5)
	e.draft = true
	l.conflicts = e.repairer(l.prURL)

	if got := l.run(context.Background()); got != reviewEscalated {
		t.Fatalf("outcome = %v", got)
	}
	if rev.calls != 0 || gh.readies != 0 || l.escalation != conflictUnsafe {
		t.Fatalf("reviews=%d readies=%d escalation=%s", rev.calls, gh.readies, l.escalation)
	}
	if len(gh.labels) != 1 || gh.labels[0] != automationStoppedLabel {
		t.Fatalf("labels = %v", gh.labels)
	}
}

func TestConflictStopReportsCauseWithoutRiskLabel(t *testing.T) {
	gh := &fakeGH{}
	if !escalateConflict(context.Background(), discardLogger(), "o/r", testPRURL, conflictRepairsExhausted, gh.comment, gh.addLabel) ||
		len(gh.labels) != 1 || gh.labels[0] != "automation-stopped" || len(gh.comments) != 1 ||
		strings.Contains(gh.comments[0], needsHumanReviewLabel) || !strings.Contains(gh.comments[0], string(conflictRepairsExhausted)) {
		t.Fatalf("labels=%v comments=%v", gh.labels, gh.comments)
	}
}

func TestConflictEscalationSkipsWritesAfterShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gh := &fakeGH{}
	comment := func(ctx context.Context, repo, prURL, body string) error {
		defer cancel()
		return gh.comment(ctx, repo, prURL, body)
	}
	for i := 0; i < 2; i++ {
		if escalateConflict(ctx, discardLogger(), "o/r", testPRURL, conflictRepairFailed, comment, gh.addLabel) {
			t.Fatal("interrupted escalation reported both writes completed")
		}
	}
	if len(gh.comments) != 1 || len(gh.labels) != 0 {
		t.Fatalf("comments = %v, labels = %v, want one comment and no label", gh.comments, gh.labels)
	}
}
