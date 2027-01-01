package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

func linkedHistory(w *commentWorld) func(context.Context, string, int, string) (github.PRHistory, error) {
	return func(ctx context.Context, repo string, number int, head string) (github.PRHistory, error) {
		h, err := w.history(ctx, repo, number, head)
		for i := range h.Comments {
			h.Comments[i].URL = fmt.Sprintf("%s#issuecomment-%d", testPRURL, 1000+i)
		}
		return h, err
	}
}

func twoChangesInOneFile() *runner.ReviewResult {
	cost, input := 0.25, int64(100)
	return &runner.ReviewResult{
		Metrics: runner.Metrics{CostUSD: &cost, InputTokens: &input},
		Verdict: runner.VerdictRequestChanges,
		Summary: "secret summary text",
		Comments: []runner.ReviewComment{
			{File: "internal/app/main.go", Line: 3, Severity: "major", Comment: "private finding one"},
			{File: "./internal/app/main.go", Line: 9, Severity: "Minor", Comment: "private finding two"},
		},
	}
}

type tracedTestReviewer struct{ inner runner.Reviewer }

func (r tracedTestReviewer) Review(ctx context.Context, prompt, dir string) (*runner.ReviewResult, error) {
	return tracedReviewerRun(ctx, r.inner, "codex", prompt, dir)
}

type tracedTestCoder struct{ inner runner.Coder }

func (c tracedTestCoder) Run(ctx context.Context, prompt, dir string) (*runner.CoderResult, error) {
	return tracedCoderRun(ctx, c.inner, roleFix, "claude", prompt, dir)
}

func tracedReview(t *testing.T, rl *recordedLoop, want reviewOutcome) (store.RunSummary, *runTrace) {
	t.Helper()
	newReviewer, newCoder := rl.newReviewer, rl.newCoder
	rl.newReviewer = func(agent config.AgentConfig, round int) runner.Reviewer {
		return tracedTestReviewer{newReviewer(agent, round)}
	}
	rl.newCoder = func(round int) runner.Coder { return tracedTestCoder{newCoder(round)} }
	clock, _ := steppedClock()
	env := startTeleEnv(t, 1, clock)
	tr := env.tele.beginIssue(1, &github.Issue{Number: 7})
	tr.published(testPRURL, rl.branch)
	if got := rl.run(withTrace(context.Background(), tr)); got != want {
		t.Fatalf("outcome = %v, want %v", got, want)
	}
	return runForIssue(t, env.runs(), 7), tr
}

func TestReviewRoundsLinkTheFixToTheNextReviewedHead(t *testing.T) {
	requireProcessTier(t)
	rev := &fakeReviewer{results: []*runner.ReviewResult{twoChangesInOneFile(), approve()}}
	rl, w := newMarkedLoop(t, 3, rev, successCoder())
	rl.checkpoint.reads.history = linkedHistory(w)

	r, _ := tracedReview(t, rl, reviewApproved)
	if len(r.ReviewRounds) != 2 {
		t.Fatalf("review rounds = %+v", r.ReviewRounds)
	}
	first, second := r.ReviewRounds[0], r.ReviewRounds[1]
	if first.Round != 1 || first.HeadSHA != publishedSHA(0) || first.Outcome != store.ReviewRoundChangesRequested ||
		first.Verdict != store.ReviewVerdictRequestChanges || first.Provider != "codex" || first.Model != "m1" || first.MaxRounds != 3 {
		t.Errorf("first round = %+v", first)
	}
	if first.Findings != 2 || first.Files != 1 || first.Severities != (store.ReviewSeverities{Major: 1, Minor: 1}) {
		t.Errorf("first round totals: findings %d files %d severities %+v", first.Findings, first.Files, first.Severities)
	}
	if first.FixSHA != publishedSHA(1) || first.FixSHA != second.HeadSHA || first.FixURL != testPRURL+"/commits/"+publishedSHA(1) {
		t.Errorf("fix link = %q %q, next head %q", first.FixSHA, first.FixURL, second.HeadSHA)
	}
	if second.Round != 2 || second.Outcome != store.ReviewRoundApproved || second.FixSHA != "" || second.FixURL != "" {
		t.Errorf("second round = %+v", second)
	}
	if !strings.HasPrefix(first.ReviewURL, testPRURL+"#issuecomment-") || !strings.HasPrefix(second.ReviewURL, testPRURL+"#issuecomment-") ||
		first.ReviewURL == second.ReviewURL {
		t.Errorf("review links = %q, %q", first.ReviewURL, second.ReviewURL)
	}
	if first.Review.Executions != 1 || first.Fix.Executions != 1 || second.Review.Executions != 1 || second.Fix.Executions != 0 {
		t.Errorf("executions = review %d fix %d, then review %d fix %d",
			first.Review.Executions, first.Fix.Executions, second.Review.Executions, second.Fix.Executions)
	}
	if first.Review.Measured != 1 || first.Review.CostUSD == nil || *first.Review.CostUSD != 0.25 ||
		first.Review.InputTokens == nil || *first.Review.InputTokens != 100 || second.Review.CostUSD != nil {
		t.Errorf("measured usage = %+v, then %+v", first.Review, second.Review)
	}
	if first.VerdictAt == nil || second.VerdictAt == nil || second.StartedAt.Before(first.StartedAt) {
		t.Errorf("timing = %+v / %+v", first, second)
	}
	data, err := json.Marshal(r.ReviewRounds)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"private finding", "secret summary", "main.go", "looks good", "factory-bot"} {
		if strings.Contains(string(data), private) {
			t.Errorf("round summaries leak %q: %s", private, data)
		}
	}
}

func TestReviewRoundsCountRetriesWithinOneRound(t *testing.T) {
	requireProcessTier(t)
	rev := &fakeReviewer{
		results: []*runner.ReviewResult{nil, requestChanges(), approve()},
		errs:    []error{reviewQuota()},
	}
	rl, _ := newMarkedLoop(t, 3, rev, successCoder())
	rl.waitProvider = func(ctx context.Context, _ string) error { return ctx.Err() }
	rl.retryDelay = time.Millisecond

	r, _ := tracedReview(t, rl, reviewApproved)
	if len(r.ReviewRounds) != 2 {
		t.Fatalf("review rounds = %+v", r.ReviewRounds)
	}
	executions := 0
	for _, rr := range r.ReviewRounds {
		executions += rr.Review.Executions
	}
	if r.ReviewRounds[0].Review.Executions != 2 || r.ReviewRounds[1].Review.Executions != 1 || executions != 3 {
		t.Errorf("review executions = %d and %d", r.ReviewRounds[0].Review.Executions, r.ReviewRounds[1].Review.Executions)
	}
	if r.ReviewRounds[0].Review.Failed != 0 || r.ReviewRounds[0].Outcome != store.ReviewRoundChangesRequested {
		t.Errorf("quota pause counted as a failed round: %+v", r.ReviewRounds[0])
	}
}

func TestReviewRoundsLinkAvailability(t *testing.T) {
	t.Run("comment history without links", func(t *testing.T) {
		requireProcessTier(t)
		rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}
		rl, _ := newMarkedLoop(t, 3, rev, successCoder())
		r, _ := tracedReview(t, rl, reviewApproved)
		if len(r.ReviewRounds) != 2 {
			t.Fatalf("review rounds = %+v", r.ReviewRounds)
		}
		for _, rr := range r.ReviewRounds {
			if rr.ReviewURL != "" {
				t.Errorf("round %d invented a review link %q", rr.Round, rr.ReviewURL)
			}
		}
		if r.ReviewRounds[0].FixURL == "" {
			t.Error("confirmed fix lost its link")
		}
	})
	t.Run("untracked comments", func(t *testing.T) {
		requireProcessTier(t)
		rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}
		rl := newRecordedLoop(t, 3, rev, successCoder(), &fakeGH{})
		r, _ := tracedReview(t, rl, reviewApproved)
		if len(r.ReviewRounds) != 2 || r.ReviewRounds[0].ReviewURL != "" || r.ReviewRounds[0].FixSHA != publishedSHA(1) {
			t.Errorf("review rounds = %+v", r.ReviewRounds)
		}
	})
	t.Run("link from another pull request", func(t *testing.T) {
		rev := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
		rl, w := newMarkedLoop(t, 3, rev, successCoder())
		history := w.history
		rl.checkpoint.reads.history = func(ctx context.Context, repo string, number int, head string) (github.PRHistory, error) {
			h, err := history(ctx, repo, number, head)
			for i := range h.Comments {
				h.Comments[i].URL = "https://github.com/o/r/pull/10#issuecomment-5"
			}
			return h, err
		}
		r, _ := tracedReview(t, rl, reviewApproved)
		if len(r.ReviewRounds) != 1 || r.ReviewRounds[0].ReviewURL != "" {
			t.Errorf("review rounds = %+v", r.ReviewRounds)
		}
	})
}

func TestReviewRoundsDistinguishFailureFromRequestedChanges(t *testing.T) {
	t.Run("reviewer failure", func(t *testing.T) {
		rev := &fakeReviewer{results: []*runner.ReviewResult{nil}, errs: []error{errors.New("reviewer crashed")}}
		rl := newRecordedLoop(t, 3, rev, successCoder(), &fakeGH{})
		r, _ := tracedReview(t, rl, reviewEscalated)
		if len(r.ReviewRounds) != 1 {
			t.Fatalf("review rounds = %+v", r.ReviewRounds)
		}
		rr := r.ReviewRounds[0]
		if rr.Outcome != store.ReviewRoundFailed || rr.Verdict != "" || rr.Escalation != store.ReviewEscalationTechnical ||
			rr.Review.Executions != 1 || rr.Review.Failed != 1 || rr.Findings != 0 {
			t.Errorf("failed round = %+v", rr)
		}
	})
	t.Run("rounds exhausted", func(t *testing.T) {
		requireProcessTier(t)
		rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), requestChanges()}}
		rl := newRecordedLoop(t, 2, rev, successCoder(), &fakeGH{})
		r, _ := tracedReview(t, rl, reviewEscalated)
		if len(r.ReviewRounds) != 2 {
			t.Fatalf("review rounds = %+v", r.ReviewRounds)
		}
		last := r.ReviewRounds[1]
		if last.Outcome != store.ReviewRoundChangesRequested || last.Escalation != store.ReviewEscalationHandoff ||
			last.Review.Failed != 0 || last.Severities.Blocker != 1 {
			t.Errorf("exhausted round = %+v", last)
		}
	})
}

func TestReviewRoundsIgnoreAnotherPullRequestAndFinishedTraces(t *testing.T) {
	clock, _ := steppedClock()
	env := startTeleEnv(t, 1, clock)
	tr := env.tele.beginIssue(1, &github.Issue{Number: 7})
	tr.published(testPRURL, "feat/issue-7-x")
	tr.reviewRound(store.ReviewRound{PRURL: "https://github.com/o/r/pull/10", Round: 1, HeadSHA: publishedSHA(0)})
	tr.reviewRound(store.ReviewRound{PRURL: testPRURL, Round: 1, HeadSHA: publishedSHA(0), Outcome: store.ReviewRoundPending})
	tr.reviewRound(store.ReviewRound{PRURL: testPRURL, Round: 1, HeadSHA: publishedSHA(0), Outcome: store.ReviewRoundPending})
	if len(tr.sum.ReviewRounds) != 1 || tr.sum.ReviewRounds[0].PRURL != testPRURL {
		t.Fatalf("review rounds = %+v", tr.sum.ReviewRounds)
	}
	var nilTrace *runTrace
	nilTrace.reviewRound(store.ReviewRound{Round: 1, HeadSHA: publishedSHA(0)})
}
