package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

// TestOnceAggregateExitCode checks that a --once run aggregates the whole
// batch into one exit code, logs it with the final exit message after idle
// reconciliation and never retries.
func TestOnceAggregateExitCode(t *testing.T) {
	merged := func(github.Issue) workResult { return workMerged }
	for _, tc := range []struct {
		name     string
		gh       *fakeGitHub
		result   func(github.Issue) workResult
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
			result:   func(github.Issue) workResult { return workHandoff },
			wantRuns: 1, wantIdle: 1, wantCode: exitOK, wantLog: []string{"succeeded=1", "failed=0"},
		},
		{
			name: "canceled worker", gh: &fakeGitHub{issues: []int{1}},
			result:   func(github.Issue) workResult { return workCanceled },
			wantRuns: 1, wantIdle: 1, wantCode: exitOK, wantLog: []string{"succeeded=0", "failed=0"},
		},
		{
			name: "mixed", gh: &fakeGitHub{issues: []int{1, 2}},
			result: func(i github.Issue) workResult {
				if i.Number == 2 {
					return workFailed
				}
				return workMerged
			},
			wantRuns: 2, wantIdle: 1, wantCode: exitFailure, wantLog: []string{"succeeded=1", "failed=1"},
		},
		{
			name: "escalated", gh: &fakeGitHub{issues: []int{1, 2}},
			result: func(i github.Issue) workResult {
				if i.Number == 1 {
					return workEscalated
				}
				return workMerged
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
			p := newTestPool(tc.gh, 2, true, func(_ context.Context, _ int, issue github.Issue) workResult {
				runs.Add(1)
				return tc.result(issue)
			})
			p.poll = time.Hour // a retry would hang the test
			buf, logger := capturePool(p)
			var idleCalls int
			p.onIdle = func(context.Context) idleResult {
				idleCalls++
				logger.Info("idle-marker")
				return idleResult{failed: tc.idleFail}
			}

			var res runResult
			done := make(chan struct{})
			go func() { res = p.run(context.Background()); close(done) }()
			waitDone(t, done)

			if got := res.exitCode(); got != tc.wantCode {
				t.Errorf("exit code = %d, want %d", got, tc.wantCode)
			}
			if res.report == nil {
				t.Fatal("missing batch report")
			}
			res.report.logExit(logger)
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

// TestOnceCancellationIsNotAFailure checks that a canceled --once batch does
// not log the exit message and does not count canceled workers as failures.
func TestOnceCancellationIsNotAFailure(t *testing.T) {
	gh := &fakeGitHub{issues: []int{1, 2}}
	started := make(chan struct{}, 2)
	p := newTestPool(gh, 2, true, func(ctx context.Context, _ int, _ github.Issue) workResult {
		started <- struct{}{}
		<-ctx.Done()
		return workCanceled
	})
	p.onIdle = func(context.Context) idleResult {
		t.Error("idle ran after cancellation")
		return idleResult{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	var res runResult
	done := make(chan struct{})
	go func() { res = p.run(ctx); close(done) }()
	<-started
	<-started
	cancel()
	waitDone(t, done)
	if res.report != nil || res.exitCode() != exitOK {
		t.Errorf("result = %+v (exit %d), want no exit log and exit 0", res, res.exitCode())
	}
}

// logCallback runs a test hook on the goroutine emitting the log record.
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

func TestOnceShutdownPreservesCompletedFailure(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result workResult
		quota  bool
	}{
		{"failure", workFailed, false},
		{"technical escalation", workEscalated, false},
		{"recorded quota", workCanceled, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			// Pause the coordinator while it releases a successful slot so
			// it cannot receive the next result until after cancellation.
			paused := make(chan struct{})
			completed := make(chan struct{})
			gate := newProviderGate(nil, nil, true, "claude", discardLogger())
			p := newTestPool(&fakeGitHub{issues: []int{1, 2, 3}}, 3, true,
				func(ctx context.Context, _ int, issue github.Issue) workResult {
					switch issue.Number {
					case 1:
						return workHandoff
					case 2:
						<-paused
						if tc.quota {
							gate.markExhausted("claude", roleImplementation, quotaErr(time.Time{}))
						}
						close(completed)
						return tc.result
					default:
						<-ctx.Done()
						return workCanceled
					}
				})
			p.gate = gate
			buf, logger := capturePool(p)
			p.logger = slog.New(logCallback{Handler: logger.Handler(), onLog: func(record slog.Record) {
				if record.Message == "slot released" && ctx.Err() == nil {
					close(paused)
					<-ctx.Done()
				}
			}})
			p.onIdle = func(context.Context) idleResult {
				t.Error("idle ran after cancellation")
				return idleResult{}
			}
			var res runResult
			done := make(chan struct{})
			go func() { res = p.run(ctx); close(done) }()
			waitDone(t, completed)
			cancel()
			waitDone(t, done)
			if res.report != nil || res.exitCode() != exitFailure {
				t.Errorf("result = %+v (exit %d), want no summary and exit 1", res, res.exitCode())
			}
			if logs := logText(buf); strings.Count(logs, "slot released") != 3 {
				t.Errorf("expected three released slots:\n%s", logs)
			}
		})
	}
}

// TestContinuousModeRetriesUnchanged checks that continuous mode still cools
// down failed issues, never cools down escalated ones (their open Draft PR
// claims them) and never reports a failure exit code on shutdown.
func TestContinuousModeRetriesUnchanged(t *testing.T) {
	for _, tc := range []struct {
		name      string
		result    workResult
		wantRetry bool
	}{
		{"failed cools down", workFailed, false},
		{"escalated without cooldown", workEscalated, true},
		{"handoff without cooldown", workHandoff, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gh := &fakeGitHub{issues: []int{10}}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var runs atomic.Int32
			second := make(chan struct{})
			p := newTestPool(gh, 1, false, func(context.Context, int, github.Issue) workResult {
				if runs.Add(1) == 2 {
					close(second)
				}
				return tc.result
			})
			p.poll = 20 * time.Millisecond
			frozen := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			p.now = func() time.Time { return frozen } // a cooldown never expires

			var res runResult
			done := make(chan struct{})
			go func() { res = p.run(ctx); close(done) }()
			retried := false
			select {
			case <-second:
				retried = true
			case <-time.After(200 * time.Millisecond):
			}
			cancel()
			waitDone(t, done)
			if retried != tc.wantRetry {
				t.Errorf("retried = %v, want %v (runs=%d)", retried, tc.wantRetry, runs.Load())
			}
			if res.report != nil || res.exitCode() != exitOK {
				t.Errorf("continuous result = %+v (exit %d), want exit 0", res, res.exitCode())
			}
		})
	}
}

// helperRunEnv makes the test binary execute run() with the arguments after
// "--" instead of the tests, so exit codes can be checked end to end.
const helperRunEnv = "DUMB_FACTORY_HELPER_RUN"

func TestHelperProcessRun(t *testing.T) {
	if os.Getenv(helperRunEnv) != "1" {
		t.Skip("helper process only")
	}
	args := os.Args
	for i, a := range args {
		if a == "--" {
			args = args[i+1:]
			break
		}
	}
	os.Args = append([]string{"dumb-factory"}, args...)
	os.Exit(run())
}

// TestInvalidArgumentsExitCode checks that invalid command-line arguments
// exit with code 2 before any configuration, discovery or dispatch.
func TestInvalidArgumentsExitCode(t *testing.T) {
	for name, args := range map[string][]string{
		"zero slots":     {"--slots", "0"},
		"negative slots": {"--slots=-1"},
		"unknown flag":   {"--no-such-flag"},
		"malformed int":  {"--slots", "two"},
	} {
		t.Run(name, func(t *testing.T) {
			// A config path in an empty directory proves no setup prompt or
			// config load is attempted before the argument check.
			cfg := t.TempDir() + "/missing/config.json"
			cmdArgs := append([]string{"-test.run=^TestHelperProcessRun$", "--", "--config", cfg}, args...)
			cmd := exec.Command(os.Args[0], cmdArgs...) //nolint:gosec // re-executes the test binary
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

// TestReviewLoopHandoffClassification checks that only a round-limit
// escalation with every GitHub write succeeding is a normal handoff.
func TestReviewLoopHandoffClassification(t *testing.T) {
	for _, tc := range []struct {
		name string
		rev  *fakeReviewer
		gh   *fakeGH
		want bool
	}{
		{"round limit", &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), requestChanges()}}, &fakeGH{}, true},
		{"round limit with label failure", &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), requestChanges()}}, &fakeGH{labelErr: errors.New("label failed")}, false},
		{"reviewer failure", &fakeReviewer{errs: []error{errors.New("boom")}}, &fakeGH{}, false},
		{"ready failure", &fakeReviewer{results: []*runner.ReviewResult{approve()}}, &fakeGH{readyErr: errors.New("ready failed")}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newTestLoop(t, 2, tc.rev, successCoder(), tc.gh)
			if got := l.run(context.Background()); got != reviewEscalated {
				t.Fatalf("outcome = %v, want escalated", got)
			}
			if got := l.handedOff(); got != tc.want {
				t.Errorf("handedOff = %v, want %v (reason %q)", got, tc.want, l.escalation)
			}
		})
	}
}
