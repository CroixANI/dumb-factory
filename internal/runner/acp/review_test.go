package acp

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

func peerReview(mode string) *runner.ReviewResult {
	if mode == "uninspected" || mode == "approved" {
		return &runner.ReviewResult{Verdict: runner.VerdictApprove, Summary: "typed", Comments: []runner.ReviewComment{}}
	}
	verdict := runner.VerdictRequestChanges
	if mode == "rejected" {
		verdict = runner.VerdictApprove
	}
	return &runner.ReviewResult{Verdict: verdict, Summary: "typed", Comments: []runner.ReviewComment{
		{File: "load.go", Line: 7, Severity: "major", Comment: "milliseconds passed as seconds"},
		{File: "window.go", Line: 5, Severity: "minor", Comment: "end must be exclusive"},
	}}
}

type testInventory struct {
	mode          string
	verifications int
}

func (i testInventory) MatchesOutput(_ context.Context, _ Read, observed string) bool {
	return observed == "full diff"
}
func (i testInventory) RequiredReads() []Read {
	return []Read{{From: strings.Repeat("b", 40), To: strings.Repeat("a", 40), Path: "a.go"}}
}
func (i *testInventory) Verify(context.Context, store.AttemptScope, Attempt) error {
	i.verifications++
	if i.mode == "stale" && i.verifications == 2 {
		return errors.New("stale head")
	}
	return nil
}

func TestScopedReview(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, store.DirPerm); err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := fixture(dir)
	scope := store.AttemptScope{Repository: "owner/repo", Issue: 7, Run: "run-1", Role: "reviewer", Round: 2, Base: strings.Repeat("c", 40), Head: a.Head}
	seen := map[string]bool{}
	const blocked = "unexpected"
	for _, mode := range []string{"quota", "missing", "invalid", "exit", "incomplete", "denied", "rejected", "rejected cleanup", "cleanup", "ok", "twice", "late", "stale", "uninspected", "approved"} {
		t.Run(mode, func(t *testing.T) {
			var attemptDir string
			got, report, err := ReviewMeasured(context.Background(), root, scope, a, func(_ context.Context, turn Attempt, _ ...string) (*exec.Cmd, error) {
				server := turn.Server
				id := strings.TrimPrefix(server.Name, "review-")
				attemptDir = filepath.Join(root, "attempt-"+id)
				exe, err := os.Executable()
				if err != nil {
					t.Fatal(err)
				}
				want := []string{"mcp", "--repo", "owner/repo", "--issue", "7", "--run", "run-1", "--role", "reviewer", "--round", "2", "--base", scope.Base, "--head", a.Head, "--attempt", id, "--attempt-dir", attemptDir}
				if seen[id] || server.Command != exe || len(server.Env) != 0 || !slices.Equal(server.Args, want) {
					t.Fatalf("unexpected server %+v", server)
				}
				seen[id] = true
				if strings.HasSuffix(mode, "cleanup") {
					if err := os.WriteFile(filepath.Join(attemptDir, blocked), nil, 0600); err != nil {
						t.Fatal(err)
					}
				}
				scopeJSON, err := json.Marshal(scope)
				if err != nil {
					t.Fatal(err)
				}
				raw, err := json.Marshal(server)
				if err != nil {
					t.Fatal(err)
				}
				cmd := exec.Command(os.Args[0], "-test.run=^TestFakePeer$")
				cmd.Dir = dir
				cmd.Env = append(os.Environ(), "ACP_TEST_PEER="+strings.TrimSuffix(mode, " cleanup"), "ACP_TEST_SCOPE="+string(scopeJSON), "ACP_TEST_SERVER="+string(raw), "GORACE=atexit_sleep_ms=0")
				return cmd, nil
			}, &testInventory{mode: mode})
			if report.Attempt.AttemptID == "" || report.Attempt.SessionID == "" || report.Attempt.Version != "1.6.1" || report.Model != "test" || report.Attempt.Effort != "high" {
				t.Fatalf("unexpected report %+v", report)
			}
			if mode == "incomplete" {
				if report.Metrics.CostUSD == nil || *report.Metrics.CostUSD != 0 {
					t.Fatal("missing measured zero cost")
				}
			} else if report.Metrics.CostUSD != nil {
				t.Fatal("invented cost")
			}
			if (report.Attempt.FailurePhase == "") != (err == nil) {
				t.Fatalf("failure phase %q for %v", report.Attempt.FailurePhase, err)
			}
			switch mode {
			case "approved", "uninspected":
				if report.Attempt.ToolsCompleted != 2 || report.Attempt.ToolsFailed != 0 {
					t.Fatalf("tool outcomes: %+v", report.Attempt)
				}
			case "ok":
				if report.Attempt.ToolsCompleted != 1 || report.Attempt.ToolsFailed != 1 {
					t.Fatalf("tool outcomes: %+v", report.Attempt)
				}
			case "invalid", "missing":
				if report.Attempt.ToolsCompleted != 0 {
					t.Fatal("counted an unverified submission")
				}
			}
			switch mode {
			case "quota":
				if report.Metrics.InputTokens == nil || *report.Metrics.InputTokens != 5 || report.Metrics.OutputTokens != nil {
					t.Fatalf("partial usage: %+v", report.Metrics)
				}
			case "approved", "exit", "incomplete", "stale":
				if report.Metrics.InputTokens == nil || *report.Metrics.InputTokens != 8 || report.Metrics.OutputTokens == nil || *report.Metrics.OutputTokens != 0 || report.Attempt.TotalTokens == nil || *report.Attempt.TotalTokens != 12 || report.Attempt.Allowed != 2 || report.Attempt.TurnID == "" ||
					report.Metrics.ReasoningTokens == nil || *report.Metrics.ReasoningTokens != 2 || report.Metrics.CacheReadTokens != nil || report.Metrics.CacheWriteTokens != nil {
					t.Fatalf("terminal report: %+v", report)
				}
			case "denied":
				if report.Attempt.Denied != 1 {
					t.Fatalf("permissions: %+v", report.Attempt)
				}
			}
			if mode == "approved" {
				if err != nil || got == nil || got.Verdict != runner.VerdictApprove {
					t.Fatalf("approval: %+v, %v", got, err)
				}
			} else if mode == "ok" {
				if err != nil || got == nil || got.Summary != "typed" || !slices.Equal(got.Comments, peerReview(mode).Comments) {
					t.Fatalf("result %+v, %v", got, err)
				}
				t.Run("headless coder handles changes", func(t *testing.T) {

					bin := testcmd.Install(t, filepath.Join(t.TempDir(), "claude"), "headless")

					coder := runner.SubprocessCoder{Binary: bin}
					fixed, err := coder.Run(context.Background(), got.Summary, dir)
					if err != nil || fixed.Summary != "fixed" {
						t.Fatalf("headless fix: %+v, %v", fixed, err)
					}
				})
			} else if got != nil || err == nil {
				t.Fatalf("unexpected result %+v, %v", got, err)
			}
			if _, ok := runner.AsQuotaError(err); ok != (mode == "quota") {
				t.Fatalf("quota classification: %v", err)
			}
			if runner.IsRejectedAnswer(err) != (mode == "rejected") {
				t.Fatalf("rejected answer classification: %v", err)
			}
			if mode == "uninspected" && !strings.Contains(err.Error(), "incomplete ACP inspection") {
				t.Fatal(err)
			}
			if mode == "stale" && err.Error() != "stale head" {
				t.Fatal(err)
			}
			if mode == "twice" && !errors.Is(err, errDenied) {
				t.Fatal(err)
			}
			if mode == "late" && !strings.Contains(err.Error(), "missing completed ACP submission") {
				t.Fatal(err)
			}
			if mode == "exit" {
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 3 {
					t.Fatalf("shutdown: %v", err)
				}
			}
			if mode == "denied" && !errors.Is(err, errDenied) {
				t.Fatalf("denial: %v", err)
			}
			if mode == "rejected cleanup" && (!errors.Is(err, errDenied) || !strings.Contains(err.Error(), "invalid review submission") || !strings.Contains(err.Error(), attemptDir)) {
				t.Fatalf("the error hides the rejection or the cleanup failure: %v", err)
			}
			if strings.HasSuffix(mode, "cleanup") {
				if _, err := os.Stat(filepath.Join(attemptDir, blocked)); err != nil {
					t.Fatalf("cleanup did not fail: %v", err)
				}
			} else {
				if _, err := os.Stat(attemptDir); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("attempt cleanup: %v", err)
				}
			}
		})
	}
}

func TestReviewGateRejectsInvalidSeverity(t *testing.T) {
	for _, tc := range []struct{ verdict, severity string }{{"request_changes", "high"}, {"approve", "minor"}} {
		result := peerReview("ok")
		result.Verdict, result.Comments[0].Severity = tc.verdict, tc.severity
		raw, err := json.Marshal(object{"arguments": result})
		if err != nil {
			t.Fatal(err)
		}
		tool, err := runner.SubmissionToolForRole("reviewer")
		if err != nil {
			t.Fatal(err)
		}
		gate := reviewGate{submissionGate: submissionGate{tool: tool}}
		if gate.authorize(toolCall{ToolCallID: "submit", RawInput: raw}) {
			t.Fatalf("accepted %s with %s", tc.verdict, tc.severity)
		}
		if gate.rejected == nil || runner.IsRejectedAnswer(gate.rejected) {
			t.Fatalf("a parse error of a submission is already classified: %v", gate.rejected)
		}
		if err := gate.finish(errDenied); !runner.IsRejectedAnswer(err) {
			t.Fatalf("a denied invalid submission is not a rejected answer: %v", err)
		}
		if err := gate.finish(errors.New("connection lost")); runner.IsRejectedAnswer(err) {
			t.Fatalf("another failure is a rejected answer: %v", err)
		}
	}
}
