package acp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	agentlaunch "dumb-factory/internal/launch"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

func runSessionPeer(c testcmd.Command) int {
	in := json.NewDecoder(os.Stdin)
	out := json.NewEncoder(os.Stdout)
	mode := c.Data[0]
	turns := 0
	for id := 1; ; id++ {
		var f frame
		err := in.Decode(&f)
		if errors.Is(err, io.EOF) {
			if mode == "stubborn-heartbeat" {
				time.Sleep(time.Minute)
			}
			return 0
		}
		testcmd.Must(err)
		if f.Method == "session/cancel" {
			testcmd.Write(c.File("cancelled"), string(f.Params))
			continue
		}
		if string(f.ID) != strconv.Itoa(id) {
			return 1
		}
		var result object
		switch f.Method {
		case "initialize":
			if id != 1 {
				return 2
			}
			if mode == "handshake-exit" {
				return 7
			}
			result = object{"protocolVersion": 1, "agentInfo": object{"version": "fixture"}}
		case "session/new":
			if id != 2 {
				return 3
			}
			result = object{"sessionId": "retained", "configOptions": []object{
				{"id": "mode", "currentValue": "plan"}, {"id": "model", "currentValue": "test"}, {"id": "effort", "currentValue": "high"},
			}}
		case "session/prompt":
			var p struct {
				SessionID string
				Prompt    []struct{ Text string }
			}
			testcmd.Must(json.Unmarshal(f.Params, &p))
			turns++
			if id != turns+2 || p.SessionID != "retained" || len(p.Prompt) != 1 || p.Prompt[0].Text != strconv.Itoa(turns) {
				return 4
			}
			testcmd.Write(c.File("prompt"), p.Prompt[0].Text)
			if mode == "turn-exit" {
				return 7
			}
			if strings.HasSuffix(mode, "quota") && turns == 2 {
				if mode == "changed-quota" {
					testcmd.Must(out.Encode(object{"jsonrpc": "2.0", "method": "session/update", "params": object{"sessionId": "retained", "update": object{
						"sessionUpdate": "config_option_update", "configOptions": []object{{"id": "mode", "currentValue": "plan"}, {"id": "model", "currentValue": "other"}, {"id": "effort", "currentValue": "high"}},
					}}}))
				}
				testcmd.Must(out.Encode(object{"jsonrpc": "2.0", "id": f.ID, "error": object{"code": -32603, "message": "provider failure", "data": object{"error": object{
					"code": 429, "status": "RESOURCE_EXHAUSTED", "details": []object{{"@type": "type.googleapis.com/google.rpc.QuotaFailure", "violations": []object{{"subject": "project"}}}},
				}}}}))
				continue
			}
			switch mode {
			case "wait":
				continue
			case "wait-heartbeat", "stubborn-heartbeat":
				c.StartHeartbeat(c.File("heartbeat"))
				continue
			case "release":
				for !testcmd.Exists(c.File("release")) {
					time.Sleep(time.Millisecond)
				}
			}
			result = object{"stopReason": "end_turn", "turnId": strconv.Itoa(turns)}
			if mode == "cumulative" {
				for _, update := range cumulativeUpdates[turns-1] {
					update["sessionUpdate"] = "usage_update"
					testcmd.Must(out.Encode(object{"jsonrpc": "2.0", "method": "session/update", "params": object{"sessionId": "retained", "update": update}}))
				}
			} else if turns == 1 {
				result["usage"] = object{"inputTokens": 10}
			}
		default:
			return 5
		}
		testcmd.Must(out.Encode(object{"jsonrpc": "2.0", "id": f.ID, "result": result}))
		if f.Method == "session/prompt" {
			switch mode {
			case "idle-exit":
				return 7
			case "idle-permission":
				testcmd.Must(out.Encode(object{"jsonrpc": "2.0", "id": "idle", "method": "session/request_permission", "params": object{"sessionId": "retained"}}))
			}
		}
	}
}

func openTestSession(ctx context.Context, t *testing.T, mode string, report *Report) (*session, *exec.Cmd, error) {
	t.Helper()
	a := fixture(t.TempDir())
	a.Binary = testcmd.Install(t, filepath.Join(a.Dir, "agy"), "session", mode)
	var cmd *exec.Cmd
	s, err := openSession(ctx, a, reviewPolicy, func(ctx context.Context, a Attempt, args ...string) (*exec.Cmd, error) {
		var err error
		cmd, err = NativeCommand(ctx, a, args...)
		return cmd, err
	}, report)
	return s, cmd, err
}

func TestOnlyASubmittedPromptReachesTheProvider(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	opened, called := agentlaunch.TrackCall(ctx)
	s, _, err := openTestSession(opened, t, "reuse", &Report{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.close() }()
	if called.Load() {
		t.Fatal("the session start counts as a provider call")
	}
	if err := s.prompt(opened, "1", nil, &Report{}); err != nil || !called.Load() {
		t.Fatalf("first prompt = %v, called = %t", err, called.Load())
	}
	refused := errors.New("settings changed")
	retained, called := agentlaunch.TrackCall(ctx)
	if err := s.promptAdmitted(retained, "2", nil, &Report{}, func(func() error) error { return refused }); !errors.Is(err, refused) || called.Load() {
		t.Fatalf("refused prompt = %v, called = %t", err, called.Load())
	}
	if err := s.prompt(retained, "2", nil, &Report{}); err != nil || !called.Load() {
		t.Fatalf("second prompt = %v, called = %t", err, called.Load())
	}
}

func TestSessionSequentialTurns(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	starts := 0
	ctx, _ = agentlaunch.Track(ctx, func() { starts++ })
	var setup Report
	s, cmd, err := openTestSession(ctx, t, "reuse", &setup)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.close() }()
	if starts != 1 {
		t.Fatalf("reported %d agent starts, want 1", starts)
	}
	if setup.Attempt.Version != "fixture" || setup.Model != "test" || setup.Attempt.Effort != "high" || testcmd.Exists(filepath.Join(cmd.Dir, "prompt")) {
		t.Fatalf("unexpected handshake: %+v", setup)
	}
	for i := 1; i <= 2; i++ {
		var report Report
		turn, finish := context.WithCancel(ctx)
		err := s.prompt(turn, strconv.Itoa(i), nil, &report)
		finish()
		if err != nil {
			t.Fatal(err)
		}
		if report.Attempt.SessionID != setup.Attempt.SessionID || report.Attempt.TurnID != correlationID(strconv.Itoa(i)) || (report.Metrics.InputTokens != nil) != (i == 1) {
			t.Fatalf("turn %d: %+v", i, report)
		}
	}
	if err := s.close(); err != nil {
		t.Fatal(err)
	}
	if err := s.prompt(ctx, "3", nil, &Report{}); !errors.Is(err, errSessionClosed) {
		t.Fatalf("prompt after close: %v", err)
	}
}

func TestSessionChildExit(t *testing.T) {
	for _, mode := range []string{"handshake-exit", "turn-exit", "idle-exit", "idle-permission"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			s, cmd, err := openTestSession(ctx, t, mode, &Report{})
			if mode == "handshake-exit" {
				if s != nil || !errors.Is(err, io.EOF) {
					t.Fatalf("handshake after child exit: %v", err)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = s.close() }()
				err = s.prompt(ctx, "1", nil, &Report{})
				if mode == "turn-exit" {
					if !errors.Is(err, io.EOF) {
						t.Fatalf("interrupted prompt: %v", err)
					}
				} else if err != nil {
					t.Fatal(err)
				}
				select {
				case <-s.done:
				case <-ctx.Done():
					t.Fatal("idle peer was not reaped")
				}
				if err := s.prompt(ctx, "2", nil, &Report{}); err == nil {
					t.Fatal("accepted prompt after session failure")
				}
				if mode == "idle-exit" {
					var exit *exec.ExitError
					if !errors.As(s.close(), &exit) || exit.ExitCode() != 7 {
						t.Fatalf("lost idle exit status: %v", s.err)
					}
				}
			}
			if cmd.ProcessState == nil {
				t.Fatal("peer was not reaped")
			}
			if mode == "idle-permission" && !cmd.ProcessState.Success() {
				t.Fatal("peer received an unexpected message while idle")
			}
		})
	}
}

func TestSessionCancellation(t *testing.T) {
	for _, mode := range []string{"idle", "cancel", "timeout", "close"} {
		t.Run(mode, func(t *testing.T) {
			owner, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			s, cmd, err := openTestSession(owner, t, "wait", &Report{})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.close() }()
			want := context.Canceled
			if mode == "idle" {
				cancel()
				select {
				case <-s.done:
				case <-time.After(5 * time.Second):
					t.Fatal("idle session survived owner cancellation")
				}
				err = s.close()
			} else {
				var turn context.Context
				var finish context.CancelFunc
				if mode == "timeout" {
					turn, finish = context.WithTimeout(context.Background(), time.Second)
					want = context.DeadlineExceeded
				} else {
					turn, finish = context.WithCancel(context.Background())
				}
				defer finish()
				result := make(chan error, 1)
				go func() { result <- s.prompt(turn, "1", nil, &Report{}) }()
				for !testcmd.Exists(filepath.Join(cmd.Dir, "prompt")) {
					select {
					case <-owner.Done():
						t.Fatal("peer did not receive prompt")
					case <-time.After(5 * time.Millisecond):
					}
				}
				switch mode {
				case "cancel":
					finish()
				case "close":
					_ = s.close()
				}
				err = <-result
				if got := testcmd.Read(filepath.Join(cmd.Dir, "cancelled")); got != `{"sessionId":"retained"}` {
					t.Fatalf("wrong cancellation: %s", got)
				}
			}
			if !errors.Is(err, want) || cmd.ProcessState == nil {
				t.Fatalf("session termination: %v", err)
			}
		})
	}
}

func TestRefusedStartClosesEveryPipe(t *testing.T) {
	refused := errors.New("refused")
	ctx := agentlaunch.Guard(context.Background(), func(func() error) error { return refused })
	s, cmd, err := openTestSession(ctx, t, "reuse", &Report{})
	if s != nil || !errors.Is(err, refused) || cmd.Process != nil {
		t.Fatalf("session = %v, process = %v, error = %v", s, cmd.Process, err)
	}
	for name, end := range map[string]any{"input": cmd.Stdin, "output": cmd.Stdout} {
		if err := end.(io.Closer).Close(); !errors.Is(err, os.ErrClosed) {
			t.Errorf("child %s pipe was left open: %v", name, err)
		}
	}
}

func TestHandshakeChangeWithholdsThePrompt(t *testing.T) {
	refused := errors.New("settings changed")
	newRoot := func(t *testing.T) string {
		t.Helper()
		root, err := filepath.EvalSymlinks(t.TempDir())
		testcmd.Must(err)
		testcmd.Must(os.Chmod(root, store.DirPerm))
		return root
	}
	guarded := func(allowed int) (context.Context, func() bool) {
		ctx, called := agentlaunch.TrackCall(context.Background())
		return agentlaunch.Guard(ctx, func(start func() error) error {
			if allowed--; allowed < 0 {
				return refused
			}
			return start()
		}), called.Load
	}
	for _, role := range []string{"reviewer", "coder"} {
		t.Run(role, func(t *testing.T) {
			ctx, called := guarded(1)
			ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			a := fixture(t.TempDir())
			var err error
			if role == "reviewer" {
				a.Binary = testcmd.Install(t, filepath.Join(a.Dir, "agy"), "session", "reuse")
				scope := store.AttemptScope{Repository: "owner/repo", Issue: 7, Run: "run-1", Role: role, Round: 1, Base: a.MergeBase, Head: a.Head}
				_, _, err = ReviewMeasured(ctx, newRoot(t), scope, a, NativeCommand, &testInventory{})
			} else {
				a.Binary = testcmd.Install(t, filepath.Join(a.Dir, "agy"), "coder", "allowed")
				scope := store.AttemptScope{Repository: "owner/repo", Issue: 7, Run: "run-1", Role: role, Edit: true}
				begin := func(context.Context, string) (string, func(context.Context, []string, string) error, error) {
					return "work/issue-7-a", func(context.Context, []string, string) error { t.Error("committed a withheld turn"); return nil }, nil
				}
				session := NewCoderSession(newRoot(t), scope, a, NativeCommand)
				_, _, err = session.Code(ctx, "edit", begin)
			}
			if !errors.Is(err, refused) || called() || testcmd.Exists(filepath.Join(a.Dir, "prompt")) {
				t.Fatalf("err = %v, called = %t, prompt received = %t", err, called(), testcmd.Exists(filepath.Join(a.Dir, "prompt")))
			}
		})
	}
	t.Run("retained session after its handoff", func(t *testing.T) {
		s, cmd, err := openTestSession(context.Background(), t, "reuse", &Report{})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.prompt(context.Background(), "1", nil, &Report{}); err != nil {
			t.Fatal(err)
		}
		ctx, called := guarded(1)
		admit := func(submit func() error) error { return agentlaunch.Admit(ctx, submit) }
		if err := s.promptAdmitted(ctx, "2", nil, &Report{}, admit); !errors.Is(err, refused) || called() {
			t.Fatalf("withheld prompt = %v, called = %t", err, called())
		}
		if got := testcmd.Read(filepath.Join(cmd.Dir, "prompt")); got != "1" {
			t.Fatalf("last prompt = %q", got)
		}
	})
}

func TestQuotaNamesTheModelOfTheSession(t *testing.T) {
	for name, tc := range map[string]struct{ mode, model string }{
		"reviewer": {"quota", "test"}, "changed reviewer default": {"changed-quota", "other"},
	} {
		t.Run(name, func(t *testing.T) {
			a := fixture(t.TempDir())
			a.Model = ""
			a.Binary = testcmd.Install(t, filepath.Join(a.Dir, "agy"), "session", tc.mode)
			s, err := openSession(context.Background(), a, reviewPolicy, NativeCommand, &Report{})
			if err != nil {
				t.Fatal(err)
			}
			if err := s.prompt(context.Background(), "1", nil, &Report{}); err != nil {
				t.Fatal(err)
			}
			quota, ok := runner.AsQuotaError(s.prompt(context.Background(), "2", nil, &Report{}))
			if !ok || quota.Model != tc.model {
				t.Fatalf("quota = %+v, want model %q", quota, tc.model)
			}
		})
	}
}

type promptWriter struct {
	io.Writer
	before func()
	wrote  chan struct{}
}

func (w *promptWriter) Write(data []byte) (int, error) {
	if !strings.Contains(string(data), `"session/prompt"`) {
		return w.Writer.Write(data)
	}
	if w.before != nil {
		w.before()
	}
	n, err := w.Writer.Write(data)
	close(w.wrote)
	return n, err
}

func TestPromptSubmissionBoundary(t *testing.T) {
	changed := errors.New("settings changed")
	for _, retained := range []bool{false, true} {
		for _, event := range []string{"switch before", "switch after", "cancel", "blocked pipe"} {
			t.Run(event+" retained="+strconv.FormatBool(retained), func(t *testing.T) {
				s, cmd, err := openTestSession(context.Background(), t, "reuse", &Report{})
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = s.close() }()
				assignment := "1"
				if retained {
					if err := s.prompt(context.Background(), "1", nil, &Report{}); err != nil {
						t.Fatal(err)
					}
					assignment = "2"
				}
				release, unlocked := make(chan struct{}), make(chan struct{})
				writer := &promptWriter{Writer: s.client.input, wrote: make(chan struct{})}
				if event == "blocked pipe" {
					writer.before = func() { <-release }
				}
				s.client.input = writer
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				ctx, called := agentlaunch.TrackCall(ctx)
				ctx = agentlaunch.Guard(ctx, func(start func() error) error {
					defer close(unlocked)
					switch event {
					case "switch before":
						return changed
					case "cancel":
						cancel()
					}
					err := start()
					if event == "switch after" {
						select {
						case <-writer.wrote:
						default:
							t.Error("the settings were released before the prompt was written")
						}
					}
					return err
				})
				go func() { <-unlocked; close(release) }()
				err = s.prompt(ctx, assignment, nil, &Report{})
				want := map[string]error{"switch before": changed, "cancel": context.Canceled}[event]
				if !errors.Is(err, want) || called.Load() != (want == nil) {
					t.Fatalf("prompt = %v, called = %t", err, called.Load())
				}
				received := ""
				if path := filepath.Join(cmd.Dir, "prompt"); testcmd.Exists(path) {
					received = testcmd.Read(path)
				}
				if (received == assignment) != (want == nil) {
					t.Fatalf("the peer received %q", received)
				}
			})
		}
	}
}
