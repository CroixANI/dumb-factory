package factory

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/launch"
	"dumb-factory/internal/readypr"
)

const dispatchStoppedMessage = "dispatch stopped until restart"

var errSkillMissing = errors.New("read skill file SKILL.md: missing")

func failBeforeLaunch(ctx context.Context) WorkResult {
	launch.Failed(ctx, errSkillMissing)
	return WorkFailed
}

var holdPolicies = []struct {
	name         string
	public, hold bool
}{
	{name: "private"},
	{name: "public approval", public: true},
	{name: "configured hold", hold: true},
}

func markPublic(p *Pool) {
	fetch := p.FetchIssues
	p.FetchIssues = func(ctx context.Context, exclude map[int]bool, limit int) ([]github.Issue, error) {
		issues, err := fetch(ctx, exclude, limit)
		for i := range issues {
			issues[i].PublicApprovalRequired = true
		}
		return issues, err
	}
}

func TestConsecutiveLaunchFailuresStopDispatchWithoutHolds(t *testing.T) {
	for _, policy := range holdPolicies {
		t.Run(policy.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var attempts []int
			p := newTestPool(&fakeGitHub{issues: []int{1, 2, 3, 4}}, 1, false, func(ctx context.Context, _ int, issue github.Issue, _ func(string)) WorkResult {
				attempts = append(attempts, issue.Number)
				return failBeforeLaunch(ctx)
			})
			p.Poll = time.Hour
			p.HoldFailedIssues = policy.hold
			if policy.public {
				markPublic(p)
			}
			logs, _ := capturePool(p)
			idle := 0
			p.OnIdle = func(context.Context) IdleResult {
				if idle++; idle == 3 {
					cancel()
				}
				return IdleResult{Changed: true}
			}
			waitDone(t, runPool(ctx, t, p))

			if !slices.Equal(attempts, []int{1, 2, 3}) || idle != 3 {
				t.Fatalf("attempts = %v, idle passes = %d", attempts, idle)
			}
			out := logText(logs)
			if strings.Contains(out, "issue held") || strings.Count(out, "issue placed on cooldown") != 3 {
				t.Errorf("early failures must use cooldowns:\n%s", out)
			}
			if strings.Count(out, "level=ERROR") != 1 || strings.Count(out, dispatchStoppedMessage) != 1 || !strings.Contains(out, errSkillMissing.Error()) {
				t.Errorf("want one stop error with the last cause:\n%s", out)
			}
		})
	}
}

func TestLaunchDecidesBetweenCooldownAndHold(t *testing.T) {
	for _, policy := range holdPolicies {
		for _, launched := range []bool{false, true} {
			name := policy.name + " before launch"
			if launched {
				name = policy.name + " after launch"
			}
			t.Run(name, func(t *testing.T) {
				p := newTestPool(&fakeGitHub{issues: []int{10}}, 1, false, func(ctx context.Context, _ int, _ github.Issue, _ func(string)) WorkResult {
					if launched {
						launch.Started(ctx)
					}
					return failBeforeLaunch(ctx)
				})
				p.HoldFailedIssues = policy.hold
				if policy.public {
					markPublic(p)
				}
				at := time.Unix(100, 0)
				now := func() time.Time { return at }
				run := poolRun{claims: newSlotClaims(1), cooldowns: make(map[int]time.Time)}
				done := make(chan claimCompletion, 1)
				dispatch := func() int {
					t.Helper()
					count, ok := p.dispatch(context.Background(), context.Background(), p.Logger, at, &run, done)
					if !ok {
						t.Fatal("discovery failed")
					}
					return count
				}
				if dispatch() != 1 {
					t.Fatal("issue was not dispatched")
				}
				p.finish(&run, <-done, p.Logger, now)
				at = at.Add(p.Poll - 1)
				if dispatch() != 0 {
					t.Fatal("issue eligible before the cooldown elapsed")
				}
				at = at.Add(1)
				held := launched && (policy.public || policy.hold)
				if count := dispatch(); (count == 0) != held {
					t.Fatalf("at the cooldown deadline dispatched %d, want held = %v", count, held)
				}
				if !held {
					<-done
				}
			})
		}
	}
}

func TestAgentLaunchResetsLaunchFailures(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	gh := &fakeGitHub{issues: []int{1, 2, 3, 4, 5}}
	var attempts []int
	p := newTestPool(gh, 1, false, func(ctx context.Context, _ int, issue github.Issue, _ func(string)) WorkResult {
		attempts = append(attempts, issue.Number)
		if issue.Number == 3 {
			launch.Started(ctx)
			gh.closeIssue(3)
			return WorkMerged
		}
		return failBeforeLaunch(ctx)
	})
	p.Poll = time.Hour
	p.HoldFailedIssues = true
	logs, _ := capturePool(p)
	p.OnIdle = func(context.Context) IdleResult { cancel(); return IdleResult{} }
	waitDone(t, runPool(ctx, t, p))
	if out := logText(logs); !slices.Equal(attempts, []int{1, 2, 3, 4, 5}) || strings.Contains(out, dispatchStoppedMessage) {
		t.Fatalf("attempts = %v:\n%s", attempts, out)
	}
}

func TestOnceIgnoresLaunchFailureLimit(t *testing.T) {
	p := newTestPool(&fakeGitHub{issues: []int{1, 2, 3}}, 3, true, func(ctx context.Context, _ int, _ github.Issue, _ func(string)) WorkResult {
		return failBeforeLaunch(ctx)
	})
	logs, _ := capturePool(p)
	res := p.Run(context.Background())
	if res.Report == nil || res.Report.Failed != 3 || !res.Failed {
		t.Fatalf("result = %+v, report = %+v", res, res.Report)
	}
	if out := logText(logs); strings.Contains(out, dispatchStoppedMessage) || strings.Contains(out, "cooldown") {
		t.Fatalf("--once applied the continuous policy:\n%s", out)
	}
}

func TestReadyRepairRunsAfterDispatchStops(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var failures, repairs atomic.Int32
	monitor := &testReadyMonitor{
		observe: func(context.Context) readypr.Observation {
			if failures.Load() < maxLaunchFailures {
				return readypr.Observation{After: time.Millisecond}
			}
			return readypr.Observation{After: time.Millisecond, Repair: readypr.Repair{Head: "head"}}
		},
		repair: func(ctx context.Context, _ int, _ readypr.Repair) readypr.Outcome {
			launch.Started(ctx)
			if repairs.Add(1) == 2 {
				cancel()
			}
			return ""
		},
		finish: func(readypr.Outcome) {},
	}
	p := newTestPool(&fakeGitHub{issues: []int{1, 2, 3, 4, 5}}, 1, false, func(ctx context.Context, _ int, issue github.Issue, _ func(string)) WorkResult {
		if issue.Number == 1 {
			handoff := readypr.FromContext(ctx)
			handoff.PR, handoff.Monitor = readypr.Identify("o/r", 116), monitor
			if !handoff.Accept(handoff.PR) {
				t.Error("Ready handoff refused")
			}
			return WorkTransferred
		}
		failures.Add(1)
		return failBeforeLaunch(ctx)
	})
	p.MaxOpenIssuePRs = 5
	waitDone(t, runPool(ctx, t, p))
	if repairs.Load() != 2 || failures.Load() != maxLaunchFailures {
		t.Fatalf("repairs = %d, worker failures = %d", repairs.Load(), failures.Load())
	}
}
