package delivery

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

func TestCommandTimeTelemetryKeepsCommandTextInPrivateTranscript(t *testing.T) {
	requireProcessTier(t)
	const command = "go test ./private-command-marker"
	const diagnostic = "provider authentication failed"
	prefix := `{"type":"error","message":"` + diagnostic + `","padding":"` + strings.Repeat("x", 400) + `"}` + "\n"
	start := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"c1","name":"Bash","input":{"command":"` + command + `"}}]}}`
	end := `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"c1"}]}}`
	dir := t.TempDir()
	binary := testcmd.Install(t, filepath.Join(dir, "claude"), "failed-agent", prefix+start+"\n"+end+"\n")
	env := startTeleEnv(t, 1, nil)
	tr := env.tele.beginIssue(1, &github.Issue{Number: 52})
	ctx := withTrace(context.Background(), tr)
	logDir := filepath.Join(dir, "logs")
	coder := &runner.SubprocessCoder{Provider: "claude", Binary: binary, LogDir: logDir, Logger: env.logger, SuppressStderr: true}
	if _, err := tracedCoderRun(ctx, coder, roleImplementation, "claude", "p", dir); err == nil {
		t.Fatal("expected coder exit error")
	} else {
		workError(env.logger, "coder run failed", err)
	}
	reviewer := &runner.SubprocessReviewer{Provider: "claude", Binary: binary, LogDir: logDir, Logger: env.logger, SuppressStderr: true}
	if _, err := tracedReviewerRun(withRound(ctx, 1), reviewer, "claude", "p", dir); err == nil {
		t.Fatal("expected reviewer exit error")
	} else {
		workError(env.logger, "reviewer failed", err)
	}
	tr.finishIssue(ResultFailed)

	run := runForIssue(t, env.runs(), 52)
	if len(run.Steps) != 2 {
		t.Fatalf("steps = %+v", run.Steps)
	}
	for _, step := range run.Steps {
		ct := step.CommandTime
		if ct == nil || ct.TestCommands != 1 || ct.Partial || ct.ChecksMS != 0 || ct.OtherMS != 0 {
			t.Errorf("%s command time = %+v", stepSummary(step), ct)
		}
		transcript, err := os.ReadFile(step.LogFile)
		if err != nil || !strings.Contains(string(transcript), start+"\n"+end) {
			t.Errorf("private transcript %q lost command records: %v", step.LogFile, err)
		}
	}
	runDir, err := env.store().RunDir(run.RunID)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{store.SummaryFileName, store.EventsFileName} {
		data, err := os.ReadFile(filepath.Join(runDir, file))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), command) || !strings.Contains(string(data), `"command_time"`) {
			t.Errorf("%s should contain the measurement and omit the command", file)
		}
	}
	if logs := logText(env.logs); !strings.Contains(logs, diagnostic) || strings.Contains(logs, command) {
		t.Error("structured logs should contain the error from the stdout snippet and omit the command beyond it")
	}
}
