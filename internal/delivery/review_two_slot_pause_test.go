package delivery

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

func TestTwoSlotReviewLoopsDuringFixPause(t *testing.T) {
	humanHead := strings.Repeat("e", 40)
	for _, tc := range []struct {
		name  string
		after func(clock *firingClock, reset time.Time, human *atomic.Value, cancel context.CancelFunc)
		want  reviewOutcome
	}{
		{"reset resumes the same round", func(c *firingClock, reset time.Time, _ *atomic.Value, _ context.CancelFunc) { c.advance(reset) }, reviewApproved},
		{"human push during the pause", func(c *firingClock, reset time.Time, h *atomic.Value, _ context.CancelFunc) {
			h.Store(humanHead)
			c.advance(reset)
		}, reviewEscalated},
		{"shutdown during the pause", func(_ *firingClock, _ time.Time, _ *atomic.Value, cancel context.CancelFunc) { cancel() }, reviewCanceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now().Truncate(time.Second)
			reset := start.Add(time.Hour)
			clock := &firingClock{now: start}
			events := &pauseEvents{}
			pc := runner.NewPauseCoordinator(runner.PauseOptions{Clock: clock, Logger: discardLogger(), Observer: events.observe})
			gate := newProviderGate(pc, clock, false, "claude", discardLogger())

			revA := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}
			ghA := &fakeGH{}
			coderA := &scriptedCoder{step: func(n int, _, _ string) (*runner.CoderResult, error) {
				if n == 1 {
					return nil, quotaErr(reset)
				}
				return fixDone()
			}}
			a := newTestLoop(t, 3, revA, nil, ghA)
			var human atomic.Value
			enablePause(a, &pausedPR{snap: func(int) (github.PRSnapshot, error) {
				if h, _ := human.Load().(string); h != "" {
					return draftSnapshot(h), nil
				}
				return draftSnapshot(ghA.publishedHead()), nil
			}})
			a.newReviewer = func(config.AgentConfig, int) runner.Reviewer {
				return gatedReviewer{gate: gate, inner: revA, provider: "codex"}
			}
			a.newCoder = func(int) runner.Coder {
				return gatedCoder{gate: gate, inner: coderA, provider: "claude", role: roleFix}
			}
			a.waitProvider = gate.waitAvailable

			revB := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}
			ghB := &fakeGH{}
			coderB := successCoder()
			b := newTestLoop(t, 3, revB, nil, ghB)
			b.newReviewer = func(config.AgentConfig, int) runner.Reviewer {
				return gatedReviewer{gate: gate, inner: revB, provider: "codex"}
			}
			b.newCoder = func(int) runner.Coder {
				return gatedCoder{gate: gate, inner: coderB, provider: "codex", role: roleFix}
			}
			b.coderProvider = "codex"
			b.waitProvider = gate.waitAvailable

			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			ctxA, cancelA := context.WithCancel(ctx)
			defer cancelA()
			doneA := make(chan reviewOutcome, 1)
			go func() { doneA <- a.run(ctxA) }()

			waitFor(t, "claude pause", func() bool { return pc.Status("claude").Paused })
			waitFor(t, "slot A asleep", func() bool { return clock.timerCount() == 1 })

			if got := b.run(ctx); got != reviewApproved {
				t.Fatalf("slot B outcome = %v (%s), want approved while claude is paused", got, b.escalation)
			}
			if revB.calls != 2 || coderB.calls != 1 || len(ghB.pushes) != 1 || ghB.readies != 1 || len(ghB.comments) != 2 {
				t.Fatalf("slot B reviews=%d fixes=%d pushes=%v readies=%d comments=%d", revB.calls, coderB.calls, ghB.pushes, ghB.readies, len(ghB.comments))
			}
			select {
			case got := <-doneA:
				t.Fatalf("slot A finished with %v during the pause", got)
			default:
			}
			if !pc.Status("claude").Paused || coderA.calls() != 1 {
				t.Fatalf("claude paused=%v, fix calls=%d; want paused with one interrupted call", pc.Status("claude").Paused, coderA.calls())
			}

			tc.after(clock, reset, &human, cancelA)
			var got reviewOutcome
			select {
			case got = <-doneA:
			case <-time.After(10 * time.Second):
				t.Fatal("slot A did not stop")
			}
			if got != tc.want {
				t.Fatalf("slot A outcome = %v (%s), want %v", got, a.escalation, tc.want)
			}

			if len(ghA.comments) == 0 || !strings.Contains(ghA.comments[0], "round 1/3") {
				t.Fatalf("slot A comments = %q", ghA.comments)
			}
			switch tc.want {
			case reviewApproved:
				if coderA.calls() != 2 || revA.calls != 2 || len(ghA.pushes) != 1 || ghA.readies != 1 || len(ghA.comments) != 2 || len(ghA.labels) != 0 {
					t.Fatalf("A fixes=%d reviews=%d pushes=%v readies=%d comments=%q labels=%v",
						coderA.calls(), revA.calls, ghA.pushes, ghA.readies, ghA.comments, ghA.labels)
				}
				if st := pc.Status("claude"); st.Paused {
					t.Errorf("successful resumed fix did not lift the pause: %+v", st)
				}
				if got := events.kinds(); got != "paused,probe,recovered" {
					t.Errorf("events = %q, want one pause, one probe and one recovery", got)
				}
			default:
				if coderA.calls() != 1 || revA.calls != 1 || len(ghA.pushes) != 0 || ghA.readies != 0 {
					t.Fatalf("A fixes=%d reviews=%d pushes=%v readies=%d after %s", coderA.calls(), revA.calls, ghA.pushes, ghA.readies, tc.name)
				}
				if got := events.kinds(); got != runner.PauseEventPaused {
					t.Errorf("events = %q, want only the pause", got)
				}
				if tc.want == reviewEscalated {
					if a.escalation != pauseHeadMoved || len(ghA.labels) != 1 || len(ghA.comments) != 2 {
						t.Fatalf("A escalation=%q labels=%v comments=%q", a.escalation, ghA.labels, ghA.comments)
					}
				} else if len(ghA.comments) != 1 || len(ghA.labels) != 0 {
					t.Fatalf("A comments=%q labels=%v after shutdown", ghA.comments, ghA.labels)
				}
			}
		})
	}
}
