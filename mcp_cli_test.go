package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/store"
)

func TestMCPChild(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses Linux state paths and shell stubs")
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
		writeStartupStub(t, cwd, name, "echo called >> calls; exit 1")
	}
	const ping = `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	const call = `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}},"name":"submit_review","arguments":{"verdict":"approve","summary":"first","comments":[]}}}`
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
			exchange(ping, 1) // Child has bound the attempt, and stdin stays open.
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

// Leave stderr full and unread while the client exchanges protocol messages.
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
