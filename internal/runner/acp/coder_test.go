package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

const editBranch = "work/issue-353"

func runEditTurn(cmd testcmd.Command, server MCPServer, prompt frame, send func(object), read func(string) frame, decision func(string, string)) int {
	mode := cmd.Data[0]
	args := testcmd.Command{Args: server.Args}
	id := args.Option("--attempt")
	scope := store.AttemptScope{Repository: "owner/repo", Issue: 353, Run: "run-1", Role: "coder", Edit: true}
	dir := args.Option("--attempt-dir")
	if !slices.Equal(args.Args, []string{"mcp", "--repo", scope.Repository, "--issue", "353", "--run", scope.Run, "--role", "coder", "--edit", "--attempt", id, "--attempt-dir", dir}) ||
		server.Name != "coder-"+id || !bytes.Contains(prompt.Params, []byte(server.Name)) || !bytes.Contains(prompt.Params, []byte(editBranch)) {
		return 3
	}
	endpoint, err := store.OpenSubmissionEndpoint(dir, id, scope)
	testcmd.Must(err)
	testcmd.Write("new.go", "private edit content")
	payload := object{"files": []string{"new.go"}, "status": "success", "summary": "private summary", "prTitle": "Edit new.go", "prBody": nil, "prUrl": nil, "branch": editBranch}
	if mode == "failed-result" {
		payload["files"], payload["status"] = []string{}, "failed"
	}
	if mode == "branch" {
		payload["branch"] = "other"
	}
	input := object{"ServerName": server.Name, "ToolName": "submit_result", "Arguments": payload}
	call := object{"kind": "execute", "name": "call_mcp_tool", "args": input, "rawInput": input, "toolCallId": "submit"}
	if mode == "wrong-server" {
		input["ServerName"] = "previous-attempt"
	}
	if mode == "invalid" {
		payload["extra"] = true
	}
	request := func() {
		send(object{"id": "submit", "method": "session/request_permission", "params": object{"sessionId": "coder", "toolCall": call, "options": []object{
			{"kind": "allow_once", "optionId": "yes"}, {"kind": "reject_once", "optionId": "no"},
		}}})
	}
	if mode != "missing" {
		request()
		if mode == "invalid" || mode == "wrong-server" {
			decision("submit", "no")
			read("session/cancel")
			return 0
		}
		decision("submit", "yes")
		if mode == "mismatch-result" {
			payload["files"] = []string{"another.go"}
		}
		raw, err := json.Marshal(payload)
		testcmd.Must(err)
		testcmd.Must(endpoint.Submit(raw))
		if mode != "unconfirmed-result" {
			send(object{"method": "session/update", "params": object{"sessionId": "coder", "update": object{"sessionUpdate": "tool_call_update", "toolCallId": "submit", "status": "completed"}}})
		}
		if mode == "duplicate" {
			request()
			decision("submit", "no")
		}
	}
	stop := "end_turn"
	switch mode {
	case "duplicate", "mismatch-result":
		read("session/cancel")
		return 0
	case "incomplete":
		stop = "max_tokens"
	case "quota", "unverified-quota":
		code := 429
		if mode == "unverified-quota" {
			code = 500
		}
		send(object{"id": prompt.ID, "error": object{"code": -32603, "message": "private quota failure", "data": object{
			"usage": object{"inputTokens": 7}, "error": object{"code": code, "status": "RESOURCE_EXHAUSTED",
				"details": []object{{"@type": "type.googleapis.com/google.rpc.QuotaFailure", "violations": []object{{"subject": "private account"}}}}},
		}}})
		read("session/cancel")
		return 0
	case "cancel":
		testcmd.Write(cmd.File("ready"), "submitted")
		read("session/cancel")
		return 0
	}
	send(object{"id": prompt.ID, "result": object{"stopReason": stop, "turnId": "private turn id", "usage": object{"outputTokens": 5}}})
	if mode == "exit" {
		return 4
	}
	if mode == "missing" || mode == "unconfirmed-result" || mode == "incomplete" {
		read("session/cancel")
	}
	return 0
}

func TestScopedCoderTurn(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, store.DirPerm); err != nil {
		t.Fatal(err)
	}
	scope := store.AttemptScope{Repository: "owner/repo", Issue: 353, Run: "run-1", Role: "coder", Edit: true}
	seen := map[string]bool{}
	for _, mode := range []string{"ok", "missing", "incomplete", "failed-result", "quota", "unverified-quota", "unconfirmed-result", "duplicate", "wrong-server", "invalid", "mismatch-result", "exit", "cancel", "branch", "stale-head"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			a := Attempt{Dir: t.TempDir(), Assignment: "private assignment", SkillDigest: "private / digest"}
			a.Binary = testcmd.Install(t, filepath.Join(t.TempDir(), "agy"), "edit-turn", mode)
			if mode == "cancel" {
				go func() {
					for !testcmd.Exists(filepath.Join(filepath.Dir(a.Binary), "ready")) {
						select {
						case <-ctx.Done():
							return
						case <-time.After(5 * time.Millisecond):
						}
					}
					cancel()
				}()
			}
			begun := false
			commits := 0
			var child *exec.Cmd
			launch := func(ctx context.Context, turn Attempt, args ...string) (*exec.Cmd, error) {
				if !begun {
					t.Fatal("launched before host verified checkout")
				}
				var err error
				child, err = NativeCommand(ctx, turn, args...)
				return child, err
			}
			begin := func(_ context.Context, dir string) (string, func(context.Context, []string, string) error, error) {
				if dir != a.Dir {
					t.Fatalf("unexpected checkout %q", dir)
				}
				begun = true
				return editBranch, func(_ context.Context, files []string, title string) error {
					commits++
					entries, err := os.ReadDir(root)
					if err != nil || len(entries) != 0 || !slices.Equal(files, []string{"new.go"}) || title != "Edit new.go" || child.ProcessState == nil {
						t.Fatalf("premature or incorrect handoff: %v, %q, %v, %v", files, title, entries, err)
					}
					if mode == "stale-head" {
						return errors.New("edit head changed")
					}
					return nil
				}, nil
			}
			result, report, err := CodeMeasured(ctx, root, scope, a, launch, begin)
			wantResult := mode == "ok" || mode == "failed-result"
			if (err == nil) != wantResult || (result != nil) != wantResult || (report.Attempt.FailurePhase == "") != wantResult {
				t.Fatalf("result %+v, report %+v, error %v", result, report, err)
			}
			if child == nil || child.ProcessState == nil || testcmd.Read(filepath.Join(a.Dir, "new.go")) != "private edit content" {
				t.Fatal("peer or edits lost")
			}
			if child.ProcessState.Success() != (mode != "exit") {
				t.Fatalf("unexpected peer exit: %v", child.ProcessState)
			}
			if (mode == "duplicate" || mode == "wrong-server" || mode == "invalid") && !errors.Is(err, errDenied) {
				t.Fatalf("expected permission denial: %v", err)
			}
			if (mode == "ok" || mode == "stale-head") != (commits == 1) || commits > 1 {
				t.Fatalf("commit calls %d", commits)
			}
			if wantResult && (report.Attempt.Allowed != 2 || report.Attempt.ToolsCompleted != 1 || result.Metrics.OutputTokens == nil ||
				*result.Metrics.OutputTokens != 5 || report.Attempt.TurnID != correlationID("private turn id") || (result.Status == "success") != (mode == "ok")) {
				t.Fatalf("handoff %+v, report %+v", result, report)
			}
			q, quota := runner.AsQuotaError(err)
			if quota != (mode == "quota") || (quota && (q.Role != "coder" || q.Model != "test" || q.Provider != runner.ProviderAntigravity || report.Metrics.InputTokens == nil || *report.Metrics.InputTokens != 7)) {
				t.Fatalf("quota classification: %v, %+v", err, report)
			}
			if mode == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			entries, readErr := os.ReadDir(root)
			if readErr != nil || len(entries) != 0 {
				t.Fatalf("attempt cleanup: %v, %v", entries, readErr)
			}
			id := report.Attempt.AttemptID
			raw, encErr := json.Marshal(report)
			if encErr != nil || strings.Contains(string(raw), "private") || len(id) != 32 || seen[id] ||
				report.Attempt.Continuation != "fresh" || report.Attempt.SessionID != correlationID("coder") || report.Attempt.PromptBytes <= len(a.Assignment) {
				t.Fatalf("unexpected attempt telemetry: %s, %v", raw, encErr)
			}
			seen[id] = true
		})
	}
}

func TestCoderCheckoutReplacedDuringPreparation(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, store.DirPerm); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "issue")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	scope := store.AttemptScope{Repository: "owner/repo", Issue: 353, Run: "run-1", Role: "coder", Edit: true}
	begin := func(context.Context, string) (string, func(context.Context, []string, string) error, error) {
		if err := os.Rename(dir, dir+"-old"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		return editBranch, func(context.Context, []string, string) error {
			t.Fatal("committed in a replaced checkout")
			return nil
		}, nil
	}
	result, _, err := CodeMeasured(context.Background(), root, scope, Attempt{Dir: dir, Assignment: "Edit new.go"}, func(context.Context, Attempt, ...string) (*exec.Cmd, error) {
		t.Fatal("launched in a replaced checkout")
		return nil, nil
	}, begin)
	entries, readErr := os.ReadDir(root)
	if result != nil || err == nil || readErr != nil || len(entries) != 0 {
		t.Fatalf("replaced checkout: %+v, %v, %v, %v", result, err, entries, readErr)
	}
}
