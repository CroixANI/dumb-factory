package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"dumb-factory/internal/testcmd"
	"dumb-factory/internal/testcmd/codexpeer"
)

const (
	turnStartStep     = 8
	turnReplyStep     = 9
	turnStartedStep   = 10
	itemStartedStep   = 11
	itemCompletedStep = 12
	usageStep         = 13
	turnCompletedStep = 14
	otherID           = "other-fixture"
)

type turnFrames struct {
	response      map[string]any
	started       map[string]any
	itemStarted   map[string]any
	itemCompleted map[string]any
	usage         map[string]any
	completed     map[string]any
	frames        []any
	hangUp        bool
}

func newTurnFrames(t *testing.T) *turnFrames {
	t.Helper()
	f := &turnFrames{
		response:      fixtureFrame(t, turnReplyStep),
		started:       fixtureFrame(t, turnStartedStep),
		itemStarted:   fixtureFrame(t, itemStartedStep),
		itemCompleted: fixtureFrame(t, itemCompletedStep),
		usage:         fixtureFrame(t, usageStep),
		completed:     fixtureFrame(t, turnCompletedStep),
	}
	f.frames = []any{f.response, f.started, f.itemStarted, f.itemCompleted, f.usage, f.completed}
	return f
}

func params(frame map[string]any) map[string]any {
	return frame["params"].(map[string]any)
}

func turnOf(frame map[string]any) map[string]any {
	if result, ok := frame["result"].(map[string]any); ok {
		return result["turn"].(map[string]any)
	}
	return params(frame)["turn"].(map[string]any)
}

func copyFrame(t *testing.T, frame map[string]any) map[string]any {
	t.Helper()
	data, err := json.Marshal(frame)
	if err != nil {
		t.Fatal(err)
	}
	var copied map[string]any
	if err := json.Unmarshal(data, &copied); err != nil {
		t.Fatal(err)
	}
	return copied
}

func notice(method string, fields map[string]any) map[string]any {
	return map[string]any{"method": method, "params": fields}
}

func scoped(method, thread, turn string) map[string]any {
	return notice(method, map[string]any{"threadId": thread, "turnId": turn, "itemId": "item-fixture-2", "delta": agentMarker})
}

func errorEvent(willRetry any) map[string]any {
	return notice(errorNotice, map[string]any{"threadId": "thread-fixture-1", "turnId": "turn-fixture-1", "willRetry": willRetry, "error": map[string]any{"message": agentMarker}})
}

func errorDetailsEvent(details any) map[string]any {
	event := errorEvent(true)
	params(event)["error"] = details
	return event
}

func fillerItems(f *turnFrames, count, idLength int) []any {
	frames := []any{f.response, f.started}
	for i := 0; i < count; i++ {
		item := map[string]any{"type": "agentMessage", "id": fmt.Sprintf("%0*d", idLength, i), "text": agentMarker}
		frames = append(frames, notice(itemStartedMethod, map[string]any{"threadId": "thread-fixture-1", "turnId": "turn-fixture-1", "item": item}))
	}
	return append(frames, f.itemStarted, f.itemCompleted, f.usage, f.completed)
}

func duringTurn(f *turnFrames, event map[string]any) []any {
	return []any{f.response, f.started, f.itemStarted, event, f.itemCompleted, f.usage, f.completed}
}

func peerRequest(method string) map[string]any {
	return map[string]any{"id": "request-1", "method": method, "params": map[string]any{"threadId": "thread-fixture-1", "turnId": "turn-fixture-1"}}
}

func fixturePrompt(t *testing.T) string {
	t.Helper()
	input := params(fixtureFrame(t, turnStartStep))["input"].([]any)
	return input[0].(map[string]any)["text"].(string)
}

func turnAttempt(t *testing.T, edit func(*threadReply, *turnFrames)) (Attempt, string) {
	t.Helper()
	f := newTurnFrames(t)
	return threadAttempt(t, Settings{}, func(r *threadReply) {
		if edit != nil {
			edit(r, f)
		}
		r.turn, r.hangUp = f.frames, f.hangUp
	})
}

func runFixtureTurn(t *testing.T, a Attempt) (Turn, error) {
	t.Helper()
	s, err := openSession(context.Background(), a)
	if err != nil {
		t.Fatalf("openSession: %v", err)
	}
	turn, err := s.runTurn(context.Background(), fixturePrompt(t))
	if cleanup := s.attempt.Cleanup(); cleanup != nil {
		t.Error(cleanup)
	}
	return turn, err
}

func lastRequest(t *testing.T, a Attempt) string {
	t.Helper()
	requests := peerRequests(t, a)
	return requests[len(requests)-1]
}

func TestRunTurnMatchesTheAssignedTurn(t *testing.T) {
	for name, tc := range map[string]struct {
		edit    func(*threadReply, *turnFrames)
		request func(t *testing.T) map[string]any
	}{
		"fixture exchange": {},
		"turn with a populated items array": {
			edit: func(_ *threadReply, f *turnFrames) {
				turnOf(f.completed)["items"] = []any{params(f.itemCompleted)["item"]}
			},
		},
		"early start and item events": {
			edit: func(_ *threadReply, f *turnFrames) {
				f.frames = []any{f.started, f.itemStarted, f.response, f.itemCompleted, f.usage, f.completed}
			},
		},
		"early completion": {
			edit: func(_ *threadReply, f *turnFrames) {
				f.frames = []any{f.started, f.itemStarted, f.itemCompleted, f.completed, f.response}
			},
		},
		"ignored informational notifications": {
			edit: func(_ *threadReply, f *turnFrames) {
				var frames []any
				for i := 0; i <= maxEarlyEvents; i++ {
					frames = append(frames, notice(informational, map[string]any{}))
				}
				frames = append(frames,
					notice("account/rateLimits/updated", map[string]any{"rateLimits": map[string]any{}}),
					map[string]any{"method": informational},
					f.response, f.started,
					scoped("item/agentMessage/delta", "thread-fixture-1", "turn-fixture-1"),
					errorEvent(true),
					notice("thread/status/changed", map[string]any{"threadId": "thread-fixture-1", "status": map[string]any{"type": "active"}}),
					f.itemStarted, f.itemCompleted, f.usage, f.completed, f.usage, notice(informational, map[string]any{}),
				)
				f.frames = frames
			},
		},
		"early retryable error": {
			edit: func(_ *threadReply, f *turnFrames) { f.frames = append([]any{errorEvent(true)}, f.frames...) },
		},
		"other items": {
			edit: func(_ *threadReply, f *turnFrames) {
				message := copyFrame(t, f.itemStarted)
				params(message)["item"] = map[string]any{"type": "agentMessage", "id": "item-fixture-2", "text": agentMarker}
				done := copyFrame(t, message)
				done["method"] = itemCompletedMethod
				f.frames = []any{f.response, f.started, message, f.itemStarted, done, f.itemCompleted, f.completed}
			},
		},
		"items at the count limit": {
			edit: func(_ *threadReply, f *turnFrames) { f.frames = fillerItems(f, maxTurnItems-1, 0) },
		},
		"item IDs at the size limit": {
			edit: func(_ *threadReply, f *turnFrames) {
				f.frames = fillerItems(f, 3, (maxItemIDBytes-len("item-fixture-1"))/3)
			},
		},
		"default effort": {
			edit: func(r *threadReply, _ *turnFrames) { r.result["reasoningEffort"] = nil },
			request: func(t *testing.T) map[string]any {
				frame := fixtureFrame(t, turnStartStep)
				delete(params(frame), "effort")
				return frame
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			a, root := turnAttempt(t, tc.edit)
			turn, err := runFixtureTurn(t, a)
			if err != nil || turn.ID != "turn-fixture-1" {
				t.Fatalf("runTurn = %+v, %v; want the fixture turn", turn, err)
			}
			assertEmpty(t, root)
			want := fixtureFrame(t, turnStartStep)
			if tc.request != nil {
				want = tc.request(t)
			}
			data, err := json.Marshal(want)
			if err != nil {
				t.Fatal(err)
			}
			if got := lastRequest(t, a); !codexpeer.SameJSON([]byte(got), data) {
				t.Errorf("turn request = %s, want %s", got, data)
			}
			assertNoAssignment(t, a)
		})
	}
}

type rejectedTurn struct {
	edit func(*turnFrames)
	want error
}

func turnOutcomeCases() map[string]rejectedTurn {
	return map[string]rejectedTurn{
		"failed turn": {
			edit: func(f *turnFrames) {
				turnOf(f.completed)["status"], turnOf(f.completed)["error"] = "failed", map[string]any{"message": agentMarker}
			},
			want: errTurnFailed,
		},
		"failed turn without error": {edit: func(f *turnFrames) { turnOf(f.completed)["status"] = "failed" }, want: errTurnFailed},
		"completed turn with error": {
			edit: func(f *turnFrames) { turnOf(f.completed)["error"] = map[string]any{"message": agentMarker} },
			want: errTurnFailed,
		},
		"non-retryable error before success": {
			edit: func(f *turnFrames) { f.frames = duringTurn(f, errorEvent(false)) },
			want: errTurnFailed,
		},
		"early non-retryable error": {
			edit: func(f *turnFrames) { f.frames = append([]any{errorEvent(false)}, f.frames...) },
			want: errTurnFailed,
		},
		"non-retryable error after success": {
			edit: func(f *turnFrames) { f.frames = append(f.frames, errorEvent(false)) },
			want: errTurn,
		},
		"interrupted turn":    {edit: func(f *turnFrames) { turnOf(f.completed)["status"] = "interrupted" }, want: errTurnInterrupted},
		"unfinished status":   {edit: func(f *turnFrames) { turnOf(f.completed)["status"] = "inProgress" }, want: errTurn},
		"unknown status":      {edit: func(f *turnFrames) { turnOf(f.completed)["status"] = "paused" }, want: errTurn},
		"finished response":   {edit: func(f *turnFrames) { turnOf(f.response)["status"] = "completed" }, want: errTurn},
		"response without ID": {edit: func(f *turnFrames) { turnOf(f.response)["id"] = "" }, want: errTurn},
		"started turn not in progress": {
			edit: func(f *turnFrames) { turnOf(f.started)["status"] = "completed" },
			want: errTurn,
		},
		"stream ends before completion": {
			edit: func(f *turnFrames) { f.frames, f.hangUp = f.frames[:len(f.frames)-1], true },
			want: io.ErrUnexpectedEOF,
		},
	}
}

func turnOrderCases() map[string]rejectedTurn {
	return map[string]rejectedTurn{
		"duplicate completion": {edit: func(f *turnFrames) { f.frames = append(f.frames, f.completed) }, want: errTurn},
		"failure after completion": {
			edit: func(f *turnFrames) {
				failed := map[string]any{"method": turnCompletedMethod, "params": map[string]any{"threadId": "thread-fixture-1", "turn": map[string]any{"id": "turn-fixture-1", "items": []any{}, "status": "failed", "error": nil}}}
				f.frames = append(f.frames, failed)
			},
			want: errTurn,
		},
		"item after completion": {edit: func(f *turnFrames) { f.frames = append(f.frames, f.itemStarted) }, want: errTurn},
		"duplicate turn start": {
			edit: func(f *turnFrames) { f.frames = []any{f.response, f.started, f.started, f.completed} },
			want: errTurn,
		},
		"completion before start": {edit: func(f *turnFrames) { f.frames = []any{f.response, f.completed} }, want: errTurn},
		"item before start": {
			edit: func(f *turnFrames) {
				f.frames = []any{f.response, f.itemStarted, f.started, f.itemCompleted, f.completed}
			},
			want: errTurn,
		},
		"duplicate item start": {
			edit: func(f *turnFrames) {
				f.frames = []any{f.response, f.started, f.itemStarted, f.itemStarted, f.completed}
			},
			want: errTurn,
		},
		"duplicate item completion": {
			edit: func(f *turnFrames) {
				f.frames = []any{f.response, f.started, f.itemStarted, f.itemCompleted, f.itemCompleted, f.completed}
			},
			want: errTurn,
		},
		"item completion without start": {
			edit: func(f *turnFrames) { f.frames = []any{f.response, f.started, f.itemCompleted, f.completed} },
			want: errTurn,
		},
		"item without ID": {edit: func(f *turnFrames) { delete(params(f.itemStarted)["item"].(map[string]any), "id") }, want: errTurn},
		"too many early events": {
			edit: func(f *turnFrames) {
				var frames []any
				for i := 0; i <= maxEarlyEvents; i++ {
					frames = append(frames, f.usage)
				}
				f.frames = append(frames, f.frames...)
			},
			want: errTurn,
		},
		"repeated started thread": {
			edit: func(f *turnFrames) {
				thread := map[string]any{"method": threadStartedMethod, "params": map[string]any{"thread": map[string]any{"id": "thread-fixture-1"}}}
				f.frames = append([]any{f.response, thread}, f.frames[1:]...)
			},
			want: errUnexpectedTraffic,
		},
		"malformed turn": {edit: func(f *turnFrames) { params(f.started)["turn"] = "turn-fixture-1" }, want: errMalformed},
		"malformed scope": {
			edit: func(f *turnFrames) {
				f.frames = append([]any{f.response, notice(informational, map[string]any{"threadId": 1})}, f.frames[1:]...)
			},
			want: errMalformed,
		},
		"error without retry flag": {
			edit: func(f *turnFrames) {
				event := errorEvent(nil)
				delete(params(event), "willRetry")
				f.frames = duringTurn(f, event)
			},
			want: errMalformed,
		},
		"error with a null retry flag": {edit: func(f *turnFrames) { f.frames = duringTurn(f, errorEvent(nil)) }, want: errMalformed},
		"error with a text retry flag": {edit: func(f *turnFrames) { f.frames = duringTurn(f, errorEvent("true")) }, want: errMalformed},
		"retryable error without details": {
			edit: func(f *turnFrames) {
				event := errorEvent(true)
				delete(params(event), "error")
				f.frames = duringTurn(f, event)
			},
			want: errMalformed,
		},
		"retryable error with false details": {
			edit: func(f *turnFrames) { f.frames = duringTurn(f, errorDetailsEvent(false)) },
			want: errMalformed,
		},
		"retryable error with null details": {
			edit: func(f *turnFrames) { f.frames = duringTurn(f, errorDetailsEvent(nil)) },
			want: errMalformed,
		},
		"retryable error with text details": {
			edit: func(f *turnFrames) { f.frames = duringTurn(f, errorDetailsEvent(agentMarker)) },
			want: errMalformed,
		},
		"retryable error with a list of details": {
			edit: func(f *turnFrames) { f.frames = duringTurn(f, errorDetailsEvent([]any{agentMarker})) },
			want: errMalformed,
		},
		"retryable error without a message": {
			edit: func(f *turnFrames) { f.frames = duringTurn(f, errorDetailsEvent(map[string]any{})) },
			want: errMalformed,
		},
		"retryable error with a null message": {
			edit: func(f *turnFrames) { f.frames = duringTurn(f, errorDetailsEvent(map[string]any{"message": nil})) },
			want: errMalformed,
		},
		"retryable error with a numeric message": {
			edit: func(f *turnFrames) { f.frames = duringTurn(f, errorDetailsEvent(map[string]any{"message": 1})) },
			want: errMalformed,
		},
		"early retryable error with malformed details": {
			edit: func(f *turnFrames) { f.frames = append([]any{errorDetailsEvent(false)}, f.frames...) },
			want: errMalformed,
		},
		"too many items": {edit: func(f *turnFrames) { f.frames = fillerItems(f, maxTurnItems, 0) }, want: errTurn},
		"too many item ID bytes": {
			edit: func(f *turnFrames) { f.frames = fillerItems(f, 4, maxItemIDBytes/4) },
			want: errTurn,
		},
		"lifecycle without params": {
			edit: func(f *turnFrames) { f.frames = []any{f.response, map[string]any{"method": turnStartedMethod}} },
			want: errMalformed,
		},
	}
}

func turnIdentityCases(t *testing.T) map[string]rejectedTurn {
	other := func(frame map[string]any, field string) func(*turnFrames) {
		return func(*turnFrames) { params(frame)[field] = otherID }
	}
	cases := map[string]rejectedTurn{
		"early start of another turn": {
			edit: func(f *turnFrames) {
				early := copyFrame(t, f.started)
				turnOf(early)["id"] = otherID
				f.frames = append([]any{early}, f.frames...)
			},
		},
		"early item of another turn": {
			edit: func(f *turnFrames) {
				early := copyFrame(t, f.itemStarted)
				params(early)["turnId"] = otherID
				f.frames = append([]any{early}, f.frames...)
			},
		},
		"response for another turn": {edit: func(f *turnFrames) {
			turnOf(f.response)["id"] = otherID
			f.frames = []any{f.started, f.response, f.completed}
		}},
		"start of another turn":      {edit: func(f *turnFrames) { turnOf(f.started)["id"] = otherID }},
		"completion of another turn": {edit: func(f *turnFrames) { turnOf(f.completed)["id"] = otherID }},
		"start without turn": {
			edit: func(f *turnFrames) {
				params(f.started)["turnId"] = "turn-fixture-1"
				delete(params(f.started), "turn")
			},
		},
		"start without thread": {edit: func(f *turnFrames) { delete(params(f.started), "threadId") }},
		"delta of another turn": {
			edit: func(f *turnFrames) {
				f.frames = append([]any{f.response, f.started, scoped("item/agentMessage/delta", "thread-fixture-1", otherID)}, f.frames[2:]...)
			},
		},
		"delta of another thread": {
			edit: func(f *turnFrames) {
				f.frames = append([]any{f.response, f.started, scoped("item/agentMessage/delta", otherID, "turn-fixture-1")}, f.frames[2:]...)
			},
		},
		"retryable error of another turn": {
			edit: func(f *turnFrames) {
				event := errorEvent(true)
				params(event)["turnId"] = otherID
				f.frames = duringTurn(f, event)
			},
		},
		"retryable error without scope": {
			edit: func(f *turnFrames) {
				event := errorEvent(true)
				delete(params(event), "threadId")
				delete(params(event), "turnId")
				f.frames = duringTurn(f, event)
			},
		},
		"usage after completion for another turn": {
			edit: func(f *turnFrames) {
				late := copyFrame(t, f.usage)
				params(late)["turnId"] = otherID
				f.frames = append(f.frames, late)
			},
		},
	}
	for _, step := range []struct {
		name  string
		frame func(*turnFrames) map[string]any
	}{
		{"start", func(f *turnFrames) map[string]any { return f.started }},
		{"item start", func(f *turnFrames) map[string]any { return f.itemStarted }},
		{"item completion", func(f *turnFrames) map[string]any { return f.itemCompleted }},
		{"usage", func(f *turnFrames) map[string]any { return f.usage }},
		{"completion", func(f *turnFrames) map[string]any { return f.completed }},
	} {
		cases[step.name+" of another thread"] = rejectedTurn{edit: func(f *turnFrames) { other(step.frame(f), "threadId")(f) }}
	}
	for _, step := range []string{"item start", "item completion", "usage"} {
		cases[step+" of another turn"] = rejectedTurn{edit: func(f *turnFrames) {
			frame := map[string]map[string]any{"item start": f.itemStarted, "item completion": f.itemCompleted, "usage": f.usage}[step]
			other(frame, "turnId")(f)
		}}
	}
	for name, tc := range cases {
		tc.want = errTurnIdentity
		cases[name] = tc
	}
	return cases
}

func TestRunTurnRejectsAnUnmatchedTurn(t *testing.T) {
	cases := turnOutcomeCases()
	for name, tc := range turnOrderCases() {
		cases[name] = tc
	}
	for name, tc := range turnIdentityCases(t) {
		cases[name] = tc
	}
	for name, frame := range map[string]func(*turnFrames) map[string]any{
		"response":   func(f *turnFrames) map[string]any { return f.response },
		"start":      func(f *turnFrames) map[string]any { return f.started },
		"completion": func(f *turnFrames) map[string]any { return f.completed },
	} {
		for kind, edit := range map[string]func(map[string]any){
			"missing":   func(turn map[string]any) { delete(turn, "items") },
			"null":      func(turn map[string]any) { turn["items"] = nil },
			"non-array": func(turn map[string]any) { turn["items"] = map[string]any{} },
		} {
			cases[name+" with "+kind+" items"] = rejectedTurn{
				edit: func(f *turnFrames) { edit(turnOf(frame(f))) },
				want: errMalformed,
			}
		}
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			a, root := turnAttempt(t, func(_ *threadReply, f *turnFrames) { tc.edit(f) })
			turn, err := runFixtureTurn(t, a)
			if turn != (Turn{}) || !errors.Is(err, tc.want) {
				t.Fatalf("runTurn = %+v, %v; want %v", turn, err, tc.want)
			}
			if strings.Contains(err.Error(), agentMarker) {
				t.Errorf("error %v repeats server text", err)
			}
			assertEmpty(t, root)
			assertNoAssignment(t, a)
		})
	}
}

func TestRunTurnRejectsApprovalAndInputRequests(t *testing.T) {
	for _, method := range []string{
		"item/commandExecution/requestApproval",
		"item/fileChange/requestApproval",
		"item/permissions/requestApproval",
		"item/tool/requestUserInput",
		"mcpServer/elicitation/request",
		"account/chatgptAuthTokens/refresh",
	} {
		for name, place := range map[string]func(*turnFrames, map[string]any) []any{
			"before the response": func(f *turnFrames, request map[string]any) []any {
				return append([]any{request}, f.frames...)
			},
			"during the turn": func(f *turnFrames, request map[string]any) []any {
				return []any{f.response, f.started, f.itemStarted, request, f.itemCompleted, f.completed}
			},
		} {
			t.Run(method+" "+name, func(t *testing.T) {
				a, root := turnAttempt(t, func(_ *threadReply, f *turnFrames) { f.frames = place(f, peerRequest(method)) })
				turn, err := runFixtureTurn(t, a)
				if turn != (Turn{}) || !errors.Is(err, errUnauthorizedRequest) {
					t.Fatalf("runTurn = %+v, %v; want %v", turn, err, errUnauthorizedRequest)
				}
				assertEmpty(t, root)
				want := []byte(`{"id":"request-1","error":{"code":-32000,"message":"request rejected by dumb-factory"}}`)
				if got := strings.TrimSuffix(testcmd.Read(peerFile(a, laterFramesFile)), "\n"); !codexpeer.SameJSON([]byte(got), want) {
					t.Errorf("rejection = %s, want %s", got, want)
				}
			})
		}
	}
}

func TestRunTurnRejectsARequestAfterCompletion(t *testing.T) {
	a, root := turnAttempt(t, func(_ *threadReply, f *turnFrames) {
		f.frames = append(f.frames, peerRequest("item/commandExecution/requestApproval"))
	})
	turn, err := runFixtureTurn(t, a)
	if turn != (Turn{}) || !errors.Is(err, errUnauthorizedRequest) {
		t.Fatalf("runTurn = %+v, %v; want %v", turn, err, errUnauthorizedRequest)
	}
	assertEmpty(t, root)
	assertNoAssignment(t, a)
}

func TestRunTurnReportsARefusedTurn(t *testing.T) {
	a, root := turnAttempt(t, func(_ *threadReply, f *turnFrames) {
		f.frames = []any{map[string]any{"id": 4, "error": map[string]any{"code": -32602, "message": agentMarker}}}
	})
	turn, err := runFixtureTurn(t, a)
	var refused *rpcError
	if turn != (Turn{}) || !errors.As(err, &refused) || refused.code != -32602 {
		t.Fatalf("runTurn = %+v, %v; want the refusal code", turn, err)
	}
	if strings.Contains(err.Error(), agentMarker) {
		t.Errorf("error %v repeats the server message", err)
	}
	assertEmpty(t, root)
	assertNoAssignment(t, a)
}
