package codex

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/testcmd"
	"dumb-factory/internal/testcmd/codexpeer"
)

const (
	directiveKey       = "fixture/directive"
	readByteDirective  = "read-byte"
	markerDirective    = "marker"
	probeDirective     = "probe"
	heartbeatDirective = "heartbeat"
	stallDirective     = "stall"
	endInputDirective  = "end-input"
	lingerDirective    = "linger"
	markerFile         = "marker"
	probeFile          = "probe"
	heartbeatFile      = "heartbeat"
	lingerMargin       = 500 * time.Millisecond
	interruptFrame     = `{"id":5,"method":"turn/interrupt","params":{"threadId":"thread-fixture-1","turnId":"turn-fixture-1"}}`
)

func runDirective(c testcmd.Command, frame json.RawMessage) bool {
	var d struct {
		Name string `json:"fixture/directive"`
	}
	if json.Unmarshal(frame, &d) != nil || d.Name == "" {
		return false
	}
	switch d.Name {
	case readByteDirective:
		var b [1]byte
		_, err := io.ReadFull(os.Stdin, b[:])
		testcmd.Must(err)
	case markerDirective:
		testcmd.Write(c.File(markerFile), "")
	case probeDirective:
		_, err := submissionEndpoint(c.Args)
		testcmd.Append(c.File(probeFile), strconv.FormatBool(err == nil)+"\n")
	case heartbeatDirective:
		c.StartHeartbeat(c.File(heartbeatFile))
	case stallDirective:
		time.Sleep(time.Minute)
	case endInputDirective:
		_, err := io.Copy(io.Discard, os.Stdin)
		testcmd.Must(err)
	case lingerDirective:
		time.Sleep(shutdownGrace + lingerMargin)
	}
	return true
}

func directive(name string) map[string]any {
	return map[string]any{directiveKey: name}
}

func padding() map[string]any {
	return notice(informational, map[string]any{"pad": strings.Repeat("a", blockedFrame)})
}

func acknowledgement() map[string]any {
	return map[string]any{"id": 5, "result": map[string]any{}}
}

func interrupted(t *testing.T, f *turnFrames) map[string]any {
	t.Helper()
	frame := copyFrame(t, f.completed)
	turnOf(frame)["status"] = interruptedStatus
	return frame
}

func submittedTurn(f *turnFrames) []any {
	return []any{f.response, f.started, directive(probeDirective), f.itemStarted, f.itemCompleted, directive(heartbeatDirective), padding(), directive(markerDirective)}
}

type canceledTurn struct {
	report  Report
	turn    Turn
	err     error
	elapsed time.Duration
}

func cancelAtMarker(t *testing.T, a Attempt, prompt string, prepare func(*session)) canceledTurn {
	t.Helper()
	s, err := openSession(context.Background(), a)
	if err != nil {
		t.Fatalf("openSession: %v", err)
	}
	if prepare != nil {
		prepare(s)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan canceledTurn, 1)
	go func() {
		turn, err := s.runTurn(ctx, prompt)
		result <- canceledTurn{turn: turn, err: err, report: s.rec.finish(err)}
	}()
	testcmd.AwaitFile(t, peerFile(a, markerFile))
	testcmd.AwaitHeartbeat(t, peerFile(a, heartbeatFile))
	cancel()
	begin := time.Now()
	select {
	case got := <-result:
		got.elapsed = time.Since(begin)
		return got
	case <-time.After(cleanupBudget):
		_ = s.server.tree.Kill()
		t.Fatal("the turn outlived its cancellation")
	}
	return canceledTurn{}
}

func assertStopped(t *testing.T, got canceledTurn, forced bool) {
	t.Helper()
	if got.turn != (Turn{}) || !errors.Is(got.err, context.Canceled) {
		t.Fatalf("runTurn = %+v, %v; want a canceled turn", got.turn, got.err)
	}
	if errors.Is(got.err, errForcedStop) != forced {
		t.Errorf("runTurn = %v; want forced stop %t", got.err, forced)
	}
	if got.elapsed > shutdownGrace+cleanupBudget/2 {
		t.Errorf("cleanup took %s", got.elapsed)
	}
	if strings.Contains(got.err.Error(), agentMarker) {
		t.Errorf("error %v repeats server text", got.err)
	}
}

func TestCancellationRevokesTheResultAndInterruptsTheTurn(t *testing.T) {
	for name, tc := range map[string]struct {
		earlyUsage bool
		wantUsage  bool
		after      func(*testing.T, *turnFrames) []any
		forced     bool
	}{
		"acknowledged interrupt": {
			after: func(t *testing.T, f *turnFrames) []any {
				return []any{directive(probeDirective), acknowledgement(), interrupted(t, f)}
			},
		},
		"higher usage after interruption": {
			earlyUsage: true, wantUsage: true,
			after: func(t *testing.T, f *turnFrames) []any {
				foreign := usageFrame(t, f, `{"inputTokens":999}`)
				params(foreign)["turnId"] = "other"
				other := usageFrame(t, f, `{"inputTokens":999}`)
				params(other)["threadId"] = "other"
				return []any{directive(probeDirective), acknowledgement(), f.usage, foreign, other, interrupted(t, f)}
			},
		},
		"late success": {
			wantUsage: true,
			after: func(_ *testing.T, f *turnFrames) []any {
				return []any{directive(probeDirective), acknowledgement(), f.usage, f.completed}
			},
		},
		"ignored interrupt": {
			after: func(_ *testing.T, _ *turnFrames) []any {
				return []any{directive(probeDirective), directive(stallDirective)}
			},
			forced: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			a, root := turnAttempt(t, func(r *threadReply, f *turnFrames) {
				f.frames = submittedTurn(f)
				if tc.earlyUsage {
					f.frames = append([]any{usageFrame(t, f, `{"inputTokens":40,"totalTokens":45}`)}, f.frames...)
				}
				r.after = [][]any{tc.after(t, f)}
			})
			got := cancelAtMarker(t, a, fixturePrompt(t), nil)
			assertStopped(t, got, tc.forced)
			if tc.wantUsage && (!sameCount(got.report.Metrics.InputTokens, tokens(100)) || !sameCount(got.report.Attempt.TotalTokens, tokens(120))) {
				t.Errorf("usage after interrupt = %+v, total %v", got.report.Metrics, got.report.Attempt.TotalTokens)
			}
			if request := lastRequest(t, a); !codexpeer.SameJSON([]byte(request), []byte(interruptFrame)) {
				t.Errorf("last request = %s, want %s", request, interruptFrame)
			}
			if probes := testcmd.Read(peerFile(a, probeFile)); probes != "true\nfalse\n" {
				t.Errorf("binding before and after cancellation = %q, want granted then revoked", probes)
			}
			assertNoAssignment(t, a)
			testcmd.AssertHeartbeatStopped(t, peerFile(a, heartbeatFile))
			assertEmpty(t, root)
		})
	}
}

func TestCancellationUnblocksTurnStartWhenForcedStopFails(t *testing.T) {
	a, root := turnAttempt(t, func(r *threadReply, _ *turnFrames) {
		r.inventory[0] = append(r.inventory[0], directive(readByteDirective), directive(heartbeatDirective), directive(markerDirective), directive(stallDirective))
	})
	refused := errors.New("fixture refused the forced stop")
	got := cancelAtMarker(t, a, strings.Repeat("a", blockedFrame), func(s *session) {
		s.server.killTree = func() error { return refused }
	})
	assertStopped(t, got, true)
	for _, want := range []error{ErrProcessCleanup, errServerAlive, refused} {
		if !errors.Is(got.err, want) {
			t.Errorf("runTurn = %v, want %v", got.err, want)
		}
	}
	testcmd.AssertHeartbeatStopped(t, peerFile(a, heartbeatFile))
	assertEmpty(t, root)
}

func TestCancellationBeforeTheTurnIDSendsNoInterrupt(t *testing.T) {
	a, root := turnAttempt(t, func(_ *threadReply, f *turnFrames) {
		f.frames = []any{directive(heartbeatDirective), directive(markerDirective)}
	})
	got := cancelAtMarker(t, a, fixturePrompt(t), nil)
	assertStopped(t, got, false)
	want, err := json.Marshal(fixtureFrame(t, turnStartStep))
	if err != nil {
		t.Fatal(err)
	}
	if request := lastRequest(t, a); !codexpeer.SameJSON([]byte(request), want) {
		t.Errorf("last request = %s, want the turn start", request)
	}
	assertNoAssignment(t, a)
	testcmd.AssertHeartbeatStopped(t, peerFile(a, heartbeatFile))
	assertEmpty(t, root)
}

func TestCancellationBeforeTheTurnStartSendsNothing(t *testing.T) {
	a, root := turnAttempt(t, nil)
	s, err := openSession(context.Background(), a)
	if err != nil {
		t.Fatalf("openSession: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	turn, err := s.runTurn(ctx, fixturePrompt(t))
	if turn != (Turn{}) || !errors.Is(err, context.Canceled) {
		t.Fatalf("runTurn = %+v, %v; want a canceled turn", turn, err)
	}
	if requests := peerRequests(t, a); len(requests) != 2 {
		t.Errorf("requests = %q, want only the thread start and inventory", requests)
	}
	assertNoAssignment(t, a)
	assertEmpty(t, root)
}

func TestCancellationAfterASuccessfulTurnPreventsAcceptance(t *testing.T) {
	a, root := turnAttempt(t, func(_ *threadReply, f *turnFrames) {
		f.frames = []any{f.response, f.started, f.itemStarted, f.itemCompleted, f.usage, f.completed, directive(heartbeatDirective), padding(), directive(markerDirective), directive(stallDirective)}
	})
	got := cancelAtMarker(t, a, fixturePrompt(t), nil)
	assertStopped(t, got, true)
	assertNoAssignment(t, a)
	testcmd.AssertHeartbeatStopped(t, peerFile(a, heartbeatFile))
	assertEmpty(t, root)
}

type consumptionCancel struct {
	context.Context
	cancel context.CancelFunc
	dir    string
}

func (c consumptionCancel) Err() error {
	if !testcmd.Exists(c.dir) {
		c.cancel()
	}
	return c.Context.Err()
}

func TestCancellationDuringConsumptionDiscardsTheSubmission(t *testing.T) {
	a, root := turnAttempt(t, nil)
	s, err := openSession(context.Background(), a)
	if err != nil {
		t.Fatalf("openSession: %v", err)
	}
	inner, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx := consumptionCancel{Context: inner, cancel: cancel, dir: s.attempt.Dir()}
	turn, err := s.runTurn(ctx, fixturePrompt(t))
	if turn != (Turn{}) || !errors.Is(err, context.Canceled) {
		t.Fatalf("runTurn = %+v, %v; want cancellation to win over the consumed verdict", turn, err)
	}
	assertEmpty(t, root)
}

func TestCancellationReportsASurvivingProcess(t *testing.T) {
	a, root := turnAttempt(t, func(r *threadReply, f *turnFrames) {
		f.frames = submittedTurn(f)
		r.after = [][]any{{acknowledgement(), interrupted(t, f)}}
	})
	got := cancelAtMarker(t, a, fixturePrompt(t), func(s *session) {
		stop := s.server.stopTree
		s.server.stopTree = func(limit time.Duration) error {
			return errors.Join(stop(limit), hostcmd.ErrSurvivors)
		}
	})
	assertStopped(t, got, false)
	if !errors.Is(got.err, ErrProcessCleanup) || !errors.Is(got.err, hostcmd.ErrSurvivors) || errors.Is(got.err, errCleanup) {
		t.Fatalf("runTurn = %v, want only a process cleanup failure", got.err)
	}
	testcmd.AssertHeartbeatStopped(t, peerFile(a, heartbeatFile))
	assertEmpty(t, root)
}

func TestCancellationReportsACleanupFailure(t *testing.T) {
	a, root := turnAttempt(t, func(r *threadReply, f *turnFrames) {
		f.frames = submittedTurn(f)
		r.after = [][]any{{acknowledgement(), interrupted(t, f)}}
	})
	var leftover string
	got := cancelAtMarker(t, a, fixturePrompt(t), func(s *session) {
		leftover = filepath.Join(s.attempt.Dir(), "unexpected")
		if err := os.Mkdir(leftover, 0o700); err != nil {
			t.Fatal(err)
		}
	})
	assertStopped(t, got, false)
	if !errors.Is(got.err, errCleanup) {
		t.Fatalf("runTurn = %v, want a cleanup failure", got.err)
	}
	if !testcmd.Exists(leftover) {
		t.Error("cleanup removed unknown state")
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 1 {
		t.Errorf("runtime root entries = %v, %v; want the retained attempt", entries, err)
	}
	testcmd.AssertHeartbeatStopped(t, peerFile(a, heartbeatFile))
}

func TestRunTurnWaitsForAServerThatOutlastsTheStopGrace(t *testing.T) {
	a, root := turnAttempt(t, func(_ *threadReply, f *turnFrames) {
		f.frames = append(f.frames, directive(endInputDirective), directive(lingerDirective))
	})
	turn, err := runFixtureTurn(t, a)
	if err != nil || turn.Submission.Review == nil {
		t.Fatalf("runTurn = %+v, %v; want the submitted review", turn, err)
	}
	assertEmpty(t, root)
}

func TestRunTurnCancellationShortensTheExitGrace(t *testing.T) {
	a, root := turnAttempt(t, func(_ *threadReply, f *turnFrames) {
		f.frames = append(f.frames, directive(endInputDirective), directive(heartbeatDirective), directive(markerDirective), directive(stallDirective))
	})
	got := cancelAtMarker(t, a, fixturePrompt(t), nil)
	assertStopped(t, got, true)
	if got.elapsed >= exitGrace-time.Second {
		t.Errorf("cleanup took %s, want the stop grace of %s", got.elapsed, shutdownGrace)
	}
	assertEmpty(t, root)
}
