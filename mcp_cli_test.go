package main

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

//go:embed testdata/submit-review.json
var submitReviewJSON string

func TestMCPChild(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses Linux state paths")
	}
	bin := filepath.Join(t.TempDir(), "dumb-factory")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	scope := store.AttemptScope{Repository: "o/r", Issue: 1, Run: "run-1", Role: "reviewer",
		Round: 1, Base: strings.Repeat("a", 40), Head: strings.Repeat("b", 40)}
	state, cwd := t.TempDir(), t.TempDir()
	lock, err := store.AcquireRepoLock(state, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Release() }()
	for _, name := range []string{"git", "gh", "claude"} {
		testcmd.Install(t, filepath.Join(cwd, name), "record", "calls", "called")
	}
	const ping = `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	call := submitReviewJSON
	for _, mode := range []string{"submit", "late", "cancel", "unknown flag", "positional argument", "wrong issue", "missing scope"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			if err := os.Chmod(root, store.DirPerm); err != nil {
				t.Fatal(err)
			}
			attempt, err := store.NewAttempt(root, scope)
			if err != nil {
				t.Fatal(err)
			}
			args := []string{"mcp", "--repo", scope.Repository, "--run", scope.Run, "--role", scope.Role,
				"--attempt", attempt.ID(), "--attempt-dir", attempt.Dir(), "--base", scope.Base,
				"--head", scope.Head, "--round", "1", "--issue", "1"}
			switch mode {
			case "unknown flag":
				args = append(args, "--once")
			case "positional argument":
				args = append(args, "extra")
			case "wrong issue":
				args[len(args)-1] = "2"
			case "missing scope":
				args = []string{"mcp", "--issue", "1"}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, bin, args...)
			cmd.Dir = cwd
			cmd.Env = append(os.Environ(), "XDG_STATE_HOME="+state, "PATH="+cwd)
			var diagnostics bytes.Buffer
			cmd.Stderr = &diagnostics
			if mode == "submit" {
				cmd.Stderr = saturatedPipe(t)
			}
			switch mode {
			case "unknown flag", "positional argument", "wrong issue", "missing scope":
				cmd.Stdin = strings.NewReader(call + "\n")
				out, err := cmd.Output()
				if err == nil || ctx.Err() != nil || len(out) != 0 || diagnostics.Len() == 0 {
					t.Fatalf("bad context: exit %v, stdout %q, stderr %q", err, out, &diagnostics)
				}
				assertMissingSubmission(t, attempt)
				return
			}
			in, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			out, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if cmd.ProcessState == nil {
					_ = cmd.Process.Kill()
					_ = cmd.Wait()
				}
			})
			reader := bufio.NewReader(out)
			exchange := func(request string, wantID int) map[string]json.RawMessage {
				t.Helper()
				if _, err := io.WriteString(in, request+"\n"); err != nil {
					t.Fatal(err)
				}
				line, err := reader.ReadBytes('\n')
				var reply struct {
					JSONRPC string
					ID      int
					Result  map[string]json.RawMessage
				}
				if err != nil || json.Unmarshal(line, &reply) != nil || reply.JSONRPC != "2.0" || reply.ID != wantID || reply.Result == nil {
					t.Fatalf("invalid reply: %q, %v", line, err)
				}
				return reply.Result
			}
			exchange(ping, 1)
			switch mode {
			case "submit":
				if string(exchange(call, 2)["isError"]) != "false" ||
					string(exchange(strings.Replace(call, "first", "second", 1), 2)["isError"]) != "true" {
					t.Fatal("expected only the first submission to succeed")
				}
			case "late":
				if err := attempt.Cleanup(); err != nil {
					t.Fatal(err)
				}
				if string(exchange(call, 2)["isError"]) != "true" {
					t.Fatal("accepted submission after cleanup")
				}
			case "cancel":
				cancel()
				if err := cmd.Wait(); err == nil {
					t.Fatal("child survived cancellation")
				}
				assertMissingSubmission(t, attempt)
				return
			}
			if err := in.Close(); err != nil {
				t.Fatal(err)
			}
			tail, err := io.ReadAll(reader)
			if err != nil || len(tail) != 0 {
				t.Fatalf("extra stdout: %q, %v", tail, err)
			}
			if err := cmd.Wait(); err != nil {
				t.Fatal(err)
			}
			if mode == "submit" {
				got, err := attempt.Consume()
				if err != nil || got.Review == nil || got.Review.Summary != "first" {
					t.Fatalf("consume: %+v, %v", got, err)
				}
			} else if _, err := os.Stat(attempt.Dir()); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("late write recreated attempt", err)
			}
		})
	}
	if _, err := os.Stat(filepath.Join(cwd, "calls")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unexpected startup command", err)
	}
}

func assertMissingSubmission(t *testing.T, a *store.Attempt) {
	t.Helper()
	if _, err := a.Consume(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected missing result: %v", err)
	}
}

func saturatedPipe(t *testing.T) *os.File {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close(); _ = w.Close() })
	if err := w.SetWriteDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(make([]byte, 4<<20)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("expected backpressure: %v", err)
	}
	return w
}

func TestMCPEditEndpoint(t *testing.T) {
	const params = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}`
	const list = `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{` + params + `}}`
	const callPrefix = `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{` + params + `,"name":"submit_result"`
	const call = callPrefix + `,"arguments":{"status":"success","branch":"work/edit","prUrl":null,"prTitle":null,"prBody":null,"summary":"done","files":["main.go"]}}}`
	for _, tc := range []struct {
		name       string
		calls      []string
		toolErrors []bool
	}{
		{"complete", []string{call}, []bool{false}},
		{"duplicate key", []string{call, strings.Replace(call, `"status":`, `"status":"failed","status":`, 1)}, []bool{false, true}},
		{"missing arguments", []string{callPrefix + "}}", call}, []bool{true, true}},
		{"non-object arguments", []string{callPrefix + `,"arguments":[]}}`, call}, []bool{true, true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(root, store.DirPerm); err != nil {
				t.Fatal(err)
			}
			scope := store.AttemptScope{Repository: "o/r", Issue: 1, Run: "run", Role: "coder", Edit: true}
			attempt, err := store.NewAttempt(root, scope)
			if err != nil {
				t.Fatal(err)
			}
			args := []string{"--repo", "o/r", "--issue", "1", "--run", "run", "--role", "coder", "--edit",
				"--attempt", attempt.ID(), "--attempt-dir", attempt.Dir()}
			frames := append([]string{list}, tc.calls...)
			var out, diagnostics bytes.Buffer
			if code := runMCP(args, strings.NewReader(strings.Join(frames, "\n")+"\n"), &out, &diagnostics); code != exitOK {
				t.Fatalf("mcp exited with %d: %s", code, &diagnostics)
			}
			var discovery struct {
				Result struct {
					Tools []struct {
						Name        string
						InputSchema json.RawMessage
					}
				}
			}
			decoder := json.NewDecoder(&out)
			if err := decoder.Decode(&discovery); err != nil {
				t.Fatal(err)
			}
			tools := discovery.Result.Tools
			if len(tools) != 1 || tools[0].Name != "submit_result" || !bytes.Equal(tools[0].InputSchema, runner.EditSubmissionTool().InputSchema()) {
				t.Fatal("wrong coder edit tool or schema")
			}
			for i, want := range tc.toolErrors {
				var reply struct {
					Result struct {
						IsError *bool
					}
				}
				if err := decoder.Decode(&reply); err != nil || reply.Result.IsError == nil || *reply.Result.IsError != want {
					t.Fatalf("call %d: expected isError=%v, got %+v, %v", i+1, want, reply, err)
				}
			}
			got, err := attempt.Consume()
			if slices.Contains(tc.toolErrors, true) {
				if err == nil || got.Coder != nil {
					t.Fatal("accepted edits after ambiguous submission")
				}
			} else if err != nil || got.Coder == nil || !slices.Equal(got.Coder.Files, []string{"main.go"}) {
				t.Fatalf("unexpected edit result %+v, %v", got.Coder, err)
			}
		})
	}
}

func TestMCPCoderSessionRoutesOnlyTheNamedAttempt(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, store.DirPerm); err != nil {
		t.Fatal(err)
	}
	dir, err := store.NewCoderSessionDir(root)
	if err != nil {
		t.Fatal(err)
	}
	scope := store.AttemptScope{Repository: "o/r", Issue: 7, Run: "test", Role: "coder", Edit: true}
	args := []string{"--repo", "o/r", "--issue", "7", "--run", "test", "--role", "coder", "--edit", "--coder-session-dir", dir}
	call := func(id string, wantError bool) {
		t.Helper()
		frame := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}},"name":"submit_result","arguments":{"attempt":"` + id + `","result":{"files":[],"status":"failed","branch":null,"prUrl":null,"prTitle":null,"prBody":null,"summary":"stopped"}}}}`
		var out, diagnostics bytes.Buffer
		if code := runMCP(args, strings.NewReader(frame+"\n"), &out, &diagnostics); code != exitOK {
			t.Fatalf("mcp exited with %d: %s", code, &diagnostics)
		}
		var reply struct{ Result struct{ IsError *bool } }
		if err := json.Unmarshal(out.Bytes(), &reply); err != nil || reply.Result.IsError == nil || *reply.Result.IsError != wantError {
			t.Fatalf("unexpected MCP response %s", out.Bytes())
		}
	}
	var previous string
	for turn := 0; turn < 2; turn++ {
		a, err := store.NewAttempt(dir, scope)
		if err != nil {
			t.Fatal(err)
		}
		if previous != "" {
			call(previous, true)
		}
		call(a.ID(), false)
		sub, err := a.Consume()
		if err != nil || sub.Coder.Status != "failed" {
			t.Fatalf("turn result %+v: %v", sub, err)
		}
		previous = a.ID()
	}
	call(previous, true)
}
