package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"dumb-factory/internal/store"
)

func fixture(dir string) Attempt {
	return Attempt{
		Dir: dir, Assignment: "Inspect the pinned revisions.",
		Head: strings.Repeat("a", 40), MergeBase: strings.Repeat("b", 40),
		Paths: map[string]bool{"a.go": true}, Model: "test", Effort: "high",
		Server: MCPServer{Name: "attempt-7", Command: filepath.Join(dir, "mcp"), Args: []string{"serve", "reviewer"}, Env: []EnvVar{}},
	}
}

func diffArgs(a Attempt) []string {
	return strings.Fields("git --no-pager --no-optional-locks --no-replace-objects --no-lazy-fetch --literal-pathspecs -c core.fsmonitor=false diff --no-ext-diff --no-textconv --no-renames --ignore-submodules=all " + a.MergeBase + " " + a.Head + " -- a.go")
}

func TestFakePeer(t *testing.T) {
	mode := os.Getenv("ACP_TEST_PEER")
	if mode == "" {
		return
	}
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	a := fixture(dir)
	if server := os.Getenv("ACP_TEST_SERVER"); server != "" {
		if err := json.Unmarshal([]byte(server), &a.Server); err != nil {
			t.Fatal(err)
		}
	}
	in := json.NewDecoder(os.Stdin)
	out := json.NewEncoder(os.Stdout)
	send := func(o object) {
		o["jsonrpc"] = "2.0"
		if err := out.Encode(o); err != nil {
			t.Fatal(err)
		}
	}
	receive := func(method string) frame {
		var f frame
		if err := in.Decode(&f); err != nil || f.JSONRPC != "2.0" || f.Method != method {
			t.Fatalf("expected %s, got %+v (%v)", method, f, err)
		}
		return f
	}
	check := func(raw json.RawMessage, want any) {
		var got, expected any
		encoded, err := json.Marshal(want)
		if err != nil || json.Unmarshal(raw, &got) != nil || json.Unmarshal(encoded, &expected) != nil || !reflect.DeepEqual(got, expected) {
			t.Fatalf("got %s, want %s", raw, encoded)
		}
	}
	reply := func(f frame, result object) { send(object{"id": f.ID, "result": result}) }
	f := receive("initialize")
	check(f.Params, object{"protocolVersion": 1, "clientCapabilities": object{}})
	if mode == "malformed" || mode == "oversized" || mode == "duplicate" {
		line := "{"
		if mode == "duplicate" {
			line = `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":0,"protocolVersion":1}}`
		}
		if mode == "oversized" {
			line = strings.Repeat("x", maxFrame+1)
		}
		_, _ = fmt.Fprintln(os.Stdout, line)
		os.Exit(0)
	}
	reply(f, object{"protocolVersion": 1, "agentInfo": object{"version": "1.6.1"}})
	f = receive("session/new")
	check(f.Params, object{"cwd": a.Dir, "mcpServers": []MCPServer{a.Server}})
	opts := []object{{"id": "mode", "currentValue": "edit"}, {"id": "model", "currentValue": "test"}, {"id": "effort", "currentValue": "high"}}
	if mode == "approved" {
		opts[2]["id"] = "thought_level"
	}
	reply(f, object{"sessionId": "review", "configOptions": opts})
	f = receive("session/set_config_option")
	check(f.Params, object{"sessionId": "review", "configId": "mode", "value": "plan"})
	if mode != "settings" {
		opts[0]["currentValue"] = "plan"
	}
	reply(f, object{"configOptions": opts})
	if mode != "settings" {
		f = receive("session/prompt")
		check(f.Params, object{"sessionId": "review", "prompt": []object{{"type": "text", "text": a.Assignment}}})
		for _, n := range []int{3, 5} {
			send(object{"method": "session/update", "params": object{"sessionId": "review", "update": object{"sessionUpdate": "usage_update", "used": 999, "size": 2000, "usage": object{"inputTokens": n}}}})
		}
		switch mode {
		case "quota":
			send(object{"id": f.ID, "error": object{"code": -32603, "message": "provider failure", "data": object{"error": object{
				"code": 429, "status": "RESOURCE_EXHAUSTED", "details": []object{{"@type": "type.googleapis.com/google.rpc.QuotaFailure", "violations": []object{{"subject": "project"}}}},
			}}}})
		case "cancel", "timeout":
			if err := os.WriteFile(filepath.Join(dir, "ready"), nil, 0600); err != nil {
				t.Fatal(err)
			}
		default:
			if _, err := io.WriteString(os.Stderr, strings.Repeat("s", 2<<20)); err != nil {
				t.Fatal(err)
			}
			args := diffArgs(a)
			permission := func(id any, kind string, raw object) {
				call := object{"toolCallId": fmt.Sprint(id), "kind": kind, "rawInput": raw}
				if mode == "approved" {
					name := "run_command"
					input := object{"CommandLine": strings.Join(args, " "), "WaitMsBeforeAsync": 5000}
					if kind == "other" {
						name = "call_mcp_tool"
						input = object{"ServerName": a.Server.Name, "ToolName": "submit_review", "Arguments": raw["arguments"]}
					}
					call["kind"], call["name"], call["args"], call["rawInput"] = "execute", name, input, input
				}
				send(object{"id": id, "method": "session/request_permission", "params": object{"sessionId": "review", "toolCall": call, "options": []object{{"optionId": "always", "kind": "allow_always"}, {"optionId": "once", "kind": "allow_once"}, {"optionId": "no", "kind": "reject_once"}}}})
			}
			gitRead := func() { permission("git", "execute", object{"tool": "exec", "cwd": dir, "argv": args}) }
			if mode != "denied" {
				gitRead()
			}
			if mode == "denied" {
				permission(17, "execute", object{"tool": "exec", "cwd": dir, "argv": append(args, "&&", "other")})
				send(object{"method": "session/update", "params": object{"sessionId": "review", "update": object{"sessionUpdate": "tool_call_update"}}})
				gitRead()
			} else {
				if mode == "ok" {
					send(object{"method": "session/update", "params": object{"sessionId": "review", "update": object{"sessionUpdate": "tool_call_update", "toolCallId": "git", "status": "failed"}}})
				}
				if mode == "approved" || mode == "uninspected" {
					output := "full diff"
					if mode == "uninspected" {
						output = "partial diff"
					}
					update := object{"sessionUpdate": "tool_call_update", "toolCallId": "git", "status": "completed"}
					if mode == "approved" {
						output = "Command exited with code 0.\n\nCommand output:\n" + output
						update["name"] = "run_command"
						update["rawOutput"] = object{"output": output, "exit_code": 0}
					}
					update["content"] = []object{{"type": "content", "content": object{"type": "text", "text": output}}}
					send(object{"method": "session/update", "params": object{"sessionId": "review", "update": update}})
				}
				permission(17, "other", object{"tool": "submit_review", "server": a.Server.Name, "arguments": peerReview(mode)})
			}
			ids := []string{`"git"`, "17"}
			if mode == "denied" {
				slices.Reverse(ids)
			}
			for _, id := range ids {
				if mode == "denied" && id == `"git"` {
					cancel := receive("session/cancel")
					check(cancel.Params, object{"sessionId": "review"})
				}
				r := receive("")
				if string(r.ID) != id {
					t.Fatal("permission ID mismatch")
				}
				decision := "once"
				if id == "17" && (mode == "denied" || mode == "rejected") {
					decision = "no"
				}
				check(r.Result, object{"outcome": object{"outcome": "selected", "optionId": decision}})
			}
			if mode == "rejected" {
				receive("session/cancel")
				reply(f, object{"stopReason": "end_turn"})
				os.Exit(0)
			}
			if scopeJSON := os.Getenv("ACP_TEST_SCOPE"); scopeJSON != "" && mode != "denied" {
				var scope store.AttemptScope
				if err := json.Unmarshal([]byte(scopeJSON), &scope); err != nil {
					t.Fatal(err)
				}
				publish := func() {
					pub, err := store.OpenSubmissionEndpoint(a.Server.Args[len(a.Server.Args)-1], strings.TrimPrefix(a.Server.Name, "review-"), scope)
					if err != nil {
						t.Fatal(err)
					}
					raw, err := json.Marshal(peerReview(mode))
					if err != nil {
						t.Fatal(err)
					}
					if err := pub.Submit(raw); err != nil {
						t.Fatal(err)
					}
				}
				if mode == "late" {
					reply(f, object{"stopReason": "end_turn"})
					receive("session/cancel")
					publish()
					os.Exit(0)
				}
				if mode == "invalid" {
					path := filepath.Join(a.Server.Args[len(a.Server.Args)-1], "result.json")
					if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				if mode != "missing" && mode != "invalid" {
					publish()
				}
				if mode == "twice" {
					permission(18, "other", object{"tool": "submit_review", "server": a.Server.Name, "arguments": peerReview(mode)})
					r := receive("")
					check(r.Result, object{"outcome": object{"outcome": "selected", "optionId": "no"}})
					receive("session/cancel")
					reply(f, object{"stopReason": "end_turn"})
					os.Exit(0)
				}
				send(object{"method": "session/update", "params": object{"sessionId": "review", "update": object{"sessionUpdate": "tool_call_update", "toolCallId": "17", "status": "completed"}}})
			}
			send(object{"method": "session/update", "params": object{"sessionId": "review", "update": object{"sessionUpdate": "agent_message_chunk", "content": object{"type": "text", "text": `{"verdict":"approve","summary":"console","comments":[]}`}}}})
			reason := "end_turn"
			if mode == "incomplete" {
				reason = "max_tokens"
			}
			terminal := object{"stopReason": reason, "usage": object{"inputTokens": 8, "outputTokens": 0, "thoughtTokens": 2, "totalTokens": 12}, "turnId": "turn-1"}
			if mode == "incomplete" {
				terminal["cost"] = object{"amount": 0, "currency": "USD"}
			}
			reply(f, terminal)
		}
	}
	if mode == "trailing" {
		signal.Ignore(syscall.SIGPIPE)
		for {
			if err := out.Encode(object{"jsonrpc": "2.0", "id": f.ID, "result": object{}}); err != nil {
				break
			}
		}
	}
	switch mode {
	case "ok", "denied", "exit", "trailing", "cleanup", "stale", "approved":
	default:
		f = receive("session/cancel")
		check(f.Params, object{"sessionId": "review"})
		if mode == "timeout" {
			time.Sleep(time.Minute)
		}
	}
	if _, err := in.Token(); !errors.Is(err, io.EOF) {
		t.Fatalf("expected EOF: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "done"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if mode == "exit" {
		os.Exit(3)
	}
	os.Exit(0)
}

func TestTransport(t *testing.T) {
	for _, mode := range []string{"ok", "denied", "settings", "malformed", "oversized", "duplicate", "exit", "trailing", "incomplete", "cancel", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			a := fixture(dir)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if mode == "timeout" {
				ctx, cancel = context.WithTimeout(ctx, time.Second)
				defer cancel()
			}
			if mode == "cancel" {
				go func() {
					ticker := time.NewTicker(5 * time.Millisecond)
					defer ticker.Stop()
					for {
						select {
						case <-ctx.Done():
							return
						case <-ticker.C:
							if _, err := os.Stat(filepath.Join(a.Dir, "ready")); err == nil {
								cancel()
								return
							}
						}
					}
				}()
			}
			var peer *exec.Cmd
			err = Run(ctx, a, func(_ context.Context, _ Attempt, args ...string) (*exec.Cmd, error) {
				if !slices.Equal(args, []string{"acp", "--sandbox"}) {
					t.Fatal(args)
				}
				peer = exec.Command(os.Args[0], "-test.run=^TestFakePeer$")
				peer.Dir = a.Dir
				peer.Env = append(os.Environ(), "ACP_TEST_PEER="+mode, "GORACE=atexit_sleep_ms=0")
				return peer, nil
			})
			if peer == nil || peer.ProcessState == nil {
				t.Fatal("peer was not reaped")
			}
			if mode == "cancel" && !errors.Is(err, context.Canceled) || mode == "timeout" && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("context cause: %v", err)
			}
			if (err == nil) != (mode == "ok") {
				t.Fatalf("transport returned %v", err)
			}
			if mode == "malformed" || mode == "duplicate" {
				if !strings.Contains(err.Error(), "malformed ACP frame") {
					t.Fatalf("expected malformed frame: %v", err)
				}
			}
			if mode == "denied" && !errors.Is(err, errDenied) {
				t.Fatalf("expected denial: %v", err)
			}
			if mode == "timeout" {
				if peer.ProcessState.Success() {
					t.Fatal("unresponsive peer exited successfully")
				}
				return
			}
			if mode != "malformed" && mode != "oversized" && mode != "duplicate" {
				if _, err := os.Stat(filepath.Join(a.Dir, "done")); err != nil {
					t.Fatal("peer did not verify protocol", err)
				}
			}
		})
	}
}

func TestLauncherRequired(t *testing.T) {
	a := fixture(t.TempDir())
	if Run(context.Background(), a, nil) == nil {
		t.Fatal("missing launcher accepted")
	}
	unavailable := errors.New("launcher unavailable")
	if err := Run(context.Background(), a, func(context.Context, Attempt, ...string) (*exec.Cmd, error) { return nil, unavailable }); !errors.Is(err, unavailable) {
		t.Fatal(err)
	}
}

func TestScopedOperations(t *testing.T) {
	a := fixture(t.TempDir())
	c := client{Attempt: a}
	if err := os.WriteFile(filepath.Join(a.Dir, "a.go"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	test := func(kind string, args object, want bool) {
		t.Helper()
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		if c.permitted(toolCall{Kind: kind, RawInput: raw}) != want {
			t.Errorf("%s %s want %t", kind, raw, want)
		}
	}
	test("read", object{"tool": "read_file", "cwd": a.Dir, "path": "a.go"}, true)
	test("read", object{"tool": "read_file", "cwd": a.Dir, "path": "../private"}, false)
	test("other", object{"tool": "submit_review", "server": "another-attempt", "arguments": object{}}, false)
	args := diffArgs(a)
	for _, cmd := range []string{"status --short --untracked-files=no --ignore-submodules=all", "ls-files --cached", "log --no-patch --no-notes --format=%H " + a.MergeBase + ".." + a.Head + " --", "show --no-ext-diff --no-textconv " + a.Head + ":a.go --"} {
		test("execute", object{"tool": "exec", "cwd": a.Dir, "argv": append(slices.Clone(args[:8]), strings.Fields(cmd)...)}, true)
	}
	for i, value := range args {
		mutated := slices.Clone(args)
		mutated[i] = value + ";other"
		test("execute", object{"tool": "exec", "cwd": a.Dir, "argv": mutated}, false)
	}
	test("execute", object{"tool": "exec", "cwd": a.Dir, "argv": args, "command": "other"}, false)
	test("execute", object{"tool": "exec", "cwd": a.Dir + "x", "argv": args}, false)
}

func TestPersistentOptionCannotAuthorizeRead(t *testing.T) {
	a := fixture(t.TempDir())
	var out bytes.Buffer
	c := client{report: &Report{}, Attempt: a, input: &out, session: "review"}
	params, err := json.Marshal(object{
		"sessionId": "review",
		"toolCall":  object{"toolCallId": "git", "kind": "execute", "rawInput": object{"tool": "exec", "cwd": a.Dir, "argv": diffArgs(a)}},
		"options":   []object{{"optionId": "forever", "kind": "allow_always"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = c.permission(frame{ID: json.RawMessage("42"), Params: params}); !errors.Is(err, errDenied) {
		t.Fatal(err)
	}
	var response struct {
		ID     int
		Result struct {
			Outcome struct{ Outcome, OptionID string }
		}
	}
	if err = json.Unmarshal(out.Bytes(), &response); err != nil || response.ID != 42 || response.Result.Outcome.Outcome != "cancelled" || response.Result.Outcome.OptionID != "" {
		t.Fatalf("unexpected decision %s (%v)", out.Bytes(), err)
	}
}

func TestReadFileSymlinks(t *testing.T) {
	root := t.TempDir()
	alias := filepath.Join(t.TempDir(), "checkout")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a.go"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "a.go"), filepath.Join(root, "link.go")); err != nil {
		t.Fatal(err)
	}
	c := client{Attempt: fixture(alias)}
	c.Paths["link.go"] = true
	for path, allowed := range map[string]bool{"a.go": true, "link.go": false} {
		raw, err := json.Marshal(object{"tool": "read_file", "cwd": alias, "path": path})
		if err != nil {
			t.Fatal(err)
		}
		if c.permitted(toolCall{Kind: "read", RawInput: raw}) != allowed {
			t.Errorf("read_file(%q) want allowed=%t", path, allowed)
		}
	}
}
