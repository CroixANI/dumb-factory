package acp

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

func TestOpenSessionRefusesPromptAfterFirstStep(t *testing.T) {
	c := shutdown.New(context.Background())
	ctx, cancel := context.WithTimeout(c.Execution(), 10*time.Second)
	defer cancel()
	s, cmd, err := openTestSession(ctx, t, "reuse", &Report{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.close() }()
	if err := s.prompt(ctx, "1", nil, &Report{}); err != nil {
		t.Fatal(err)
	}
	c.Stop()
	if err := s.prompt(ctx, "2", nil, &Report{}); !shutdown.IsStopped(err) {
		t.Fatalf("prompt after the first step = %v, want stopped by shutdown", err)
	}
	if got := testcmd.Read(filepath.Join(cmd.Dir, "prompt")); got != "1" {
		t.Fatalf("peer received prompt %q after the first step", got)
	}
	if err := s.close(); err != nil || ctx.Err() != nil {
		t.Fatalf("open session after a refused prompt: close = %v, context = %v", err, ctx.Err())
	}
}

func TestFirstStepDuringSessionStartRefusesPrompt(t *testing.T) {
	c := shutdown.New(context.Background())
	ctx, cancel := context.WithTimeout(c.Execution(), 10*time.Second)
	defer cancel()
	a := fixture(t.TempDir())
	a.Binary = testcmd.Install(t, filepath.Join(a.Dir, "agy"), "session", "reuse")
	launched := 0
	launch := func(ctx context.Context, a Attempt, args ...string) (*exec.Cmd, error) {
		launched++
		c.Stop()
		return NativeCommand(ctx, a, args...)
	}
	if err := run(ctx, a, reviewPolicy, launch, nil, &Report{}); !shutdown.IsStopped(err) {
		t.Fatalf("turn after a step during session start = %v, want stopped by shutdown", err)
	}
	if launched != 1 || testcmd.Exists(filepath.Join(a.Dir, "prompt")) || ctx.Err() != nil {
		t.Fatalf("launches = %d, prompt sent = %v, context = %v", launched, testcmd.Exists(filepath.Join(a.Dir, "prompt")), ctx.Err())
	}
}

func TestRefusedACPTurnLaunchesNothing(t *testing.T) {
	c := shutdown.New(context.Background())
	c.Stop()
	launched := false
	launch := func(context.Context, Attempt, ...string) (*exec.Cmd, error) {
		launched = true
		return nil, errors.New("unexpected ACP launch")
	}
	a := fixture(t.TempDir())
	if err := Run(c.Execution(), a, launch); !shutdown.IsStopped(err) {
		t.Fatalf("review run = %v, want stopped by shutdown", err)
	}
	_, report, err := ReviewMeasured(c.Execution(), t.TempDir(), store.AttemptScope{Role: "reviewer", Head: a.Head}, a, launch, nil)
	if !shutdown.IsStopped(err) || report.Attempt.AttemptID != "" {
		t.Fatalf("review = %v, report %+v, want stopped before an attempt", err, report.Attempt)
	}
	began := false
	begin := func(context.Context, string) (string, func(context.Context, []string, string) error, error) {
		began = true
		return "", nil, errors.New("unexpected host edit session")
	}
	session := NewCoderSession(t.TempDir(), store.AttemptScope{Role: "coder", Edit: true}, a, launch)
	if _, _, err := session.Code(c.Execution(), "prompt", begin); !shutdown.IsStopped(err) {
		t.Fatalf("coder turn = %v, want stopped by shutdown", err)
	}
	if launched || began {
		t.Fatalf("refused turn launched ACP = %v, began edits = %v", launched, began)
	}
}
