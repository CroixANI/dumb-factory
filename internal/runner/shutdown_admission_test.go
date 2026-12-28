package runner

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/testcmd"
)

func admissionLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func runAdmissionHarness(ctx context.Context, role, binary, dir string, timeout time.Duration, progress ProgressFunc, begin BeginEdits) (string, error) {
	logDir := filepath.Join(dir, "logs")
	if role == "coder" {
		coder := &SubprocessCoder{Provider: ProviderClaude, Binary: binary, LogDir: logDir, Logger: admissionLogger(),
			SuppressStderr: true, OnProgress: progress, Timeout: timeout, BeginEdits: begin}
		res, err := coder.Run(ctx, "prompt", dir)
		if res == nil {
			return "", err
		}
		return res.Status, err
	}
	reviewer := &SubprocessReviewer{Provider: ProviderClaude, Binary: binary, LogDir: logDir, Logger: admissionLogger(),
		SuppressStderr: true, OnProgress: progress}
	res, err := reviewer.Review(ctx, "prompt", dir)
	if res == nil {
		return "", err
	}
	return res.Verdict, err
}

func TestRefusedTurnStartsNoProcess(t *testing.T) {
	for _, role := range []string{"coder", "reviewer"} {
		t.Run(role, func(t *testing.T) {
			dir := t.TempDir()
			marker := filepath.Join(dir, "started")
			binary := writeFakeBinary(t, dir, "fake", "touch", marker)
			c := shutdown.New(context.Background())
			c.Stop()
			began := false
			begin := func(context.Context, string) (string, func(context.Context, []string, string) error, error) {
				began = true
				return "", nil, errors.New("unexpected host edit session")
			}
			_, err := runAdmissionHarness(c.Execution(), role, binary, dir, 0, nil, begin)
			if !shutdown.IsStopped(err) || IsNotStarted(err) {
				t.Fatalf("refused %s error = %v, want stopped by shutdown", role, err)
			}
			if _, quota := AsQuotaError(err); quota {
				t.Fatalf("refused %s reported a provider quota: %v", role, err)
			}
			if testcmd.Exists(marker) || began || testcmd.Exists(filepath.Join(dir, "logs")) {
				t.Fatalf("refused %s started work: process=%v edits=%v", role, testcmd.Exists(marker), began)
			}
		})
	}
}

func TestFirstStepDuringHostEditSetupStartsNoProcess(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "started")
	binary := writeFakeBinary(t, dir, "fake", "touch", marker)
	c := shutdown.New(context.Background())
	begin := func(context.Context, string) (string, func(context.Context, []string, string) error, error) {
		c.Stop()
		return "feat/x", func(context.Context, []string, string) error { return nil }, nil
	}
	_, err := runAdmissionHarness(c.Execution(), "coder", binary, dir, 0, nil, begin)
	if !shutdown.IsStopped(err) || IsNotStarted(err) {
		t.Fatalf("coder after a step during host edit setup = %v, want stopped by shutdown", err)
	}
	if testcmd.Exists(marker) || testcmd.Exists(filepath.Join(dir, "logs")) || c.Execution().Err() != nil {
		t.Fatalf("refused coder started a process = %v or canceled execution", testcmd.Exists(marker))
	}
}

func TestAdmittedTurnSurvivesFirstStep(t *testing.T) {
	for _, tc := range []struct{ role, result, want string }{
		{"coder", coderSuccessJSON, "success"},
		{"reviewer", reviewerSuccessJSON, VerdictApprove},
	} {
		t.Run(tc.role, func(t *testing.T) {
			dir := t.TempDir()
			binary := writeFakeBinary(t, dir, "fake", "cancel-drain")
			testcmd.Write(filepath.Join(dir, "result"), tc.result+"\n")
			c := shutdown.New(context.Background())
			var once sync.Once
			progress := func(Progress) {
				once.Do(func() {
					c.Stop()
					testcmd.Write(filepath.Join(dir, "go"), "")
				})
			}
			ctx, cancel := context.WithTimeout(c.Execution(), 30*time.Second)
			defer cancel()
			got, err := runAdmissionHarness(ctx, tc.role, binary, dir, 0, progress, nil)
			if err != nil || got != tc.want {
				t.Fatalf("admitted %s = %q, %v; want %q", tc.role, got, err, tc.want)
			}
			if !c.Stopping() || c.Execution().Err() != nil {
				t.Fatal("the first step did not happen during the turn or canceled execution")
			}
		})
	}
}

func TestAdmittedTurnKeepsItsTimeLimit(t *testing.T) {
	dir := t.TempDir()
	binary := writeFakeBinary(t, dir, "blocked", "blocked")
	c := shutdown.New(context.Background())
	var once sync.Once
	ctx, cancel := context.WithTimeout(c.Execution(), 30*time.Second)
	defer cancel()
	_, err := runAdmissionHarness(ctx, "coder", binary, dir, time.Second, func(Progress) { once.Do(func() { c.Stop() }) }, nil)
	if !c.Stopping() || ctx.Err() != nil || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "timed out after 1s") {
		t.Fatalf("stopping = %v, parent = %v, error = %v; want the coder's own 1s limit", c.Stopping(), ctx.Err(), err)
	}
}

func TestPauseAcquireEndsOnFirstStep(t *testing.T) {
	pc := NewPauseCoordinator(PauseOptions{Logger: admissionLogger()})
	p, err := pc.Acquire(context.Background(), ProviderClaude, "coder")
	if err != nil {
		t.Fatal(err)
	}
	p.Done(&QuotaError{Provider: ProviderClaude, Role: "coder", Reason: QuotaReasonUsageLimit, ResetAt: time.Now().Add(time.Hour)})
	c := shutdown.New(context.Background())
	done := make(chan error)
	go func() {
		_, err := pc.Acquire(c.Execution(), ProviderClaude, "coder")
		done <- err
	}()
	c.Stop()
	select {
	case err := <-done:
		if !shutdown.IsStopped(err) {
			t.Fatalf("acquire error = %v, want stopped by shutdown", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("quota wait did not end on the first step")
	}
	if !pc.Status(ProviderClaude).Paused {
		t.Fatal("first step changed the provider pause")
	}
}
