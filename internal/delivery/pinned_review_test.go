package delivery

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"dumb-factory/internal/config"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/testcmd"
)

func prepareSimulatedReview(ctx context.Context, a reviewAssignment, provider, transport string) (preparedReview, error) {
	if transport != "headless" || provider == runner.ProviderAntigravity {
		return a.prepare(ctx, provider, transport)
	}
	prompt, err := buildReviewPrompt(discardLogger(), a.repoRoot, a.skill, a.issue, a.prURL, a.branch, a.round, a.maxRounds)
	return preparedReview{prompt: prompt}, err
}

func pinnedReviewFixture(t *testing.T) reviewAssignment {
	t.Helper()
	requireProcessTier(t)
	dir := t.TempDir()
	reviewFixture(t, dir)
	a := acpFixture(t, dir)
	a.branch = "feat/issue-7-x"
	reviewGit(t, dir, "branch", "-m", a.branch)
	a.repoRoot = t.TempDir()
	a.skill = config.SkillRef{Name: config.SkillReviewPR, Path: "custom-review.md"}
	a.issue.Body = "Review behavior against openspec/changes/example/design.md."
	writeFixture(t, a.repoRoot, a.skill.Path, "CUSTOM REVIEW SKILL\nInspect related code.")
	return a
}

func pinnedReviewLoop(t *testing.T, a reviewAssignment, provider string, reviewer *fakeReviewer, gh *fakeGH) *reviewLoop {
	t.Helper()
	l := newTestLoop(t, 2, reviewer, successCoder(), gh)
	l.prepareReview = nil
	l.workDir, l.branch = a.workDir, a.branch
	l.reviewerCfg.Provider = provider
	return l
}

func TestHeadlessReviewUsesPinnedInventory(t *testing.T) {
	a := pinnedReviewFixture(t)
	dir := a.workDir
	mergeBase := gitFixture(t, dir, "rev-parse", reviewBaseRef)
	base := gitFixture(t, dir, "commit-tree", mergeBase+"^{tree}", "-p", mergeBase, "-m", "unrelated base commit")
	reviewGit(t, dir, "update-ref", reviewBaseRef, base)
	reviewGit(t, dir, "rm", "sample.txt")
	reviewGit(t, dir, "mv", "private.md", "renamed [literal].md")
	oddPath := "file '$cash' `literal`.txt"
	writeFixture(t, dir, oddPath, "file body outside the inventory\n")
	reviewGit(t, dir, "add", "--", oddPath)
	reviewGit(t, dir, "commit", "-qm", "rename and delete")
	a.head = gitFixture(t, dir, "rev-parse", "HEAD")

	for _, provider := range []string{runner.ProviderClaude, runner.ProviderCodex} {
		t.Run(provider, func(t *testing.T) {
			reviewGit(t, dir, "update-ref", reviewBaseRef, base)
			ctx := context.Background()
			p, err := a.prepare(ctx, provider, "headless")
			if err != nil {
				t.Fatal(err)
			}
			diff := "git diff --no-color --no-ext-diff --no-textconv --no-relative --ignore-submodules=none --find-renames=50% " + mergeBase + " " + a.head + " --"
			for _, want := range []string{
				"CUSTOM REVIEW SKILL", "Inspect related code.", a.issue.Body, a.prURL, "2/3",
				"Commits ahead of the local base: 2", "Checkout status at collection: clean",
				"R100 \"private.md\" \"renamed [literal].md\"", "D \"sample.txt\"", "A " + strconv.QuoteToASCII(oddPath),
				"git log --oneline " + base + ".." + a.head + " --", diff, ":(top,literal)",
				"read all parts of the diff and requirements",
			} {
				if !strings.Contains(p.prompt, want) {
					t.Errorf("prompt is missing %q", want)
				}
			}
			for _, unwanted := range []string{"file body outside the inventory", "project rules", "design evidence", "inventory is incomplete", "origin/main...HEAD"} {
				if strings.Contains(p.prompt, unwanted) {
					t.Errorf("prompt unexpectedly includes %q", unwanted)
				}
			}
			reviewGit(t, dir, "update-ref", reviewBaseRef, a.head)
			patch := gitFixture(t, dir, strings.Fields(strings.TrimPrefix(diff, "git "))...)
			for _, want := range []string{"-original", "rename from private.md", "+file body outside the inventory"} {
				if !strings.Contains(patch, want) {
					t.Errorf("pinned diff lost %q after the base moved", want)
				}
			}
			reviewer := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
			if _, err := p.run(ctx, a, reviewRoutes{headless: func(config.AgentConfig, int) runner.Reviewer { return reviewer }}); err != nil {
				t.Fatal(err)
			}
			if len(reviewer.prompts) != 1 || reviewer.prompts[0] != p.prompt {
				t.Fatal("reviewer did not receive the pinned prompt")
			}
		})
	}
}

func TestHeadlessReviewIncompleteInventoryRequiresFullListing(t *testing.T) {
	a := pinnedReviewFixture(t)
	for n := 0; n < maxReviewPaths+10; n++ {
		writeFixture(t, a.workDir, fmt.Sprintf("change-%03d.txt", n), "example\n")
	}
	reviewGit(t, a.workDir, "add", ".")
	reviewGit(t, a.workDir, "commit", "-qm", "large inventory")
	a.head = gitFixture(t, a.workDir, "rev-parse", "HEAD")
	base := gitFixture(t, a.workDir, "rev-parse", reviewBaseRef)
	for _, provider := range []string{runner.ProviderClaude, runner.ProviderCodex} {
		t.Run(provider, func(t *testing.T) {
			p, err := a.prepare(context.Background(), provider, "headless")
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{
				"The changed path inventory is incomplete.",
				"git diff --name-status -z --no-color --no-ext-diff --no-textconv --no-relative --ignore-submodules=none --find-renames=50% " + base + " " + a.head + " --",
				"A \"change-000.txt\"", "Read the full diff", "report the gap and do not approve",
			} {
				if !strings.Contains(p.prompt, want) {
					t.Errorf("prompt is missing %q", want)
				}
			}
			if len(p.prompt) > maxReviewPathBytes+2048 || strings.Contains(p.prompt, "change-064.txt") {
				t.Fatal("prompt exceeds change inventory limits")
			}
		})
	}
}

func TestHeadlessReviewRejectsMismatchedCheckout(t *testing.T) {
	for _, provider := range []string{runner.ProviderClaude, runner.ProviderCodex} {
		t.Run(provider, func(t *testing.T) {
			a := pinnedReviewFixture(t)
			ctx := context.Background()
			p, err := a.prepare(ctx, provider, "headless")
			if err != nil {
				t.Fatal(err)
			}
			reviewCommit(t, a.workDir, "moved")
			if _, err := p.run(ctx, a, reviewRoutes{headless: func(config.AgentConfig, int) runner.Reviewer {
				t.Fatal("reviewer started despite a mismatched checkout")
				return nil
			}}); !runner.IsNotStarted(err) || !strings.Contains(err.Error(), "assigned head") {
				t.Fatalf("dispatch accepted the moved head: %v", err)
			}
			gh := &fakeGH{initialHead: a.head}
			reviewer := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
			l := pinnedReviewLoop(t, a, provider, reviewer, gh)
			if got := l.run(ctx); got != reviewEscalated || l.escalation != promptFailed || reviewer.calls != 0 || gh.readies != 0 {
				t.Fatalf("outcome = %v, escalation = %q, reviewer calls = %d, Ready calls = %d", got, l.escalation, reviewer.calls, gh.readies)
			}
		})
	}
}

func TestHeadlessReviewLoopDispatchesPinnedInventory(t *testing.T) {
	for _, provider := range []string{runner.ProviderClaude, runner.ProviderCodex} {
		t.Run(provider, func(t *testing.T) {
			a := pinnedReviewFixture(t)
			gh := &fakeGH{initialHead: a.head}
			reviewer := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
			l := pinnedReviewLoop(t, a, provider, reviewer, gh)
			if got := l.run(context.Background()); got != reviewApproved || reviewer.calls != 1 || gh.readies != 1 {
				t.Fatalf("outcome = %v, reviewer calls = %d, Ready calls = %d", got, reviewer.calls, gh.readies)
			}
			base := gitFixture(t, a.workDir, "rev-parse", reviewBaseRef)
			for _, want := range []string{"Host-verified review inventory", "M \"sample.txt\"", base + " " + a.head + " --"} {
				if !strings.Contains(reviewer.prompts[0], want) {
					t.Errorf("review prompt is missing %q", want)
				}
			}
		})
	}
}

func TestHeadlessReviewLoopCanceledDuringDispatchCheck(t *testing.T) {
	a := pinnedReviewFixture(t)
	gh := &fakeGH{initialHead: a.head}
	reviewer := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
	l := pinnedReviewLoop(t, a, runner.ProviderClaude, reviewer, gh)
	var outcome reviewOutcome
	cancelDuringPinnedReviewDispatch(t, func(ctx context.Context) { outcome = l.run(ctx) })
	if outcome != reviewCanceled || l.escalation != "" || reviewer.calls != 0 || gh.readies != 0 || len(gh.comments) != 0 || len(gh.labels) != 0 {
		t.Fatalf("outcome = %v, escalation = %q, reviewer calls = %d, Ready calls = %d, comments = %v, labels = %v",
			outcome, l.escalation, reviewer.calls, gh.readies, gh.comments, gh.labels)
	}
}

func TestHeadlessReviewResumeCanceledDuringDispatchCheck(t *testing.T) {
	f := newResumeStepFixture(t)
	f.in.Decision = f.reviewDecision(f.head)
	f.reviewer.results = []*runner.ReviewResult{approve()}
	var res ResumeStepResult
	cancelDuringPinnedReviewDispatch(t, func(ctx context.Context) { res = f.run(ctx) })
	wantOutcome(t, res, ResumeStepCanceled, ResumeStepStopRequested)
	if !errors.Is(res.Err, context.Canceled) || !runner.IsNotStarted(res.Err) || res.writersMayRun || res.Retained != nil || f.reviewer.calls != 0 || len(f.cp.done) != 0 {
		t.Fatalf("canceled dispatch returned %+v with error %v and %d reviewer calls", res, res.Err, f.reviewer.calls)
	}
	f.assertGone(f.wtPath())
	wantOutcome(t, f.run(context.Background()), ResumeStepDone, "")
	if f.reviewer.calls != 1 {
		t.Fatalf("reviewer calls after retry = %d, want 1", f.reviewer.calls)
	}
	f.assertGone(f.wtPath())
}

func cancelDuringPinnedReviewDispatch(t *testing.T, run func(context.Context)) {
	t.Helper()
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	testcmd.Install(t, filepath.Join(bin, "git"), "hold-pinned-review-dispatch", gitPath)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		run(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()
	testcmd.AwaitFile(t, filepath.Join(bin, "holding"))
}

func TestHeadlessReviewRejectsUnresolvedInventory(t *testing.T) {
	for _, scenario := range []string{"dirty checkout", "missing base", "multiple merge bases"} {
		t.Run(scenario, func(t *testing.T) {
			a := pinnedReviewFixture(t)
			dir := a.workDir
			switch scenario {
			case "dirty checkout":
				writeFixture(t, dir, "private-untracked.txt", "outside assigned commit")
				reviewGit(t, dir, "config", "status.showUntrackedFiles", "no")
			case "missing base":
				reviewGit(t, dir, "update-ref", "-d", reviewBaseRef)
			case "multiple merge bases":
				ancestor := gitFixture(t, dir, "rev-parse", reviewBaseRef)
				tree := ancestor + "^{tree}"
				other := gitFixture(t, dir, "commit-tree", tree, "-p", ancestor, "-m", "independent")
				base := gitFixture(t, dir, "commit-tree", tree, "-p", a.head, "-p", other, "-m", "base merge")
				a.head = gitFixture(t, dir, "commit-tree", tree, "-p", other, "-p", a.head, "-m", "head merge")
				reviewGit(t, dir, "reset", "--hard", a.head)
				reviewGit(t, dir, "update-ref", reviewBaseRef, base)
			}
			p, err := a.prepare(context.Background(), runner.ProviderClaude, "headless")
			if err == nil || p.prompt != "" || strings.Contains(err.Error(), "private-untracked.txt") {
				t.Fatalf("unverifiable review inventory returned prompt or exposed a path: %v", err)
			}
		})
	}
}

func TestReviewPathsQuoteAndBoundGitOutput(t *testing.T) {
	name := ":(glob)**\n\"\t\xff"
	raw := "R100\x00--flag\x00" + name + "\x00"
	paths, incomplete, err := reviewPaths(raw, false)
	if err != nil || incomplete || len(paths) != 1 || paths[0].Path != `"--flag"` || paths[0].Destination != `":(glob)**\n\"\t\xff"` {
		t.Fatalf("unexpected path inventory %+v, incomplete %t, error %v", paths, incomplete, err)
	}
	for _, largePath := range []string{strings.Repeat("x", maxReviewPathBytes), strings.Repeat("\xff", maxReviewPathBytes/2)} {
		var output reviewPathOutput
		if _, err := output.Write([]byte(raw + "A\x00" + largePath + "\x00")); err != nil {
			t.Fatal(err)
		}
		paths, incomplete, err := reviewPaths(output.data.String(), output.overflow)
		if err != nil || !incomplete || len(paths) != 1 || paths[0].Destination != strconv.QuoteToASCII(name) {
			t.Fatalf("invalid bounded inventory %+v, incomplete %t, error %v", paths, incomplete, err)
		}
	}
	if _, _, err := reviewPaths(raw+"R100\x00missing-destination\x00", false); err == nil {
		t.Fatal("accepted a truncated rename in a complete listing")
	}
}
