package main

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/factory"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

func TestAgentSubprocessWiring(t *testing.T) {
	codexExe := filepath.Join("tools", "CODEX.EXE")
	agyExe := filepath.Join("tools", "Agy.Exe")
	spacedCodex := filepath.Join("tools", " codex")
	spacedAgy := filepath.Join("tools", " agy")
	cases := []struct {
		name                             string
		coder, reviewer                  config.AgentConfig
		coderProvider, coderBinary       string
		reviewerProvider, reviewerBinary string
	}{
		{
			"agy coder with claude reviewer",
			config.AgentConfig{Provider: " AGY "}, config.AgentConfig{Provider: "claude"},
			"antigravity", "agy", "claude", "claude",
		},
		{
			"codex coder with agy reviewer",
			config.AgentConfig{Provider: "codex"}, config.AgentConfig{Provider: "antigravity"},
			"codex", "codex", "antigravity", "agy",
		},
		{
			"claude coder with codex reviewer",
			config.AgentConfig{Provider: "claude"}, config.AgentConfig{Provider: "codex"},
			"claude", "claude", "codex", "codex",
		},
		{
			"legacy custom coder and explicit reviewer binary",
			config.AgentConfig{Binary: "/opt/bin/my-wrapper"}, config.AgentConfig{Provider: "codex", Binary: "/opt/bin/review"},
			"claude", "/opt/bin/my-wrapper", "codex", "/opt/bin/review",
		},
		{
			"native paths with Windows executable names",
			config.AgentConfig{Binary: codexExe}, config.AgentConfig{Binary: agyExe},
			"codex", codexExe, "antigravity", agyExe,
		},
		{
			"legacy paths with spaces before known executable names",
			config.AgentConfig{Binary: spacedCodex}, config.AgentConfig{Binary: spacedAgy},
			"codex", spacedCodex, "antigravity", spacedAgy,
		},
		{
			"explicit providers take precedence over executable names",
			config.AgentConfig{Provider: "agy", Binary: "/opt/bin/codex"}, config.AgentConfig{Provider: "claude", Binary: "agy"},
			"antigravity", "/opt/bin/codex", "claude", "agy",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.coder.Model, c.coder.Effort = "coder-model", "medium"
			c.reviewer.Model, c.reviewer.Effort = "reviewer-model", "high"
			cfg := &config.Config{
				Repo:     "o/r",
				Coder:    c.coder,
				Reviewer: &config.ReviewerConfig{AgentConfig: c.reviewer, MaxRounds: 2},
			}
			logger := discardLogger()
			gate := newConfiguredProviderGate(cfg.Coder, false, logger, nil)
			w := &issueWorker{cfg: cfg, logDir: "logs", slots: 2, logger: logger, gate: gate}
			issue := &github.Issue{Number: 1}
			loop := w.newReviewLoop(issue, "prompt", "dir", "branch", "url", logger)
			if loop == nil || loop.coderProvider != c.coderProvider {
				t.Fatalf("review loop fix provider: got %+v, want %q", loop, c.coderProvider)
			}

			reviewer, ok := loop.newReviewer(1).(gatedReviewer)
			if !ok || reviewer.provider != c.reviewerProvider {
				t.Fatalf("reviewer quota provider = %q, want %q", reviewer.provider, c.reviewerProvider)
			}
			r := reviewer.inner.(*runner.SubprocessReviewer)
			if r.EffectiveProvider() != c.reviewerProvider || r.Binary != c.reviewerBinary ||
				r.Model != c.reviewer.Model || r.Effort != c.reviewer.Effort {
				t.Errorf("reviewer settings = %+v", r)
			}
			if r.RunLabel != "review-issue-1-round-1" || r.LogDir != "logs" || r.Logger != logger || !r.SuppressStderr {
				t.Errorf("reviewer logging = %+v", r)
			}

			repair := w.newRepairer(issue, "prompt", "dir", "branch", logger)
			published := newPublishedRepair(cfg, "o", "r", "repo", "logs", nil, logger, gate)
			publishedRepair := published.newRepairer("dir", "spec/archive-milestone-5", "url", "archive", "prompt", logger)
			for _, repairer := range []*conflictRepairer{repair, publishedRepair} {
				if repairer.provider != c.coderProvider {
					t.Errorf("conflict resume provider = %q, want %q", repairer.provider, c.coderProvider)
				}
			}

			a := &archiveRunner{cfg: cfg, logDir: "logs", logger: logger}
			for _, run := range []struct {
				coder          runner.Coder
				label          string
				gateRole       string
				suppressStderr bool
			}{
				{w.newCoder("issue-1", logger), "issue-1", "", true},
				{loop.newCoder(1), "issue-1-review-fix-1", roleFix, true},
				{repair.newCoder(1), "issue-1-conflict-1", roleConflict, true},
				{a.newCoder("archive-milestone-5", logger), "archive-milestone-5", "", false},
				{publishedRepair.newCoder(1), "conflict-spec-archive-milestone-5-1", roleConflict, false},
			} {
				coder := run.coder
				if run.gateRole != "" {
					gated, ok := coder.(gatedCoder)
					if !ok || gated.provider != c.coderProvider || gated.role != run.gateRole {
						t.Fatalf("%s gate = %+v, want provider %q and role %q", run.label, coder, c.coderProvider, run.gateRole)
					}
					coder = gated.inner
				}
				s := coder.(*runner.SubprocessCoder)
				if s.EffectiveProvider() != c.coderProvider || s.Binary != c.coderBinary ||
					s.Model != c.coder.Model || s.Effort != c.coder.Effort {
					t.Errorf("%s coder settings = %+v", run.label, s)
				}
				if s.RunLabel != run.label || s.LogDir != "logs" || s.Logger != logger || s.SuppressStderr != run.suppressStderr {
					t.Errorf("%s coder logging = %+v", run.label, s)
				}
			}
		})
	}
}

// TestUnknownCoderProviderFailsFast checks that an unknown configured coder
// provider reaches SubprocessCoder unchanged and is rejected before spawning.
func TestUnknownCoderProviderFailsFast(t *testing.T) {
	cfg := &config.Config{Repo: "o/r", Coder: config.AgentConfig{Provider: "mystery", Binary: os.Args[0]}}
	w := &issueWorker{cfg: cfg, logger: discardLogger()}
	_, err := w.newCoder("issue-1", discardLogger()).Run(context.Background(), "p", t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "mystery") {
		t.Fatalf("Run error = %v, want unsupported provider naming mystery", err)
	}
}

// TestIssueCoderRunsConfiguredAgyHarness runs the issue coder against a fake
// agy binary and checks the agy-specific write-capable flags are used.
func TestIssueCoderRunsConfiguredAgyHarness(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test requires POSIX /bin/sh")
	}
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args.txt")
	script := filepath.Join(dir, "fake-agy")
	body := `#!/bin/sh
for arg do
 case "$arg" in
 -p=*) echo "PROMPT" >> "` + argsFile + `" ;;
 *) printf '%s\n' "$arg" >> "` + argsFile + `" ;;
 esac
done
cat <<'EOF'
{"type":"result","subtype":"success","is_error":false,"structured_output":{"status":"success","prUrl":null,"branch":"feat/issue-3-x","summary":"done"}}
EOF
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Repo: "o/r", Coder: config.AgentConfig{Provider: "agy", Binary: script}}
	w := &issueWorker{cfg: cfg, logDir: filepath.Join(dir, "logs"), slots: 2, logger: discardLogger()}
	res, err := w.newCoder("issue-3", discardLogger()).Run(context.Background(), "implement #3", dir)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Status != "success" || res.Branch == nil || *res.Branch != "feat/issue-3-x" {
		t.Fatalf("unexpected result: %+v", res)
	}
	args, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"PROMPT\n", "--mode\naccept-edits\n", "--sandbox\n"} {
		if !strings.Contains(string(args), want) {
			t.Errorf("args missing %q:\n%s", want, args)
		}
	}
	if strings.Contains(string(args), "--permission-mode") {
		t.Errorf("agy coder received claude flags:\n%s", args)
	}
}

// syncBuffer is a goroutine-safe log sink.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) lines() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.Split(strings.TrimSpace(b.buf.String()), "\n")
}

func capturePool(p *factory.Pool) (*syncBuffer, *slog.Logger) {
	buf := &syncBuffer{}
	logger := slog.New(slog.NewTextHandler(buf, nil))
	p.Logger = logger
	return buf, logger
}

// indexOf returns the index of the first line containing s, or -1.
func indexOf(lines []string, s string) int {
	for i, l := range lines {
		if strings.Contains(l, s) {
			return i
		}
	}
	return -1
}

// TestOnceExitLoggedAfterIdle checks that under --once the exit message is
// logged exactly once, after idle reconciliation, as the last pool message.
func TestOnceExitLoggedAfterIdle(t *testing.T) {
	for name, issues := range map[string][]int{"no issues": nil, "after batch": {1}} {
		t.Run(name, func(t *testing.T) {
			gh := &fakeGitHub{issues: issues}
			p := newTestPool(gh, 2, true, func(context.Context, int, github.Issue) factory.WorkResult { return factory.WorkMerged })
			p.Poll = time.Hour
			buf, logger := capturePool(p)
			p.OnIdle = func(context.Context) factory.IdleResult {
				logger.Info("idle-marker")
				return factory.IdleResult{}
			}
			var logged bool
			done := make(chan struct{})
			go func() {
				res := p.Run(context.Background())
				logged = res.Report != nil
				if logged {
					logOnceReport(logger, res.Report)
				}
				close(done)
			}()
			waitDone(t, done)

			if !logged {
				t.Error("run reported no exit message logged")
			}
			lines := buf.lines()
			idle := indexOf(lines, "idle-marker")
			exit := indexOf(lines, onceExitMessage)
			if idle < 0 || exit < 0 || exit < idle || exit != len(lines)-1 {
				t.Fatalf("idle=%d exit=%d; want exit as last line after idle:\n%s", idle, exit, strings.Join(lines, "\n"))
			}
			for i, l := range lines[:idle] {
				if strings.Contains(l, "exiting") {
					t.Errorf("line %d announces exit before idle: %s", i, l)
				}
			}
			if n := strings.Count(strings.Join(lines, "\n"), "exiting"); n != 1 {
				t.Errorf("exit announced %d times, want 1", n)
			}
		})
	}
}
