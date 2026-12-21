package delivery

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

// fakeReviewer returns scripted results per call.
type fakeReviewer struct {
	results []*runner.ReviewResult
	errs    []error
	calls   int
	prompts []string
	onCall  func()
}

func (f *fakeReviewer) Review(_ context.Context, prompt, _ string) (*runner.ReviewResult, error) {
	i := f.calls
	f.calls++
	f.prompts = append(f.prompts, prompt)
	if f.onCall != nil {
		f.onCall()
	}
	var err error
	if i < len(f.errs) {
		err = f.errs[i]
	}
	if err != nil {
		return nil, err
	}
	return f.results[i], nil
}

// fakeCoder returns a scripted result.
type fakeCoder struct {
	result  *runner.CoderResult
	err     error
	calls   int
	prompts []string
	onCall  func()
}

func (f *fakeCoder) Run(_ context.Context, prompt, _ string) (*runner.CoderResult, error) {
	f.calls++
	f.prompts = append(f.prompts, prompt)
	if f.onCall != nil {
		f.onCall()
	}
	return f.result, f.err
}

// fakeGH records host-side PR actions.
type fakeGH struct {
	mu        sync.Mutex
	comments  []string
	readies   int
	labels    []string
	pushes    []string
	pushRepos []string
	readyErr  error
	pushErr   error
	pushHead  string
	labelErr  error
	actionLog []string
	// verifies counts local checkout checks; headFn overrides the local
	// head for a given call (0-based).
	verifies                int
	headFn                  func(call int) (string, error)
	initialHead, remoteHead string
	// fixHead is the local commit the coder made and push has not published
	// yet; the local checkout reports it as its head until a push succeeds.
	fixHead string
}

// commitFix models the coder's local fix commit: the commit the next
// successful push publishes.
func (g *fakeGH) commitFix() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.fixHead = publishedSHA(len(g.pushes) + 1)
}

// fixCoder commits a fix locally after each successful run of the inner coder.
type fixCoder struct {
	inner runner.Coder
	gh    *fakeGH
}

func (c fixCoder) Run(ctx context.Context, prompt, workDir string) (*runner.CoderResult, error) {
	res, err := c.inner.Run(ctx, prompt, workDir)
	if err == nil && res != nil && res.Status == "success" {
		c.gh.commitFix()
	}
	return res, err
}

// publishedSHA returns a deterministic full commit id for the n-th published
// head (0 = initial publication, 1 = first fix push, ...).
func publishedSHA(n int) string {
	return strings.Repeat(string(rune('a'+n)), 40)
}

func (g *fakeGH) checkoutHead(_ context.Context, _, _, _ string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	call := g.verifies
	g.verifies++
	g.actionLog = append(g.actionLog, "verify")
	if g.headFn != nil {
		return g.headFn(call)
	}
	if g.fixHead != "" {
		return g.fixHead, nil
	}
	return g.publishedHead(), nil
}

func (g *fakeGH) publishedHead() string {
	if g.remoteHead != "" {
		return g.remoteHead
	}
	if g.initialHead != "" {
		return g.initialHead
	}
	return publishedSHA(0)
}

func draftSnapshot(sha string) github.PRSnapshot {
	s := snap("MERGEABLE", "OPEN", sha)
	s.IsDraft = true
	return s
}

func (g *fakeGH) snapshot(_ context.Context, _, _ string) (github.PRSnapshot, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.actionLog = append(g.actionLog, "snapshot")
	return draftSnapshot(g.publishedHead()), nil
}

func (g *fakeGH) comment(_ context.Context, _, _, body string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.comments = append(g.comments, body)
	g.actionLog = append(g.actionLog, "comment")
	return nil
}

func (g *fakeGH) ready(_ context.Context, _, _ string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.readies++
	g.actionLog = append(g.actionLog, "ready")
	return g.readyErr
}

func (g *fakeGH) addLabel(_ context.Context, _, _, label string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.labels = append(g.labels, label)
	g.actionLog = append(g.actionLog, "label")
	return g.labelErr
}

// addLabelIf attaches the label only if guard still passes, like github.AddPRLabelIf.
func (g *fakeGH) addLabelIf(ctx context.Context, repo, prURL, label string, guard func(context.Context) error) error {
	if guard != nil {
		if err := guard(ctx); err != nil {
			return err
		}
	}
	return g.addLabel(ctx, repo, prURL, label)
}

func (g *fakeGH) push(_ context.Context, repo, _, branch, head string, _ *slog.Logger) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pushes = append(g.pushes, branch)
	g.pushRepos = append(g.pushRepos, repo)
	g.actionLog = append(g.actionLog, "push")
	if g.pushErr != nil {
		return "", g.pushErr
	}
	if head == "" {
		head = g.pushHead
		if head == "" {
			head = publishedSHA(len(g.pushes))
		}
	}
	g.remoteHead = head
	g.fixHead = ""
	return head, nil
}

func strPtr(s string) *string { return &s }

func approve() *runner.ReviewResult {
	return &runner.ReviewResult{Verdict: runner.VerdictApprove, Summary: "looks good"}
}

func requestChanges() *runner.ReviewResult {
	return &runner.ReviewResult{
		Verdict: runner.VerdictRequestChanges,
		Summary: "missing tests",
		Comments: []runner.ReviewComment{
			{File: "main.go", Line: 42, Severity: "blocker", Comment: "add a test for X"},
		},
	}
}

func successCoder() *fakeCoder {
	return &fakeCoder{result: &runner.CoderResult{Status: "success", Branch: strPtr("feat/issue-7-x"), Summary: "fixed"}}
}

func newTestLoop(t *testing.T, maxRounds int, rev *fakeReviewer, coder *fakeCoder, gh *fakeGH) *reviewLoop {
	t.Helper()
	root := t.TempDir()
	skill := filepath.Join(".agents", "skills", "review-pr", "SKILL.md")
	if err := os.MkdirAll(filepath.Join(root, filepath.Dir(skill)), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, skill), []byte("REVIEW SKILL"), 0o600); err != nil {
		t.Fatal(err)
	}
	return &reviewLoop{
		repo:           "o/r",
		repoRoot:       root,
		reviewerCfg:    &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: "codex", Model: "m1"}, MaxRounds: maxRounds},
		issue:          &github.Issue{Number: 7, Title: "Do X", Body: "body text", Milestone: &github.Milestone{Title: "release/0.0.4"}},
		prURL:          "https://github.com/o/r/pull/9",
		branch:         "feat/issue-7-x",
		workDir:        t.TempDir(),
		workflowPrompt: "WORKFLOW PROMPT",
		logger:         discardLogger(),
		newReviewer:    func(int) runner.Reviewer { return rev },
		newCoder:       func(int) runner.Coder { return fixCoder{inner: coder, gh: gh} },
		comment:        gh.comment,
		ready:          gh.ready,
		addLabel:       gh.addLabelIf,
		push:           gh.push,
		checkoutHead:   gh.checkoutHead,
		snapshot:       gh.snapshot,
	}
}

func TestReviewLoopApproveFirstRound(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
	coder := successCoder()
	gh := &fakeGH{}
	l := newTestLoop(t, 3, rev, coder, gh)

	if got := l.run(context.Background()); got != reviewApproved {
		t.Fatalf("outcome = %v, want approved", got)
	}
	if rev.calls != 1 || coder.calls != 0 {
		t.Fatalf("reviewer calls = %d, coder calls = %d", rev.calls, coder.calls)
	}
	if gh.readies != 1 || len(gh.labels) != 0 || len(gh.pushes) != 0 {
		t.Fatalf("readies=%d labels=%v pushes=%v", gh.readies, gh.labels, gh.pushes)
	}
	if len(gh.comments) != 1 || !strings.Contains(gh.comments[0], "round 1/3") || !strings.Contains(gh.comments[0], "codex (m1)") {
		t.Fatalf("unexpected comments: %q", gh.comments)
	}
	p := rev.prompts[0]
	for _, want := range []string{"REVIEW SKILL", "Review round 1/3", "https://github.com/o/r/pull/9", "#7", "Do X", "release/0.0.4", "body text"} {
		if !strings.Contains(p, want) {
			t.Errorf("review prompt missing %q:\n%s", want, p)
		}
	}
}

// TestReviewLoopCanceledDuringPush checks that shutdown while the fix push is
// stalled reports cancellation and posts no escalation or label.
func TestReviewLoopCanceledDuringPush(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}
	gh := &fakeGH{}
	l := newTestLoop(t, 3, rev, successCoder(), gh)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	l.push = func(ctx context.Context, _, _, _, _ string, _ *slog.Logger) (string, error) {
		cancel() // shutdown arrives while git push is stalled
		<-ctx.Done()
		return "", ctx.Err()
	}

	if got := l.run(ctx); got != reviewCanceled {
		t.Fatalf("outcome = %v, want canceled", got)
	}
	if len(gh.labels) != 0 || gh.readies != 0 || len(gh.comments) != 1 {
		t.Fatalf("labels=%v readies=%d comments=%d; want only the round comment", gh.labels, gh.readies, len(gh.comments))
	}
	if rev.calls != 1 {
		t.Errorf("reviewer ran %d times after cancellation", rev.calls)
	}
}

func TestReviewLoopShutdownDuringHandoff(t *testing.T) {
	for _, tc := range []struct {
		name    string
		comment bool
		err     error
		want    Result
	}{
		{"interrupted label", false, context.Canceled, ResultCanceled},
		{"completed handoff", false, nil, ResultHandoff},
		{"failed label", false, errors.New("label failed"), ResultEscalated},
		{"interrupted comment", true, context.Canceled, ResultCanceled},
		{"completed comment", true, nil, ResultCanceled},
		{"failed comment", true, errors.New("comment failed"), ResultEscalated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}
			gh := &fakeGH{}
			l := newTestLoop(t, 1, rev, successCoder(), gh)
			if tc.comment {
				l.comment = func(ctx context.Context, repo, prURL, body string) error {
					if strings.Contains(body, "automation stopped") {
						cancel()
						return tc.err
					}
					return gh.comment(ctx, repo, prURL, body)
				}
			}
			l.addLabel = func(context.Context, string, string, string, func(context.Context) error) error {
				if tc.comment {
					t.Error("attempted label after shutdown during escalation comment")
				}
				cancel()
				return tc.err
			}
			got, done := reviewWorkResult(l, l.run(ctx), testPRURL, discardLogger())
			if !done || got != tc.want {
				t.Fatalf("result = %v, done = %v, want %v and done", got, done, tc.want)
			}
		})
	}
}

func TestReviewLoopRequestChangesThenApprove(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}
	coder := successCoder()
	gh := &fakeGH{}
	l := newTestLoop(t, 3, rev, coder, gh)

	if got := l.run(context.Background()); got != reviewApproved {
		t.Fatalf("outcome = %v, want approved", got)
	}
	if rev.calls != 2 || coder.calls != 1 {
		t.Fatalf("reviewer calls = %d, coder calls = %d", rev.calls, coder.calls)
	}
	want := []string{"verify", "snapshot", "verify", "snapshot", "comment", "snapshot", "push", "verify", "snapshot", "verify", "snapshot", "comment", "verify", "snapshot", "ready"}
	if strings.Join(gh.actionLog, ",") != strings.Join(want, ",") {
		t.Fatalf("actions = %v, want %v", gh.actionLog, want)
	}
	if gh.pushes[0] != "feat/issue-7-x" {
		t.Fatalf("pushed branch = %q", gh.pushes[0])
	}
	if !strings.Contains(rev.prompts[1], "Review round 2/3") {
		t.Errorf("second review prompt missing round 2/3")
	}
	fp := coder.prompts[0]
	for _, want := range []string{"WORKFLOW PROMPT", "Stay on the current branch `feat/issue-7-x`", "AGENTS.md", "missing tests", "main.go:42", "add a test for X"} {
		if !strings.Contains(fp, want) {
			t.Errorf("fix prompt missing %q:\n%s", want, fp)
		}
	}
}

func TestReviewLoopMaxRoundsExhausted(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), requestChanges()}}
	coder := successCoder()
	gh := &fakeGH{labelErr: errors.New("label failed")} // best-effort: ignored
	l := newTestLoop(t, 2, rev, coder, gh)

	if got := l.run(context.Background()); got != reviewEscalated {
		t.Fatalf("outcome = %v, want escalated", got)
	}
	if rev.calls != 2 || coder.calls != 1 || len(gh.pushes) != 1 {
		t.Fatalf("reviewer=%d coder=%d pushes=%d", rev.calls, coder.calls, len(gh.pushes))
	}
	if gh.readies != 0 {
		t.Fatal("PR must stay Draft")
	}
	if len(gh.labels) != 1 || gh.labels[0] != automationStoppedLabel {
		t.Fatalf("labels = %v", gh.labels)
	}
	last := gh.comments[len(gh.comments)-1]
	if !strings.Contains(last, "automation stopped") || !strings.Contains(last, "2/2") {
		t.Fatalf("missing escalation note: %q", last)
	}
}

func assertPrivateDiagnostic(t *testing.T, comments []string, local, marker string) {
	t.Helper()
	public := strings.Join(comments, "\n")
	if !strings.Contains(public, "automation stopped") || strings.Contains(public, marker) {
		t.Errorf("unexpected public comments: %q", comments)
	}
	if !strings.Contains(local, marker) {
		t.Errorf("local log missing diagnostic %q: %s", marker, local)
	}
}

func TestReviewLoopRejectsApprovalWithUnknownSeverity(t *testing.T) {
	result := approve()
	result.Comments = []runner.ReviewComment{{File: "a.go", Severity: "high", Comment: "bug"}}
	gh := &fakeGH{}
	l := newTestLoop(t, 3, &fakeReviewer{results: []*runner.ReviewResult{result}}, successCoder(), gh)
	if got := l.run(context.Background()); got != reviewEscalated || gh.readies != 0 {
		t.Fatalf("outcome=%v readies=%d", got, gh.readies)
	}
}

func TestReviewLoopReviewerError(t *testing.T) {
	rev := &fakeReviewer{errs: []error{errors.New("boom")}}
	coder := successCoder()
	gh := &fakeGH{}
	l := newTestLoop(t, 3, rev, coder, gh)

	var local strings.Builder
	l.logger = slog.New(slog.NewTextHandler(&local, nil))
	if got := l.run(context.Background()); got != reviewEscalated {
		t.Fatalf("outcome = %v, want escalated", got)
	}
	assertPrivateDiagnostic(t, gh.comments, local.String(), "boom")
	if coder.calls != 0 || gh.readies != 0 || len(gh.pushes) != 0 {
		t.Fatalf("coder=%d readies=%d pushes=%d", coder.calls, gh.readies, len(gh.pushes))
	}
	if len(gh.labels) != 1 || gh.labels[0] != automationStoppedLabel {
		t.Fatalf("labels = %v", gh.labels)
	}
	if len(gh.comments) != 1 || !strings.Contains(gh.comments[0], "reviewer failed") {
		t.Fatalf("comments = %q", gh.comments)
	}
}

func TestReviewLoopOversizedConflictingVerdictKeepsDraft(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake reviewer requires a POSIX shell")
	}
	gh := &fakeGH{}
	l := newTestLoop(t, 3, nil, successCoder(), gh)
	l.reviewerCfg.Provider = runner.ProviderClaude
	// Pad a real request_changes record past the production 16 MiB bound.
	script := `#!/bin/sh
cat >/dev/null
printf '{"type":"result","structured_output":{"verdict":"request_changes","summary":"%16777216s","comments":[]}}\n' changes
printf '%s' '{"type":"result","structured_output":{"verdict":"approve","summary":"ok","comments":[]}}'
`
	binary := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	l.newReviewer = func(int) runner.Reviewer {
		return &runner.SubprocessReviewer{Provider: runner.ProviderClaude, Binary: binary}
	}
	var local strings.Builder
	l.logger = slog.New(slog.NewTextHandler(&local, nil))
	if got := l.run(context.Background()); got != reviewEscalated || gh.readies != 0 {
		t.Fatalf("outcome = %v, Ready calls = %d", got, gh.readies)
	}
	assertPrivateDiagnostic(t, gh.comments, local.String(), "ambiguous claude terminal result")
}

func TestReviewLoopReviewerCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rev := &fakeReviewer{errs: []error{context.Canceled}}
	gh := &fakeGH{}
	l := newTestLoop(t, 3, rev, successCoder(), gh)

	if got := l.run(ctx); got != reviewCanceled {
		t.Fatalf("outcome = %v, want canceled", got)
	}
	if len(gh.labels) != 0 || len(gh.comments) != 0 {
		t.Fatalf("no GitHub actions expected on cancel: labels=%v comments=%v", gh.labels, gh.comments)
	}
}

func TestReviewLoopCoderFixFailure(t *testing.T) {
	tests := []struct {
		name  string
		coder *fakeCoder
		gh    *fakeGH
	}{
		{"run error", &fakeCoder{err: errors.New("private-marker")}, &fakeGH{}},
		{"failed status", &fakeCoder{result: &runner.CoderResult{Status: "failed", Summary: "private-marker"}}, &fakeGH{}},
		{"wrong branch", &fakeCoder{result: &runner.CoderResult{Status: "success", Branch: strPtr("private-marker")}}, &fakeGH{}},
		{"push error", successCoder(), &fakeGH{pushErr: errors.New("private-marker")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}
			l := newTestLoop(t, 3, rev, tt.coder, tt.gh)

			var local strings.Builder
			l.logger = slog.New(slog.NewTextHandler(&local, nil))
			if got := l.run(context.Background()); got != reviewEscalated {
				t.Fatalf("outcome = %v, want escalated", got)
			}
			assertPrivateDiagnostic(t, tt.gh.comments, local.String(), "private-marker")
			if rev.calls != 1 {
				t.Fatalf("reviewer calls = %d, want 1", rev.calls)
			}
			if tt.gh.readies != 0 {
				t.Fatal("PR must stay Draft")
			}
			if len(tt.gh.labels) != 1 || tt.gh.labels[0] != automationStoppedLabel {
				t.Fatalf("labels = %v", tt.gh.labels)
			}
		})
	}
}

func TestReviewLoopReadyFailureEscalates(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
	gh := &fakeGH{readyErr: errors.New("private-marker")}
	l := newTestLoop(t, 3, rev, successCoder(), gh)

	var local strings.Builder
	l.logger = slog.New(slog.NewTextHandler(&local, nil))
	if got := l.run(context.Background()); got != reviewEscalated {
		t.Fatalf("outcome = %v, want escalated", got)
	}
	assertPrivateDiagnostic(t, gh.comments, local.String(), "private-marker")
	if len(gh.labels) != 1 {
		t.Fatalf("labels = %v", gh.labels)
	}
}

func TestReviewLoopMissingSkillEscalates(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
	gh := &fakeGH{}
	l := newTestLoop(t, 3, rev, successCoder(), gh)
	l.reviewerCfg.Skill = "missing/SKILL.md"

	var local strings.Builder
	l.logger = slog.New(slog.NewTextHandler(&local, nil))
	if got := l.run(context.Background()); got != reviewEscalated {
		t.Fatalf("outcome = %v, want escalated", got)
	}
	assertPrivateDiagnostic(t, gh.comments, local.String(), "missing")
	if rev.calls != 0 {
		t.Fatalf("reviewer must not run without a skill, calls = %d", rev.calls)
	}
}

func TestDisabledReviewerSkipsDraftAndReview(t *testing.T) {
	w := &issueWorker{logger: discardLogger()}
	issue := &github.Issue{Number: 1}
	for _, cfg := range []*config.Config{
		{Repo: "o/r"},
		{Repo: "o/r", Reviewer: &config.ReviewerConfig{}},
	} {
		w.cfg = cfg
		if reviewEnabled(cfg) {
			t.Errorf("reviewEnabled(%+v) = true, want false (non-draft PR)", cfg.Reviewer)
		}
		if l := w.newReviewLoop(issue, "p", "dir", "b", "url", discardLogger()); l != nil {
			t.Errorf("newReviewLoop returned a loop for disabled reviewer %+v", cfg.Reviewer)
		}
	}
}

func TestEnabledReviewerBuildsLoop(t *testing.T) {
	cfg := &config.Config{
		Repo:     "o/r",
		Coder:    config.AgentConfig{Provider: "claude", Model: "opus", Effort: "high"},
		Reviewer: &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: "agy", Model: "gem"}, MaxRounds: 2},
	}
	w := &issueWorker{cfg: cfg, logDir: "logs", logger: discardLogger()}
	if !reviewEnabled(cfg) {
		t.Fatal("reviewEnabled = false, want true (draft PR)")
	}
	issue := &github.Issue{Number: 5}
	l := w.newReviewLoop(issue, "p", "dir", "b", "url", discardLogger())
	if l == nil {
		t.Fatal("expected a review loop")
	}
	sr, ok := l.newReviewer(2).(*runner.SubprocessReviewer)
	if !ok {
		t.Fatalf("reviewer type = %T", l.newReviewer(2))
	}
	if sr.Provider != "antigravity" || sr.Binary != "agy" || sr.Model != "gem" || sr.RunLabel != "review-issue-5-round-2" {
		t.Fatalf("unexpected reviewer: %+v", sr)
	}
	sc, ok := l.newCoder(1).(*runner.SubprocessCoder)
	if !ok {
		t.Fatalf("coder type = %T", l.newCoder(1))
	}
	if sc.Model != "opus" || sc.Effort != "high" || sc.Binary != "claude" {
		t.Fatalf("unexpected coder: %+v", sc)
	}
}

// TestReviewLoopFixOmittedBranchPushesVerifiedBranch checks that a fix coder
// omitting the branch still pushes the verified branch to the configured
// repository, and that a refused push escalates without readying the PR.
func TestReviewLoopFixOmittedBranchPushesVerifiedBranch(t *testing.T) {
	t.Run("omitted branch", func(t *testing.T) {
		rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}
		coder := &fakeCoder{result: &runner.CoderResult{Status: "success", Summary: "fixed"}}
		gh := &fakeGH{}
		l := newTestLoop(t, 3, rev, coder, gh)
		if got := l.run(context.Background()); got != reviewApproved {
			t.Fatalf("outcome = %v, want approved", got)
		}
		if len(gh.pushes) != 1 || gh.pushes[0] != "feat/issue-7-x" || gh.pushRepos[0] != "o/r" {
			t.Fatalf("pushes = %v repos = %v", gh.pushes, gh.pushRepos)
		}
	})

	t.Run("refused push escalates", func(t *testing.T) {
		rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}
		coder := &fakeCoder{result: &runner.CoderResult{Status: "success", Summary: "fixed"}}
		gh := &fakeGH{pushErr: errors.New("refusing to push: reported branch does not match checked-out branch")}
		l := newTestLoop(t, 3, rev, coder, gh)
		if got := l.run(context.Background()); got != reviewEscalated {
			t.Fatalf("outcome = %v, want escalated", got)
		}
		if gh.readies != 0 || rev.calls != 1 {
			t.Fatalf("readies = %d reviewer calls = %d", gh.readies, rev.calls)
		}
		for _, c := range gh.comments {
			if strings.Contains(c, "checked-out") {
				t.Errorf("escalation leaked internal error: %q", c)
			}
		}
	})
}

// headSequence returns a headFn that answers the given results in order and
// repeats the last one.
func headSequence(results ...func() (string, error)) func(int) (string, error) {
	return func(call int) (string, error) {
		if call >= len(results) {
			call = len(results) - 1
		}
		return results[call]()
	}
}

func head(sha string) func() (string, error) {
	return func() (string, error) { return sha, nil }
}

func headErr(msg string) func() (string, error) {
	return func() (string, error) { return "", errors.New(msg) }
}

// TestReviewLoopBindsRoundsToPublishedSHA checks that each round comment
// names the reviewed commit and that the second round reviews and promotes
// the newly pushed SHA.
func TestReviewLoopBindsRoundsToPublishedSHA(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}
	gh := &fakeGH{}
	l := newTestLoop(t, 3, rev, successCoder(), gh)

	if got := l.run(context.Background()); got != reviewApproved {
		t.Fatalf("outcome = %v, want approved", got)
	}
	if len(gh.comments) != 2 {
		t.Fatalf("comments = %q", gh.comments)
	}
	first, second := publishedSHA(0), publishedSHA(1)
	if !strings.Contains(gh.comments[0], "**Reviewed commit:** `"+first+"`") {
		t.Errorf("round 1 comment does not name %s:\n%s", first, gh.comments[0])
	}
	if !strings.Contains(gh.comments[1], "**Reviewed commit:** `"+second+"`") || strings.Contains(gh.comments[1], first) {
		t.Errorf("round 2 comment does not name only the new SHA %s:\n%s", second, gh.comments[1])
	}
	log := gh.actionLog
	if len(log) < 2 || log[len(log)-1] != "ready" || log[len(log)-2] != "snapshot" {
		t.Errorf("Ready must immediately follow head verification: %v", log)
	}
}

// TestReviewLoopWithholdsPromotionOnHeadChange covers external pushes, local
// edits and failed head lookups before, during and after review. Each case
// must leave the Draft unpromoted, escalate with a fixed public message and
// keep the diagnostic in local logs only.
func TestReviewLoopWithholdsPromotionOnHeadChange(t *testing.T) {
	a, f := publishedSHA(0), strings.Repeat("f", 40)
	tests := []struct {
		name          string
		results       []*runner.ReviewResult
		headFn        func(int) (string, error)
		reviewerCalls int
		coderCalls    int
		verdictPosted bool
		reason        escalationReason
		marker        string
	}{
		{
			name:    "failed head lookup before review",
			results: []*runner.ReviewResult{approve()},
			headFn:  headSequence(headErr("private-marker gh api down")),
			reason:  headUnverified, marker: "private-marker",
		},
		{
			name:          "external push during review",
			results:       []*runner.ReviewResult{approve()},
			headFn:        headSequence(head(a), headErr("private-marker head commit "+f+" does not match local")),
			reviewerCalls: 1,
			reason:        headChanged, marker: "private-marker",
		},
		{
			name:          "local edits during review",
			results:       []*runner.ReviewResult{approve()},
			headFn:        headSequence(head(a), headErr("private-marker working tree has uncommitted changes")),
			reviewerCalls: 1,
			reason:        headChanged, marker: "private-marker",
		},
		{
			name:          "local commit during request_changes review",
			results:       []*runner.ReviewResult{requestChanges()},
			headFn:        headSequence(head(a), head(f)),
			reviewerCalls: 1,
			reason:        headChanged, marker: f,
		},
		{
			name:          "external push before Ready",
			results:       []*runner.ReviewResult{approve()},
			headFn:        headSequence(head(a), head(a), headErr("private-marker head commit changed")),
			reviewerCalls: 1, verdictPosted: true,
			reason: headChanged, marker: "private-marker",
		},
		{
			name:          "failed head lookup before Ready",
			results:       []*runner.ReviewResult{approve()},
			headFn:        headSequence(head(a), head(a), headErr("private-marker gh timeout")),
			reviewerCalls: 1, verdictPosted: true,
			reason: headChanged, marker: "private-marker",
		},
		{
			name:          "pushed fix does not match published head",
			results:       []*runner.ReviewResult{requestChanges(), approve()},
			headFn:        headSequence(head(a), head(a), headErr("private-marker PR head is stale")),
			reviewerCalls: 1, coderCalls: 1, verdictPosted: true,
			reason: headUnverified, marker: "private-marker",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rev := &fakeReviewer{results: tt.results}
			coder := successCoder()
			gh := &fakeGH{headFn: tt.headFn}
			l := newTestLoop(t, 3, rev, coder, gh)

			var local strings.Builder
			l.logger = slog.New(slog.NewTextHandler(&local, nil))
			if got := l.run(context.Background()); got != reviewEscalated {
				t.Fatalf("outcome = %v, want escalated", got)
			}
			if gh.readies != 0 {
				t.Fatal("PR must stay Draft")
			}
			if rev.calls != tt.reviewerCalls || coder.calls != tt.coderCalls {
				t.Fatalf("reviewer calls = %d, coder calls = %d", rev.calls, coder.calls)
			}
			assertPrivateDiagnostic(t, gh.comments, local.String(), tt.marker)
			last := gh.comments[len(gh.comments)-1]
			if !strings.Contains(last, string(tt.reason)) {
				t.Errorf("escalation %q missing reason %q", last, tt.reason)
			}
			posted := false
			for _, c := range gh.comments {
				if strings.Contains(c, "**Verdict:**") {
					posted = true
				}
			}
			if posted != tt.verdictPosted {
				t.Errorf("verdict posted = %v, want %v: %q", posted, tt.verdictPosted, gh.comments)
			}
			if len(gh.labels) != 1 || gh.labels[0] != automationStoppedLabel {
				t.Fatalf("labels = %v", gh.labels)
			}
		})
	}
}

func TestReviewLoopCanceledDuringHeadVerification(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	gh := &fakeGH{headFn: func(int) (string, error) {
		cancel()
		return "", context.Canceled
	}}
	rev := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
	l := newTestLoop(t, 3, rev, successCoder(), gh)
	if got := l.run(ctx); got != reviewCanceled {
		t.Fatalf("outcome = %v, want canceled", got)
	}
	if rev.calls != 0 || len(gh.comments) != 0 || len(gh.labels) != 0 || gh.readies != 0 {
		t.Fatalf("no actions expected: reviewer=%d comments=%q labels=%v readies=%d", rev.calls, gh.comments, gh.labels, gh.readies)
	}
}

func TestVerifyHeadRetriesOnlyPreviousCommit(t *testing.T) {
	a, b, c := publishedSHA(0), publishedSHA(1), publishedSHA(2)
	mismatch := func(remote, local string) func() (string, error) {
		return func() (string, error) { return "", &github.HeadMismatchError{Published: remote, Local: local} }
	}
	stale := mismatch(a, b)
	for _, tc := range []struct {
		name, previous string
		sequence       func(int) (string, error)
		calls          int
		want           string
	}{
		{"catch up", a, headSequence(stale, stale, head(b)), 3, b},
		{"exhausted", a, headSequence(stale), 4, ""},
		{"initial round", "", headSequence(stale), 1, ""},
		{"external push", a, headSequence(mismatch(c, b)), 1, ""},
		{"local changed", a, headSequence(stale, head(c)), 2, ""},
		{"local changed while stale", a, headSequence(stale, mismatch(a, c)), 2, ""},
		{"lookup failed", a, headSequence(stale, headErr("lookup failed")), 2, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gh := &fakeGH{headFn: tc.sequence}
			got, err := verifyHeadWithRetry(context.Background(), slog.Default(), tc.previous, "", []time.Duration{0, 0, 0}, sleepCtx, func(ctx context.Context) (string, error) {
				return gh.checkoutHead(ctx, "", "", "")
			})
			if got != tc.want || (err == nil) != (tc.want != "") || gh.verifies != tc.calls {
				t.Fatalf("got %q, err=%v, calls=%d, want %q after %d calls", got, err, gh.verifies, tc.want, tc.calls)
			}
		})
	}
}

func TestVerifyHeadRetryCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gh := &fakeGH{headFn: func(int) (string, error) {
		cancel()
		return "", &github.HeadMismatchError{Published: publishedSHA(0), Local: publishedSHA(1)}
	}}
	_, err := verifyHeadWithRetry(ctx, slog.Default(), publishedSHA(0), "", []time.Duration{time.Hour}, sleepCtx, func(ctx context.Context) (string, error) {
		return gh.checkoutHead(ctx, "", "", "")
	})
	if !errors.Is(err, context.Canceled) || gh.verifies != 1 {
		t.Fatalf("err=%v calls=%d", err, gh.verifies)
	}
}

// pausedPR is a fake PR reader for revalidation after a quota pause.
type pausedPR struct {
	mu    sync.Mutex
	reads int
	snap  func(read int) (github.PRSnapshot, error)
}

func (p *pausedPR) read(_ context.Context, _, _ string) (github.PRSnapshot, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reads++
	return p.snap(p.reads)
}

// openDraftAt returns a reader reporting the open Draft at sha.
func openDraftAt(sha string) *pausedPR {
	return &pausedPR{snap: func(int) (github.PRSnapshot, error) {
		return draftSnapshot(sha), nil
	}}
}

// enablePause makes l resume after quota pauses, recording the providers it
// waited for.
func enablePause(l *reviewLoop, pr *pausedPR) *[]string {
	var waits []string
	l.coderProvider = "claude"
	l.retryDelay = time.Millisecond
	l.snapshot = pr.read
	l.waitProvider = func(ctx context.Context, provider string) error {
		waits = append(waits, provider)
		return ctx.Err()
	}
	return &waits
}

func reviewQuota() error {
	return &runner.QuotaError{Provider: "codex", Role: "reviewer", Reason: runner.QuotaReasonUsageLimit}
}

// TestReviewLoopResumesReviewWithoutConsumingRound checks that a quota
// failure and a call skipped during the pause repeat only the review call in
// the same round, after waiting and revalidating the published head, and
// post exactly one review comment.
func TestReviewLoopResumesReviewWithoutConsumingRound(t *testing.T) {
	rev := &fakeReviewer{
		results: []*runner.ReviewResult{nil, nil, approve()},
		errs:    []error{reviewQuota(), skipped("codex", nil)},
	}
	gh := &fakeGH{}
	l := newTestLoop(t, 3, rev, successCoder(), gh)
	pr := openDraftAt(publishedSHA(0))
	waits := enablePause(l, pr)

	if got := l.run(context.Background()); got != reviewApproved {
		t.Fatalf("outcome = %v, want approved", got)
	}
	if rev.calls != 3 || len(*waits) != 2 || pr.reads != 5 {
		t.Fatalf("reviewer calls=%d waits=%v reads=%d; want 3, 2, 5", rev.calls, *waits, pr.reads)
	}
	for _, p := range *waits {
		if p != "codex" {
			t.Errorf("waited for %q, want the reviewer provider codex", p)
		}
	}
	for i, p := range rev.prompts {
		if !strings.Contains(p, "Review round 1/3") {
			t.Errorf("review attempt %d left round 1: %q", i+1, p)
		}
	}
	if len(gh.comments) != 1 || !strings.Contains(gh.comments[0], "round 1/3") {
		t.Fatalf("comments = %q; want one round 1/3 comment", gh.comments)
	}
	if len(gh.labels) != 0 || gh.readies != 1 || l.escalation != "" {
		t.Fatalf("labels=%v readies=%d escalation=%q", gh.labels, gh.readies, l.escalation)
	}
}

// TestReviewLoopResumesFixKeepingFindingsAndRound checks that a fix coder
// interrupted by a quota resumes with the same findings and a continuation
// instruction, without consuming a round or repeating the review comment.
func TestReviewLoopResumesFixKeepingFindingsAndRound(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}
	coder := &scriptedCoder{step: func(n int, _, _ string) (*runner.CoderResult, error) {
		if n == 1 {
			return nil, quotaErr(time.Time{})
		}
		return &runner.CoderResult{Status: "success", Branch: strPtr("feat/issue-7-x")}, nil
	}}
	gh := &fakeGH{}
	l := newTestLoop(t, 3, rev, nil, gh)
	l.newCoder = func(int) runner.Coder { return coder }
	pr := &pausedPR{snap: func(int) (github.PRSnapshot, error) { return draftSnapshot(gh.publishedHead()), nil }}
	waits := enablePause(l, pr)

	if got := l.run(context.Background()); got != reviewApproved {
		t.Fatalf("outcome = %v, want approved", got)
	}
	if coder.calls() != 2 || rev.calls != 2 || len(gh.pushes) != 1 {
		t.Fatalf("coder=%d reviewer=%d pushes=%v; want 2, 2, one push", coder.calls(), rev.calls, gh.pushes)
	}
	if len(*waits) != 1 || (*waits)[0] != "claude" {
		t.Fatalf("waits = %v, want the coder provider once", *waits)
	}
	first, resumed := coder.prompts[0], coder.prompts[1]
	if strings.Contains(first, "Resuming after a provider quota pause") {
		t.Error("first fix attempt used the continuation prompt")
	}
	for _, want := range []string{"Resuming after a provider quota pause", "after review round 1/3", "add a test for X", publishedSHA(0) + "..HEAD"} {
		if !strings.Contains(resumed, want) {
			t.Errorf("resumed fix prompt lacks %q", want)
		}
	}
	if len(gh.comments) != 2 || !strings.Contains(gh.comments[0], "round 1/3") || !strings.Contains(gh.comments[1], "round 2/3") {
		t.Fatalf("comments = %q; want rounds 1/3 and 2/3 once each", gh.comments)
	}
	if len(gh.labels) != 0 {
		t.Fatalf("labels = %v", gh.labels)
	}
}

// TestReviewLoopQuotaWithoutWaitingNeverEscalates checks that without a
// pause hook (--once) a quota failure stops the loop without any comment,
// escalation or label.
func TestReviewLoopQuotaWithoutWaitingNeverEscalates(t *testing.T) {
	t.Run("review", func(t *testing.T) {
		rev := &fakeReviewer{results: []*runner.ReviewResult{nil}, errs: []error{reviewQuota()}}
		gh := &fakeGH{}
		l := newTestLoop(t, 3, rev, successCoder(), gh)
		if got := l.run(context.Background()); got != reviewPaused {
			t.Fatalf("outcome = %v, want paused", got)
		}
		if len(gh.comments) != 0 || len(gh.labels) != 0 || l.escalation != "" {
			t.Fatalf("comments=%q labels=%v escalation=%q", gh.comments, gh.labels, l.escalation)
		}
	})
	t.Run("fix", func(t *testing.T) {
		rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}
		coder := &fakeCoder{err: skipped("claude", quotaErr(time.Time{}))}
		gh := &fakeGH{}
		l := newTestLoop(t, 3, rev, coder, gh)
		if got := l.run(context.Background()); got != reviewPaused {
			t.Fatalf("outcome = %v, want paused", got)
		}
		if len(gh.comments) != 1 || len(gh.labels) != 0 || len(gh.pushes) != 0 || l.escalation != "" {
			t.Fatalf("comments=%q labels=%v pushes=%v escalation=%q", gh.comments, gh.labels, gh.pushes, l.escalation)
		}
	})
}

// TestReviewLoopCanceledDuringQuotaPause checks that shutdown during the
// pause ends the loop without another harness call or GitHub write.
func TestReviewLoopCanceledDuringQuotaPause(t *testing.T) {
	for _, step := range []string{"review", "fix"} {
		t.Run(step, func(t *testing.T) {
			rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}
			coder := &fakeCoder{err: quotaErr(time.Time{})}
			wantComments := 1 // the round 1 review comment precedes the fix
			if step == "review" {
				rev = &fakeReviewer{results: []*runner.ReviewResult{nil}, errs: []error{reviewQuota()}}
				wantComments = 0
			}
			gh := &fakeGH{}
			l := newTestLoop(t, 3, rev, coder, gh)
			pr := openDraftAt(publishedSHA(0))
			enablePause(l, pr)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			l.waitProvider = func(ctx context.Context, _ string) error {
				cancel()
				<-ctx.Done()
				return ctx.Err()
			}
			if got := l.run(ctx); got != reviewCanceled {
				t.Fatalf("outcome = %v, want canceled", got)
			}
			if rev.calls != 1 || coder.calls > 1 || pr.reads != wantComments+1 {
				t.Fatalf("reviewer=%d coder=%d reads=%d after cancellation", rev.calls, coder.calls, pr.reads)
			}
			if len(gh.comments) != wantComments || len(gh.labels) != 0 || len(gh.pushes) != 0 || l.escalation != "" {
				t.Fatalf("comments=%q labels=%v pushes=%v escalation=%q", gh.comments, gh.labels, gh.pushes, l.escalation)
			}
		})
	}
}

// TestReviewLoopRevalidatesPRAfterQuotaPause checks that an external head
// change escalates to a human while merged and closed PRs stop silently, for
// both an interrupted review and an interrupted fix, without repeating the
// interrupted call.
func TestReviewLoopRevalidatesPRAfterQuotaPause(t *testing.T) {
	cases := []struct {
		name     string
		snap     github.PRSnapshot
		want     reviewOutcome
		escalate bool
	}{
		{"head changed", draftSnapshot(publishedSHA(5)), reviewEscalated, true},
		{"merged", snap("UNKNOWN", "MERGED", publishedSHA(0)), reviewMerged, false},
		{"closed", snap("UNKNOWN", "CLOSED", publishedSHA(0)), reviewClosed, false},
	}
	for _, step := range []string{"review", "fix"} {
		for _, tc := range cases {
			t.Run(step+"/"+tc.name, func(t *testing.T) {
				rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}
				coder := &fakeCoder{err: quotaErr(time.Time{})}
				before := 1 // the round 1 review comment precedes the fix
				if step == "review" {
					rev = &fakeReviewer{results: []*runner.ReviewResult{nil}, errs: []error{reviewQuota()}}
					before = 0
				}
				gh := &fakeGH{}
				l := newTestLoop(t, 3, rev, coder, gh)
				snap := tc.snap
				enablePause(l, &pausedPR{snap: func(read int) (github.PRSnapshot, error) {
					if read <= before+1 {
						return draftSnapshot(publishedSHA(0)), nil
					}
					return snap, nil
				}})

				if got := l.run(context.Background()); got != tc.want {
					t.Fatalf("outcome = %v, want %v", got, tc.want)
				}
				if rev.calls != 1 || coder.calls > 1 || len(gh.pushes) != 0 || gh.readies != 0 {
					t.Fatalf("reviewer=%d coder=%d pushes=%v readies=%d; interrupted call repeated",
						rev.calls, coder.calls, gh.pushes, gh.readies)
				}
				if !tc.escalate {
					if len(gh.comments) != before || len(gh.labels) != 0 || l.escalation != "" {
						t.Fatalf("comments=%q labels=%v escalation=%q; want no writes", gh.comments, gh.labels, l.escalation)
					}
					return
				}
				if l.escalation != pauseHeadMoved || len(gh.labels) != 1 || gh.labels[0] != automationStoppedLabel {
					t.Fatalf("escalation=%q labels=%v", l.escalation, gh.labels)
				}
				if len(gh.comments) != before+1 || !strings.Contains(gh.comments[before], "paused for a provider usage limit") {
					t.Fatalf("comments = %q", gh.comments)
				}
				if l.handedOff() {
					t.Error("a head change was reported as a normal handoff")
				}
			})
		}
	}
}

// TestReviewLoopRetriesFailedRevalidation checks that a failed PR read after
// the pause is retried instead of escalating or abandoning the round.
func TestReviewLoopRetriesFailedRevalidation(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{nil, approve()}, errs: []error{reviewQuota()}}
	gh := &fakeGH{}
	l := newTestLoop(t, 3, rev, successCoder(), gh)
	pr := &pausedPR{snap: func(read int) (github.PRSnapshot, error) {
		if read == 2 {
			return github.PRSnapshot{}, errors.New("gh down")
		}
		return draftSnapshot(publishedSHA(0)), nil
	}}
	enablePause(l, pr)
	if got := l.run(context.Background()); got != reviewApproved {
		t.Fatalf("outcome = %v, want approved", got)
	}
	if pr.reads != 5 || rev.calls != 2 || len(gh.comments) != 1 || len(gh.labels) != 0 {
		t.Fatalf("reads=%d reviewer=%d comments=%q labels=%v", pr.reads, rev.calls, gh.comments, gh.labels)
	}
}

func TestReviewLoopStopsWhenHeldDuringQuotaPause(t *testing.T) {
	rev := &fakeReviewer{errs: []error{reviewQuota()}}
	gh := &fakeGH{}
	l := newTestLoop(t, 3, rev, successCoder(), gh)
	enablePause(l, &pausedPR{snap: func(read int) (github.PRSnapshot, error) {
		s := draftSnapshot(publishedSHA(0))
		if read > 1 {
			s.Labels = []string{needsHumanReviewLabel}
		}
		return s, nil
	}})
	if got := l.run(context.Background()); got != reviewEscalated {
		t.Fatalf("outcome = %v, want escalation without writes", got)
	}
	if rev.calls != 1 || len(gh.comments)+len(gh.labels)+len(gh.pushes)+gh.readies != 0 {
		t.Fatalf("reviewer=%d comments=%v labels=%v pushes=%v ready=%d", rev.calls, gh.comments, gh.labels, gh.pushes, gh.readies)
	}
}

// resetClock is a runner.Clock whose time moves only through advance. Its
// timers fire once the clock has been advanced (also timers created after
// that), so a wait for the reset ends deterministically.
type resetClock struct {
	mu      sync.Mutex
	now     time.Time
	fired   bool
	pending []chan time.Time
}

func (c *resetClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// advance moves the clock to t and fires every pending and future timer.
func (c *resetClock) advance(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
	c.fired = true
	for _, ch := range c.pending {
		ch <- t
	}
	c.pending = nil
}

func (c *resetClock) NewTimer(time.Duration) runner.Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	if c.fired {
		ch <- c.now
	} else {
		c.pending = append(c.pending, ch)
	}
	return chanTimer(ch)
}

type chanTimer chan time.Time

func (t chanTimer) C() <-chan time.Time { return t }
func (chanTimer) Stop() bool            { return true }

// TestReviewLoopResumesThroughSharedPause runs the loop with the real gate
// and coordinator: the reviewer's quota failure pauses the provider, the loop
// waits for the reset, and the repeated review is the recovery probe that
// lifts the pause.
func TestReviewLoopResumesThroughSharedPause(t *testing.T) {
	clock := &resetClock{now: time.Date(2026, 12, 16, 21, 37, 0, 0, time.UTC)}
	pc := runner.NewPauseCoordinator(runner.PauseOptions{Clock: clock, Logger: discardLogger()})
	gate := newProviderGate(pc, clock, false, "claude", discardLogger())
	reset := clock.Now().Add(time.Hour)
	rev := &fakeReviewer{
		results: []*runner.ReviewResult{nil, approve()},
		errs:    []error{quotaErr(reset)},
	}
	gh := &fakeGH{}
	l := newTestLoop(t, 2, nil, successCoder(), gh)
	l.reviewerCfg = &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: "claude"}, MaxRounds: 2}
	l.newReviewer = func(int) runner.Reviewer { return gatedReviewer{gate: gate, inner: rev, provider: "claude"} }
	enablePause(l, openDraftAt(publishedSHA(0)))
	l.waitProvider = gate.waitAvailable

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan reviewOutcome, 1)
	go func() { done <- l.run(ctx) }()

	// The quota failure pauses the provider until the reported reset; the
	// loop waits without retrying until the controlled clock reaches it.
	waitFor(t, "provider pause", func() bool { return pc.Status("claude").Paused })
	select {
	case got := <-done:
		t.Fatalf("loop finished during the pause with %v", got)
	case <-time.After(20 * time.Millisecond):
	}
	clock.advance(reset)

	if got := <-done; got != reviewApproved {
		t.Fatalf("outcome = %v, want approved", got)
	}
	if rev.calls != 2 || len(gh.comments) != 1 || !strings.Contains(gh.comments[0], "round 1/2") {
		t.Fatalf("reviewer=%d comments=%q", rev.calls, gh.comments)
	}
	if pc.Status("claude").Paused {
		t.Error("successful resumed review did not lift the pause")
	}
}

// TestReviewWorkResult checks how issueWorker.run maps every review outcome:
// only an approval continues to the merge wait, and each pause outcome has
// an explicit worker result.
func TestReviewWorkResult(t *testing.T) {
	cases := []struct {
		name       string
		outcome    reviewOutcome
		escalation escalationReason
		want       Result
		done       bool
	}{
		{"approved", reviewApproved, "", 0, false},
		{"merged during pause", reviewMerged, "", ResultMerged, true},
		{"closed during pause", reviewClosed, "", ResultFailed, true},
		{"paused without waiting", reviewPaused, "", ResultEscalated, true},
		{"rounds exhausted", reviewEscalated, roundsExhausted, ResultHandoff, true},
		{"technical escalation", reviewEscalated, pauseHeadMoved, ResultEscalated, true},
		{"canceled", reviewCanceled, "", ResultCanceled, true},
		{"unknown", reviewOutcome(99), "", ResultFailed, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := &reviewLoop{escalation: tc.escalation}
			got, done := reviewWorkResult(l, tc.outcome, "https://github.com/o/r/pull/1", discardLogger())
			if done != tc.done || (done && got != tc.want) {
				t.Fatalf("reviewWorkResult(%v) = %v, %v; want %v, %v", tc.outcome, got, done, tc.want, tc.done)
			}
		})
	}
}
