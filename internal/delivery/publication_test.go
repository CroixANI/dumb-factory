package delivery

import (
	"context"
	"errors"
	"strings"
	"testing"

	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

// TestPublishSuppliedPR covers the part of publish that never reaches the
// host's PR creation: the supplied PR is tracked before its first gate and
// inherits the repair spent on it. The created-PR path runs the real runner
// and is covered by TestPublicationMatrix.
func TestPublishSuppliedPR(t *testing.T) {
	supplied := &github.PRInfo{URL: testPRURL, Number: 9, IsDraft: true}
	checkout := git.VerifiedCheckout{Branch: "feat/issue-7-x", HeadSHA: publishedSHA(0)}

	for _, conflict := range []bool{false, true} {
		e := newRepairEnv(publishedSHA(0))
		e.draft = true
		if conflict {
			e.conflicts[publishedSHA(0)] = true
		}
		registry, r := newPRRegistry(), e.repairer("")
		pub := publish(context.Background(), publishRequest{registry: registry, checkout: checkout, supplied: supplied, draft: true}, r)
		wantHead, wantRepairs := publishedSHA(0), 0
		if conflict {
			wantHead, wantRepairs = publishedSHA(1), 1
		}
		if pub.err != nil || pub.gateStopped() || !pub.supplied || pub.url != testPRURL || pub.watched != testPRURL || pub.head != wantHead {
			t.Fatalf("conflict=%v: publication = %+v", conflict, pub)
		}
		if !r.draft || r.prURL != testPRURL || r.repairs != wantRepairs || len(e.pushes) != wantRepairs {
			t.Fatalf("conflict=%v: draft %v pr %q repairs %d pushes %v", conflict, r.draft, r.prURL, r.repairs, e.pushes)
		}
		// The registry entry carries the budget and the factory head forward.
		registry.release(testPRURL)
		state := registry.acquire(testPRURL)
		if state == nil || state.repairs != wantRepairs || !state.isExpectedHead(wantHead) {
			t.Fatalf("conflict=%v: registry state = %+v, want %d repairs at %s", conflict, state, wantRepairs, wantHead)
		}
	}

	t.Run("watched elsewhere", func(t *testing.T) {
		e := newRepairEnv(publishedSHA(0), publishedSHA(0))
		registry := newPRRegistry()
		registry.acquire(testPRURL)
		pub := publish(context.Background(), publishRequest{registry: registry, checkout: checkout, supplied: supplied}, e.repairer(""))
		if !errors.Is(pub.err, errPRWatched) || pub.watched != "" || pub.url != testPRURL || len(e.actions) != 0 {
			t.Fatalf("publication = %+v actions %v; want no gate for a PR another owner watches", pub, e.actions)
		}
	})

	t.Run("unresolved conflict", func(t *testing.T) {
		e := newRepairEnv(publishedSHA(0), publishedSHA(0))
		e.coderStatus = "failed"
		e.draft = true
		r := e.repairer("")
		pub := publish(context.Background(), publishRequest{registry: newPRRegistry(), checkout: checkout, supplied: supplied}, r)
		if pub.err != nil || pub.gate != gateFailed || pub.watched != testPRURL || r.failure == "" {
			t.Fatalf("publication = %+v failure %q; the tracked PR must still be released by its owner", pub, r.failure)
		}
	})
}

// TestScenarioPublishOptions pins the parameters that distinguish the two
// scenarios: only an Issue PR closes its issue and takes the issue's milestone.
func TestScenarioPublishOptions(t *testing.T) {
	coder := &runner.SubprocessCoder{Provider: "claude", Model: "m", Effort: "high"}
	resp := &runner.CoderResult{PRTitle: strPtr("Coder title"), PRBody: strPtr("Coder body"), Summary: "sum"}

	issue := &github.Issue{Number: 7, Title: "[Task]: Do X", Milestone: &github.Milestone{Title: " release/1.0.0 "}}
	opts := issuePROptions(issue, resp, coder)
	if opts.IssueNumber != 7 || opts.IssueTitle != "[Task]: Do X" || opts.Milestone != "release/1.0.0" ||
		opts.Title != "Coder title" || opts.Body != "Coder body" || opts.Summary != "sum" ||
		opts.CoderProvider != "claude" || opts.CoderModel != "m" || opts.CoderEffort != "high" || opts.Draft {
		t.Fatalf("issue options = %+v", opts)
	}
	if body := runner.EnsurePRBody(opts.Body, opts.Summary, opts.IssueNumber); !strings.Contains(body, "Closes #7") {
		t.Fatalf("issue PR body %q lacks the closing keyword", body)
	}

	ms := github.MilestoneInfo{Number: 5, Title: "release/1.0.0"}
	opts = archivePROptions(ms, resp, coder)
	if opts.IssueNumber != 0 || opts.Milestone != "release/1.0.0" || opts.IssueTitle != "spec: archive OpenSpec changes for release/1.0.0" ||
		opts.Title != "Coder title" || opts.CoderProvider != "claude" || opts.Draft {
		t.Fatalf("archive options = %+v", opts)
	}
	if body := runner.EnsurePRBody(opts.Body, opts.Summary, opts.IssueNumber); strings.Contains(body, "Closes") {
		t.Fatalf("archive PR body %q has a closing keyword", body)
	}
	if got := runner.EnsurePRTitle("", opts.IssueTitle, opts.IssueNumber); got != opts.IssueTitle {
		t.Fatalf("archive fallback title = %q", got)
	}
}
