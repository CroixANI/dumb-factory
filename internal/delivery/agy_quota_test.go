package delivery

import (
	"context"
	_ "embed"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/testcmd"
)

//go:embed testdata/agy-quota.stderr
var agyQuotaStderr string

//go:embed testdata/agy-quota.jsonl
var agyQuotaStdout string

func TestHeadlessAgyQuotaPausesReviewWithoutEscalation(t *testing.T) {
	requireProcessTier(t)
	for _, once := range []bool{false, true} {
		name := "continuous"
		if once {
			name = "once"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			binary := testcmd.Install(t, filepath.Join(dir, "agy"), "agy-quota-reviewer")
			start := time.Now()
			clock := &firingClock{now: start}
			events := &pauseEvents{}
			var pauses *runner.PauseCoordinator
			if !once {
				pauses = runner.NewPauseCoordinator(runner.PauseOptions{Clock: clock, Logger: discardLogger(), Observer: events.observe})
			}
			gate := newProviderGate(pauses, clock, once, "claude", discardLogger())

			gh := &fakeGH{}
			l := newTestLoop(t, 3, nil, successCoder(), gh)
			l.reviewerCfg.Provider = "antigravity"
			l.prepareReview = func(context.Context, reviewAssignment, string, string) (preparedReview, error) {
				return preparedReview{prompt: "review"}, nil
			}
			l.newReviewer = func(config.AgentConfig, int) runner.Reviewer {
				return gate.gateReviewer(&runner.SubprocessReviewer{Provider: "antigravity", Binary: binary, SuppressStderr: true})
			}
			if !once {
				enablePause(l, openDraftAt(publishedSHA(0)))
				l.waitProvider = gate.waitAvailable
			}

			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			outcome := make(chan reviewOutcome, 1)
			go func() { outcome <- l.run(ctx) }()

			want, calls, comments := reviewPaused, 1, 0
			if !once {
				want, calls, comments = reviewApproved, 2, 1
				waitFor(t, "sleeping review", func() bool { return clock.timerCount() == 1 })
				paused := pauses.Status("antigravity")
				wait := 38*time.Minute + 11*time.Second
				if paused.ResetAt.Before(start.Add(wait)) || paused.ResetAt.After(time.Now().Add(wait)) || !paused.NextAttempt.Equal(paused.ResetAt) {
					t.Fatalf("pause = %+v, want the reported reset", paused)
				}
				clock.advance(paused.NextAttempt)
			}
			if got := <-outcome; got != want {
				t.Fatalf("outcome = %v, want %v", got, want)
			}
			if got := strings.Count(testcmd.Read(filepath.Join(dir, "calls")), "\n"); got != calls {
				t.Fatalf("reviewer calls = %d, want %d", got, calls)
			}
			if len(gh.labels) != 0 || l.escalation != "" || len(gh.comments) != comments {
				t.Fatalf("labels=%v escalation=%q comments=%q", gh.labels, l.escalation, gh.comments)
			}
			if once {
				if got := gate.ExhaustedProviders(); len(got) != 1 || !strings.HasPrefix(got[0], "antigravity@") || strings.HasSuffix(got[0], "unknown") {
					t.Fatalf("exhausted providers = %v", got)
				}
				return
			}
			if !strings.Contains(gh.comments[0], "round 1/3") {
				t.Fatalf("comment = %q, want round 1/3", gh.comments[0])
			}
			if got := events.kinds(); got != "paused,probe,recovered" {
				t.Fatalf("events = %q", got)
			}
		})
	}
}
