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
	gh := &fakeGitHub{issues: []int{1, 2, 3, 4, 5}}
	var attempts []int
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
				gh.closeIssue(1)
				return readypr.Merged
			}
			return ""
		},
		finish: func(readypr.Outcome) {},
	}
	p := newTestPool(gh, 1, false, func(ctx context.Context, _ int, issue github.Issue, _ func(string)) WorkResult {
		attempts = append(attempts, issue.Number)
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
	p.Poll = time.Hour
	p.MaxOpenIssuePRs = 5
	idle := 0
	p.OnIdle = func(context.Context) IdleResult { idle++; cancel(); return IdleResult{} }
	waitDone(t, runPool(ctx, t, p))
	if repairs.Load() != 2 || failures.Load() != maxLaunchFailures {
		t.Fatalf("repairs = %d, worker failures = %d", repairs.Load(), failures.Load())
	}
	if !slices.Equal(attempts, []int{1, 2, 3, 4}) || idle != 1 {
		t.Fatalf("attempts = %v, idle passes = %d; a repair launch must not resume dispatch", attempts, idle)
	}
}

func startLaunchRun(t *testing.T, p *Pool) (run *poolRun, done chan claimCompletion, dispatch func() int) {
	t.Helper()
	run = &poolRun{claims: newSlotClaims(p.Slots), cooldowns: make(map[int]time.Time)}
	ctx := p.trackLaunches(context.Background(), run.claims)
	done = make(chan claimCompletion, p.Slots)
	return run, done, func() int {
		t.Helper()
		count, ok := p.dispatch(ctx, ctx, p.Logger, time.Unix(100, 0), run, done)
		if !ok {
			t.Fatal("discovery failed")
		}
		return count
	}
}

func TestAgentLaunchResetsQueuedLaunchFailure(t *testing.T) {
	gh := &fakeGitHub{issues: []int{1, 2}}
	start := make(chan struct{})
	p := newTestPool(gh, 2, false, func(ctx context.Context, _ int, issue github.Issue, _ func(string)) WorkResult {
		if issue.Number == 2 {
			<-start
			launch.Started(ctx)
			return WorkMerged
		}
		return failBeforeLaunch(ctx)
	})
	p.Poll = time.Hour
	logs, _ := capturePool(p)
	run, done, dispatch := startLaunchRun(t, p)
	now := func() time.Time { return time.Unix(100, 0) }
	if dispatch() != 2 {
		t.Fatal("issues were not dispatched")
	}
	failed := <-done
	close(start)
	launched := <-done
	if failed.launchFailure == nil || launched.owner.issue != 2 {
		t.Fatalf("completions = %+v, %+v", failed, launched)
	}
	p.finish(run, failed, p.Logger, now)
	p.finish(run, launched, p.Logger, now)

	gh.closeIssue(2)
	for n := 3; n <= 5; n++ {
		if out := logText(logs); strings.Contains(out, dispatchStoppedMessage) {
			t.Fatalf("dispatch stopped before issue %d:\n%s", n, out)
		}
		gh.issues = append(gh.issues, n)
		if dispatch() != 1 {
			t.Fatalf("issue %d was not dispatched", n)
		}
		p.finish(run, <-done, p.Logger, now)
	}
	gh.issues = append(gh.issues, 6)
	if out := logText(logs); dispatch() != 0 || strings.Count(out, dispatchStoppedMessage) != 1 {
		t.Fatalf("three failures after the launch must stop dispatch:\n%s", out)
	}
}

func TestLaunchFailuresDuringDiscoveryStopAdmission(t *testing.T) {
	fail := make(chan struct{})
	p := newTestPool(&fakeGitHub{issues: []int{1, 2, 3}}, 4, false, func(ctx context.Context, _ int, issue github.Issue, _ func(string)) WorkResult {
		if issue.Number == 4 {
			t.Error("issue 4 started after the third early failure")
		}
		<-fail
		return failBeforeLaunch(ctx)
	})
	p.Poll = time.Hour
	logs, _ := capturePool(p)
	run, done, dispatch := startLaunchRun(t, p)
	now := func() time.Time { return time.Unix(100, 0) }
	if dispatch() != 3 {
		t.Fatal("issues were not dispatched")
	}
	var completions []claimCompletion
	p.FetchIssues = func(context.Context, map[int]bool, int) ([]github.Issue, error) {
		close(fail)
		for len(completions) < maxLaunchFailures {
			completions = append(completions, <-done)
		}
		return []github.Issue{{Number: 4}}, nil
	}
	if count := dispatch(); count != 0 {
		t.Fatalf("slow discovery dispatched %d issues after the third failure", count)
	}

	repaired := false
	pr := readypr.Identify("o/r", 116)
	monitor := &testReadyMonitor{
		observe: func(context.Context) readypr.Observation {
			return readypr.Observation{Repair: readypr.Repair{Head: "head"}}
		},
		repair: func(context.Context, int, readypr.Repair) readypr.Outcome {
			repaired = true
			return ""
		},
		finish: func(readypr.Outcome) {},
	}
	owner := run.claims.reserve(9, 4, 0, false, pr)
	p.finish(run, claimCompletion{pr: pr, owner: owner, monitor: monitor}, p.Logger, now)
	run.watchers.poll(context.Background(), p.Logger, now)
	if !p.admitRepair(context.Background(), context.Background(), run, p.Logger, now, done) {
		t.Fatal("repair was not admitted")
	}
	if <-done; !repaired {
		t.Fatal("repair did not run")
	}

	for _, completion := range completions {
		p.finish(run, completion, p.Logger, now)
	}
	out := logText(logs)
	if strings.Count(out, "issue placed on cooldown") != 3 || strings.Count(out, "level=ERROR") != 1 || strings.Count(out, dispatchStoppedMessage) != 1 {
		t.Fatalf("want three cooldowns and one stop error:\n%s", out)
	}
}
