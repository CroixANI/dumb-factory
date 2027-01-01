package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/factory"
	"dumb-factory/internal/github"
	"dumb-factory/internal/shutdown"
)

func TestOnceAggregateExitCode(t *testing.T) {
	merged := func(github.Issue) factory.WorkResult { return factory.WorkMerged }
	for _, tc := range []struct {
		name     string
		gh       *fakeGitHub
		result   func(github.Issue) factory.WorkResult
		idleFail bool
		wantRuns int
		wantIdle int
		wantCode int
		wantLog  []string
	}{
		{
			name: "empty", gh: &fakeGitHub{}, result: merged,
			wantIdle: 1, wantCode: exitOK, wantLog: []string{"dispatched=0", "failed=0"},
		},
		{
			name: "all merged", gh: &fakeGitHub{issues: []int{1, 2}}, result: merged,
			wantRuns: 2, wantIdle: 1, wantCode: exitOK, wantLog: []string{"dispatched=2", "succeeded=2", "failed=0"},
		},
		{
			name: "review handoff", gh: &fakeGitHub{issues: []int{1}},
			result:   func(github.Issue) factory.WorkResult { return factory.WorkHandoff },
			wantRuns: 1, wantIdle: 1, wantCode: exitOK, wantLog: []string{"succeeded=1", "failed=0"},
		},
		{
			name: "canceled worker", gh: &fakeGitHub{issues: []int{1}},
			result:   func(github.Issue) factory.WorkResult { return factory.WorkCanceled },
			wantRuns: 1, wantIdle: 1, wantCode: exitOK, wantLog: []string{"succeeded=0", "failed=0"},
		},
		{
			name: "mixed", gh: &fakeGitHub{issues: []int{1, 2}},
			result: func(i github.Issue) factory.WorkResult {
				if i.Number == 2 {
					return factory.WorkFailed
				}
				return factory.WorkMerged
			},
			wantRuns: 2, wantIdle: 1, wantCode: exitFailure, wantLog: []string{"succeeded=1", "failed=1"},
		},
		{
			name: "escalated", gh: &fakeGitHub{issues: []int{1, 2}},
			result: func(i github.Issue) factory.WorkResult {
				if i.Number == 1 {
					return factory.WorkEscalated
				}
				return factory.WorkMerged
			},
			wantRuns: 2, wantIdle: 1, wantCode: exitFailure, wantLog: []string{"succeeded=1", "failed=1"},
		},
		{
			name: "failed claim fetch", gh: &fakeGitHub{issues: []int{1}, claimErr: errors.New("gh down")}, result: merged,
			wantCode: exitFailure, wantLog: []string{"discovery_failed=true"},
		},
		{
			name: "failed issue fetch", gh: &fakeGitHub{issues: []int{1}, issuesErr: errors.New("gh down")}, result: merged,
			wantCode: exitFailure, wantLog: []string{"discovery_failed=true"},
		},
		{
			name: "failed idle without work", gh: &fakeGitHub{}, result: merged, idleFail: true,
			wantIdle: 1, wantCode: exitFailure, wantLog: []string{"idle_failed=true"},
		},
		{
			name: "failed idle after batch", gh: &fakeGitHub{issues: []int{1}}, result: merged, idleFail: true,
			wantRuns: 1, wantIdle: 1, wantCode: exitFailure, wantLog: []string{"succeeded=1", "idle_failed=true"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var runs atomic.Int32
			p := newTestPool(tc.gh, 2, true, func(_ context.Context, _ int, issue github.Issue, _ func(string)) factory.WorkResult {
				runs.Add(1)
				return tc.result(issue)
			})
			p.Poll = time.Hour
			buf, logger := capturePool(p)
			var idleCalls int
			p.OnIdle = func(context.Context) factory.IdleResult {
				idleCalls++
				logger.Info("idle-marker")
				return factory.IdleResult{Failed: tc.idleFail}
			}

			var res factory.Result
			done := make(chan struct{})
			go func() { res = p.Run(context.Background()); close(done) }()
			waitDone(t, done)

			if got := exitCode(res); got != tc.wantCode {
				t.Errorf("exit code = %d, want %d", got, tc.wantCode)
			}
			if res.Report == nil {
				t.Fatal("missing batch report")
			}
			logOnceReport(logger, res.Report)
			if got := int(runs.Load()); got != tc.wantRuns {
				t.Errorf("worker runs = %d, want %d", got, tc.wantRuns)
			}
			if idleCalls != tc.wantIdle {
				t.Errorf("idle calls = %d, want %d", idleCalls, tc.wantIdle)
			}
			if fetches, claims, _ := tc.gh.snapshot(); claims != 1 || fetches > 1 {
				t.Errorf("discovery ran claims=%d issues=%d times, want one attempt", claims, fetches)
			}

			lines := buf.lines()
			if len(lines) == 0 {
				t.Fatal("no log output")
			}
			last := lines[len(lines)-1]
			if !strings.Contains(last, onceExitMessage) {
				t.Fatalf("last line is not the exit message:\n%s", strings.Join(lines, "\n"))
			}
			if idle := indexOf(lines, "idle-marker"); tc.wantIdle > 0 && (idle < 0 || idle >= len(lines)-1) {
				t.Errorf("idle reconciliation did not precede exit:\n%s", strings.Join(lines, "\n"))
			}
			want := append([]string{"exit_code=" + strconv.Itoa(tc.wantCode)}, tc.wantLog...)
			if tc.wantCode == exitFailure {
				want = append(want, "level=ERROR")
			}
			for _, w := range want {
				if !strings.Contains(last, w) {
					t.Errorf("exit line missing %q: %s", w, last)
				}
			}
			out := strings.Join(lines, "\n")
			for _, banned := range []string{"backing off", "cooldown"} {
				if strings.Contains(out, banned) {
					t.Errorf("--once log promises a retry (%q):\n%s", banned, out)
				}
			}
		})
	}
}

func TestOnceForcedStopIsAFailure(t *testing.T) {
	gh := &fakeGitHub{issues: []int{1, 2}}
	started := make(chan struct{}, 2)
	p := newTestPool(gh, 2, true, func(ctx context.Context, _ int, _ github.Issue, _ func(string)) factory.WorkResult {
		started <- struct{}{}
		<-ctx.Done()
		return factory.WorkCanceled
	})
	p.OnIdle = func(context.Context) factory.IdleResult {
		t.Error("idle ran after cancellation")
		return factory.IdleResult{}
	}
	c := shutdown.New(context.Background())
	var res factory.Result
	done := make(chan struct{})
	go func() { res = p.Run(c.Execution()); close(done) }()
	<-started
	<-started
	c.Force()
	waitDone(t, done)
	if res.Report == nil || res.Report.Stopped != 2 || res.Report.Shutdown != factory.ShutdownForced || exitCode(res) != exitFailure {
		t.Errorf("result = %+v (exit %d), want a forced report and exit 1", res.Report, exitCode(res))
	}
}

type logCallback struct {
	slog.Handler
	onLog func(slog.Record)
}

func (h logCallback) Handle(ctx context.Context, record slog.Record) error {
	h.onLog(record)
	return h.Handler.Handle(ctx, record)
}

func (h logCallback) WithAttrs(attrs []slog.Attr) slog.Handler {
	h.Handler = h.Handler.WithAttrs(attrs)
	return h
}

type exhaustedGate struct {
	mu        sync.Mutex
	exhausted []string
}

func (g *exhaustedGate) exhaust(provider string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.exhausted = append(g.exhausted, provider)
}

func (g *exhaustedGate) DispatchReady() (bool, <-chan struct{}, time.Time) {
	return true, nil, time.Time{}
}

func (g *exhaustedGate) ExhaustedProviders() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.exhausted...)
}

func TestOnceShutdownPreservesCompletedFailure(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result factory.WorkResult
		quota  bool
	}{
		{"failure", factory.WorkFailed, false},
		{"technical escalation", factory.WorkEscalated, false},
		{"recorded quota", factory.WorkCanceled, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := shutdown.New(context.Background())
			defer c.Force()
			ctx := c.Scheduling()
			paused := make(chan struct{})
			completed := make(chan struct{})
			gate := &exhaustedGate{}
			p := newTestPool(&fakeGitHub{issues: []int{1, 2, 3}}, 3, true,
				func(ctx context.Context, _ int, issue github.Issue, _ func(string)) factory.WorkResult {
					switch issue.Number {
					case 1:
						return factory.WorkHandoff
					case 2:
						<-paused
						if tc.quota {
							gate.exhaust("claude@unknown")
						}
						close(completed)
						return tc.result
					default:
						<-shutdown.Done(ctx)
						return factory.WorkCanceled
					}
				})
			p.Gate = gate
			buf, logger := capturePool(p)
			p.Logger = slog.New(logCallback{Handler: logger.Handler(), onLog: func(record slog.Record) {
				if record.Message == "slot released" && ctx.Err() == nil {
					close(paused)
					<-ctx.Done()
				}
			}})
			p.OnIdle = func(context.Context) factory.IdleResult {
				t.Error("idle ran after cancellation")
				return factory.IdleResult{}
			}
			var res factory.Result
			done := make(chan struct{})
			go func() { res = p.Run(c.Execution()); close(done) }()
			waitDone(t, completed)
			c.Stop()
			waitDone(t, done)
			stopped := 1
			if tc.quota {
				stopped++
			}
			if res.Report == nil || res.Report.Shutdown != factory.ShutdownDrained || res.Report.Stopped != stopped || exitCode(res) != exitFailure {
				t.Errorf("result = %+v (exit %d), want a drained report and exit 1", res.Report, exitCode(res))
			}
			if logs := logText(buf); strings.Count(logs, "slot released") != 3 {
				t.Errorf("expected three released slots:\n%s", logs)
			}
		})
	}
}

const (
	helperRunEnv            = "DUMB_FACTORY_HELPER_RUN"
	helperHubPollEnv        = "DUMB_FACTORY_HELPER_HUB_POLL"
	helperControlPollEnv    = "DUMB_FACTORY_HELPER_CONTROL_POLL"
	helperTelemetryCloseEnv = "DUMB_FACTORY_HELPER_TELEMETRY_CLOSE"
	helperTelemetryExitEnv  = "DUMB_FACTORY_HELPER_TELEMETRY_EXIT"
)

func TestHelperProcessRun(t *testing.T) {
	if os.Getenv(helperRunEnv) != "1" {
		t.Skip("helper process only")
	}
	var intervals cliIntervals
	for name, target := range map[string]*time.Duration{
		helperHubPollEnv:        &intervals.hub,
		helperControlPollEnv:    &intervals.control,
		helperTelemetryCloseEnv: &telemetryCloseTimeout,
		helperTelemetryExitEnv:  &telemetryExitTimeout,
	} {
		if value := os.Getenv(name); value != "" {
			wait, err := time.ParseDuration(value)
			if err != nil {
				t.Fatal(err)
			}
			*target = wait
		}
	}
	args := os.Args
	for i, a := range args {
		if a == "--" {
			args = args[i+1:]
			break
		}
	}
	os.Args = append([]string{"dumb-factory"}, args...)
	if os.Getenv(slotsE2EFastPollEnv) == "1" {
		intervals.minPRPoll = time.Second
	}
	os.Exit(runWithIntervals(intervals))
}

func TestInvalidArgumentsExitCode(t *testing.T) {
	for name, args := range map[string][]string{
		"zero slots":     {"--slots", "0"},
		"negative slots": {"--slots=-1"},
		"unknown flag":   {"--no-such-flag"},
		"malformed int":  {"--slots", "two"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := t.TempDir() + "/missing/config.json"
			cmdArgs := append([]string{"-test.run=^TestHelperProcessRun$", "--", "--config", cfg}, args...)
			cmd := exec.Command(os.Args[0], cmdArgs...)
			cmd.Env = append(os.Environ(), helperRunEnv+"=1")
			cmd.Stdin = strings.NewReader("")
			out, err := cmd.CombinedOutput()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) {
				t.Fatalf("expected exit error, got %v:\n%s", err, out)
			}
			if code := exitErr.ExitCode(); code != exitUsage {
				t.Errorf("exit code = %d, want %d:\n%s", code, exitUsage, out)
			}
			if _, statErr := os.Stat(cfg); !os.IsNotExist(statErr) {
				t.Errorf("config was created before argument validation: %v", statErr)
			}
		})
	}
}

func TestOnceQuotaExhaustionFailsBatchInExitLine(t *testing.T) {
	reset := time.Date(2026, 12, 17, 0, 20, 0, 0, time.UTC).Add(24 * 365 * time.Hour)
	gate := &exhaustedGate{}
	gate.exhaust("claude@" + reset.Format(time.RFC3339))
	p := newTestPool(&fakeGitHub{issues: []int{1, 2}}, 2, true,
		func(context.Context, int, github.Issue, func(string)) factory.WorkResult { return factory.WorkMerged })
	p.Poll = time.Hour
	p.Gate = gate
	buf, _ := capturePool(p)

	var res factory.Result
	done := make(chan struct{})
	go func() { res = p.Run(context.Background()); close(done) }()
	waitDone(t, done)

	if exitCode(res) != exitFailure || res.Report == nil {
		t.Fatalf("result = %+v, want logged exit 1", res)
	}
	logOnceReport(p.Logger, res.Report)
	lines := buf.lines()
	last := lines[len(lines)-1]
	for _, want := range []string{onceExitMessage, "failed=0", "quota_exhausted=claude@" + reset.Format(time.RFC3339), "exit_code=1"} {
		if !strings.Contains(last, want) {
			t.Errorf("exit line missing %q: %s", want, last)
		}
	}
}
