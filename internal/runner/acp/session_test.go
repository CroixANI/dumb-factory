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
	"testing"
	"time"

	agentlaunch "dumb-factory/internal/launch"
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
