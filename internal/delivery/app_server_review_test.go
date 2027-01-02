package delivery

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"dumb-factory/internal/config"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/runner/codex"
	"dumb-factory/internal/store"
)

func prepareAppServerFixture(t *testing.T, a reviewAssignment) (preparedReview, codex.Attempt) {
	t.Helper()
	p, err := a.prepareAppServer(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	agent := config.AgentConfig{Provider: runner.ProviderCodex, Model: " gpt-fixture ", Effort: "high"}
	attempt, err := p.appServerAttempt(agent, filepath.Join(t.TempDir(), "runtime"), filepath.Join(t.TempDir(), "child"), "run-1")
	if err != nil {
		t.Fatal(err)
	}
	return p, attempt
}

func submitReview(review *runner.ReviewResult, calls *[]codex.Attempt, during func()) codexRun {
	return func(_ context.Context, a codex.Attempt, _ string) (codex.Turn, codex.Report, error) {
		*calls = append(*calls, a)
		if during != nil {
			during()
		}
		return codex.Turn{ID: "turn-1", Submission: runner.Submission{Review: review}}, codex.Report{}, nil
	}
}

func suggestionApproval() *runner.ReviewResult {
	return &runner.ReviewResult{Verdict: runner.VerdictApprove, Summary: "complete",
		Comments: []runner.ReviewComment{{File: "sample.txt", Line: 1, Severity: "nit", Comment: "wording"}}}
}

func TestAppServerReviewAssignmentKeepsProcedureAndRevision(t *testing.T) {
	a := pinnedReviewFixture(t)
	p, attempt := prepareAppServerFixture(t, a)
	r := p.appServer
	base := gitFixture(t, a.workDir, "rev-parse", reviewBaseRef)
	if r.base != base || r.mergeBase != base || r.head != a.head || r.dir != a.workDir || r.branch != a.branch || r.repo != "o/r" || r.pr != 42 || r.issue != 266 || r.round != 2 {
		t.Fatalf("verified revision = %+v", *r)
	}
	procedure := strings.Index(p.prompt, "CUSTOM REVIEW SKILL")
	issue := strings.Index(p.prompt, a.issue.Body)
	submission := strings.Index(p.prompt, "## Verdict submission")
	if procedure < 0 || issue < procedure || submission < issue {
		t.Fatal("the submission section does not follow the selected procedure and issue")
	}
	for _, want := range []string{
		"Host-verified review inventory", "M \"sample.txt\"", "Checkout status at collection: clean",
		"overrides any output format", "`submit_review` tool exactly once", "head `" + a.head + "`", "merge base `" + base + "`",
		"Do not return the verdict as text", "Never edit files, stage, commit, push",
	} {
		if !strings.Contains(p.prompt, want) {
			t.Errorf("assignment is missing %q", want)
		}
	}
	want := store.AttemptScope{Repository: "o/r", Issue: 266, Run: "run-1", Role: workerReviewer, Round: 2, Base: base, Head: a.head}
	if attempt.Scope != want || attempt.Dir != a.workDir || attempt.Executable != "codex" || attempt.Settings != (codex.Settings{Model: "gpt-fixture", Effort: "high"}) {
		t.Fatalf("attempt = %+v", attempt)
	}

	if r.procedureDigest != contentDigest("CUSTOM REVIEW SKILL\nInspect related code.") || attempt.SkillDigest != r.procedureDigest {
		t.Fatalf("procedure digest = %q, attempt %q", r.procedureDigest, attempt.SkillDigest)
	}

	a.skill.Path = "missing-review.md"
	if p, err := a.prepareAppServer(context.Background()); err == nil || p.prompt != "" || p.appServer != nil {
		t.Fatalf("missing procedure produced assignment: %v", err)
	}
}

func TestAppServerReviewDigestTracksTheProcedure(t *testing.T) {
	a := pinnedReviewFixture(t)
	first, _ := prepareAppServerFixture(t, a)
	digest := first.appServer.procedureDigest

	issue := *a.issue
	issue.Body = "Review another issue body."
	otherIssue := a
	otherIssue.issue = &issue
	sameProcedure, _ := prepareAppServerFixture(t, otherIssue)
	if sameProcedure.appServer.procedureDigest != digest || sameProcedure.prompt == first.prompt {
		t.Fatalf("issue change moved the digest to %q", sameProcedure.appServer.procedureDigest)
	}

	reviewCommit(t, a.workDir, "moved")
	moved := a
	moved.head = gitFixture(t, a.workDir, "rev-parse", "HEAD")
	movedRevision, _ := prepareAppServerFixture(t, moved)
	if movedRevision.appServer.procedureDigest != digest || movedRevision.appServer.head == first.appServer.head {
		t.Fatalf("revision change moved the digest to %q", movedRevision.appServer.procedureDigest)
	}

	writeFixture(t, a.repoRoot, a.skill.Path, "CUSTOM REVIEW SKILL\nInspect related code and tests.")
	changed, changedAttempt := prepareAppServerFixture(t, moved)
	if changed.appServer.procedureDigest == digest || changedAttempt.SkillDigest != changed.appServer.procedureDigest || changed.appServer.head != movedRevision.appServer.head {
		t.Fatalf("procedure change kept digest %q", changed.appServer.procedureDigest)
	}

	changedAttempt.SkillDigest = digest
	var calls []codex.Attempt
	if _, err := changed.reviewAppServer(context.Background(), changedAttempt, submitReview(suggestionApproval(), &calls, nil)); !runner.IsNotStarted(err) || len(calls) != 0 {
		t.Fatalf("dispatched an attempt for another procedure: %v", err)
	}
}

func TestAppServerReviewTruncatedPathsRequireFullListing(t *testing.T) {
	a := pinnedReviewFixture(t)
	for n := 0; n < maxReviewPaths+10; n++ {
		writeFixture(t, a.workDir, fmt.Sprintf("change-%03d.txt", n), "example\n")
	}
	reviewGit(t, a.workDir, "add", ".")
	reviewGit(t, a.workDir, "commit", "-qm", "large inventory")
	a.head = gitFixture(t, a.workDir, "rev-parse", "HEAD")
	p, _ := prepareAppServerFixture(t, a)
	base := gitFixture(t, a.workDir, "rev-parse", reviewBaseRef)
	for _, want := range []string{
		"The changed path inventory is incomplete.",
		"git diff --name-status -z --no-color --no-ext-diff --no-textconv --no-relative --ignore-submodules=none --find-renames=50% " + base + " " + a.head + " --",
		"Read the full diff", "report the gap and do not approve", "`submit_review` tool exactly once",
	} {
		if !strings.Contains(p.prompt, want) {
			t.Errorf("assignment is missing %q", want)
		}
	}
	if strings.Contains(p.prompt, "change-064.txt") {
		t.Fatal("assignment exceeds the path limit")
	}
}

func TestAppServerReviewRequiresPinnedCleanCheckout(t *testing.T) {
	for _, scenario := range []string{"dirty before preparation", "dirty before dispatch", "moved before dispatch", "dirty during review", "moved during review", "other branch during review", "foreign revision"} {
		t.Run(scenario, func(t *testing.T) {
			a := pinnedReviewFixture(t)
			dirty := func() { writeFixture(t, a.workDir, "untracked.txt", "outside the pinned head") }
			if scenario == "dirty before preparation" {
				dirty()
				if p, err := a.prepareAppServer(context.Background()); err == nil || p.appServer != nil || !strings.Contains(err.Error(), "uncommitted changes") {
					t.Fatalf("prepared a dirty checkout: %v", err)
				}
				return
			}
			p, attempt := prepareAppServerFixture(t, a)
			var during func()
			switch scenario {
			case "dirty before dispatch":
				dirty()
			case "moved before dispatch":
				reviewCommit(t, a.workDir, "moved")
			case "dirty during review":
				during = dirty
			case "moved during review":
				during = func() { reviewCommit(t, a.workDir, "moved") }
			case "other branch during review":
				during = func() { reviewGit(t, a.workDir, "checkout", "-q", "-b", "other") }
			case "foreign revision":
				attempt.Scope.Head = strings.Repeat("c", 40)
			}
			var calls []codex.Attempt
			result, err := p.reviewAppServer(context.Background(), attempt, submitReview(suggestionApproval(), &calls, during))
			wantCalls := 0
			if during != nil {
				wantCalls = 1
			}
			if result != nil || err == nil || runner.IsNotStarted(err) != (wantCalls == 0) || len(calls) != wantCalls {
				t.Fatalf("result = %+v, error = %v, calls = %d", result, err, len(calls))
			}
		})
	}
}

func TestAppServerReviewValidatesVerdict(t *testing.T) {
	a := pinnedReviewFixture(t)
	p, attempt := prepareAppServerFixture(t, a)
	base := gitFixture(t, a.workDir, "rev-parse", reviewBaseRef)
	changes := &runner.ReviewResult{Verdict: runner.VerdictRequestChanges, Summary: "needs tests",
		Comments: []runner.ReviewComment{{File: "sample.txt", Line: 2, Severity: "major", Comment: "add a test"}}}
	for name, review := range map[string]*runner.ReviewResult{"request changes": changes, "approval": suggestionApproval()} {
		t.Run(name, func(t *testing.T) {
			var calls []codex.Attempt
			result, err := p.reviewAppServer(context.Background(), attempt, submitReview(review, &calls, nil))
			if err != nil {
				t.Fatal(err)
			}
			if result.Verdict != review.Verdict || result.BaseSHA != base || len(result.Comments) != 1 || result == review {
				t.Fatalf("result = %+v", result)
			}
			if name == "approval" && result.Comments[0].Severity != runner.SeveritySuggestion {
				t.Fatalf("approval kept severity %q", result.Comments[0].Severity)
			}
			if len(calls) != 1 || calls[0].Scope.Role != workerReviewer || calls[0].Scope.Edit {
				t.Fatalf("attempt calls = %+v", calls)
			}
		})
	}
	comment := func(c runner.ReviewComment) []runner.ReviewComment { return []runner.ReviewComment{c} }
	for name, review := range map[string]*runner.ReviewResult{
		"unknown severity":       {Verdict: runner.VerdictRequestChanges, Summary: "x", Comments: comment(runner.ReviewComment{File: "a", Line: 1, Severity: "blocker", Comment: "y"})},
		"negative line":          {Verdict: runner.VerdictRequestChanges, Summary: "x", Comments: comment(runner.ReviewComment{File: "a", Line: -1, Severity: "major", Comment: "y"})},
		"empty comment":          {Verdict: runner.VerdictRequestChanges, Summary: "x", Comments: comment(runner.ReviewComment{File: "a", Line: 1, Severity: "major", Comment: " "})},
		"blocking approval":      {Verdict: runner.VerdictApprove, Summary: "x", Comments: comment(runner.ReviewComment{File: "a", Line: 1, Severity: "minor", Comment: "y"})},
		"missing comments":       {Verdict: runner.VerdictApprove, Summary: "x"},
		"empty summary":          {Verdict: runner.VerdictApprove, Summary: " ", Comments: []runner.ReviewComment{}},
		"unknown verdict":        {Verdict: "comment", Summary: "x", Comments: []runner.ReviewComment{}},
		"missing review verdict": nil,
	} {
		t.Run(name, func(t *testing.T) {
			var calls []codex.Attempt
			result, err := p.reviewAppServer(context.Background(), attempt, submitReview(review, &calls, nil))
			if result != nil || !errors.Is(err, errAppServerReview) || len(calls) != 1 {
				t.Fatalf("accepted malformed verdict: %+v, %v", result, err)
			}
		})
	}
}

func TestAppServerReviewGrantsNoCoderAuthority(t *testing.T) {
	a := pinnedReviewFixture(t)
	p, attempt := prepareAppServerFixture(t, a)
	tool, err := runner.SubmissionToolForRole(attempt.Scope.Role)
	if err != nil || tool.Name() != "submit_review" || attempt.Scope.Edit {
		t.Fatalf("reviewer attempt tool = %q, edit = %t, error = %v", tool.Name(), attempt.Scope.Edit, err)
	}
	branch := a.branch
	coder := &runner.CoderResult{Status: "success", Branch: &branch, Summary: "edited"}
	for name, submission := range map[string]runner.Submission{
		"coder result":             {Coder: coder},
		"coder result and verdict": {Coder: coder, Review: suggestionApproval()},
	} {
		t.Run(name, func(t *testing.T) {
			run := func(context.Context, codex.Attempt, string) (codex.Turn, codex.Report, error) {
				return codex.Turn{ID: "turn-1", Submission: submission}, codex.Report{}, nil
			}
			if result, err := p.reviewAppServer(context.Background(), attempt, run); result != nil || !errors.Is(err, errAppServerReview) {
				t.Fatalf("accepted a coder submission: %+v, %v", result, err)
			}
		})
	}
	for name, agent := range map[string]config.AgentConfig{
		"other provider":   {Provider: runner.ProviderClaude},
		"missing revision": {Provider: runner.ProviderCodex},
	} {
		t.Run(name, func(t *testing.T) {
			prepared := p
			if name == "missing revision" {
				prepared = preparedReview{prompt: p.prompt, head: p.head}
			}
			if _, err := prepared.appServerAttempt(agent, "/runtime", "/child", "run-1"); !errors.Is(err, errAppServerReview) {
				t.Fatalf("granted review authority: %v", err)
			}
		})
	}
	var calls []codex.Attempt
	if _, err := (preparedReview{prompt: p.prompt}).reviewAppServer(context.Background(), attempt, submitReview(suggestionApproval(), &calls, nil)); !runner.IsNotStarted(err) || len(calls) != 0 {
		t.Fatalf("unverified assignment dispatched: %v", err)
	}
}
