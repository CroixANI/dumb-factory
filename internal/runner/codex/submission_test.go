package codex

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"strconv"
	"strings"
	"testing"

	"dumb-factory/internal/mcp"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
	"dumb-factory/internal/testcmd/codexpeer"
)

const publishKey = "fixture/publish"

func publishDirective(frame json.RawMessage) (json.RawMessage, json.RawMessage) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(frame, &fields) != nil || fields[publishKey] == nil {
		return frame, nil
	}
	arguments := fields[publishKey]
	delete(fields, publishKey)
	data, err := json.Marshal(fields)
	testcmd.Must(err)
	return data, arguments
}

func registeredArgs(args []string) []string {
	overrides, _ := codexpeer.Overrides(args)
	for _, override := range overrides {
		if !strings.HasPrefix(override, serversConfig+"={") {
			continue
		}
		_, rest, _ := strings.Cut(override, "args=[")
		var values []string
		for strings.HasPrefix(rest, `"`) {
			quoted, err := strconv.QuotedPrefix(rest)
			testcmd.Must(err)
			value, err := strconv.Unquote(quoted)
			testcmd.Must(err)
			values = append(values, value)
			rest = strings.TrimPrefix(rest[len(quoted):], ",")
		}
		return values
	}
	return nil
}

func publish(args []string, arguments json.RawMessage) {
	endpoint, err := submissionEndpoint(args)
	testcmd.Must(err)
	frame, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{
		"name": endpoint.Name(), "arguments": arguments,
		"_meta": map[string]any{"io.modelcontextprotocol/protocolVersion": "2026-07-28", "io.modelcontextprotocol/clientCapabilities": map[string]any{}},
	}})
	testcmd.Must(err)
	testcmd.Must(mcp.Serve(bytes.NewReader(append(frame, '\n')), io.Discard, endpoint))
}

func submissionEndpoint(args []string) (runner.SubmissionEndpoint, error) {
	return endpointFor(registeredArgs(args))
}

func endpointFor(child []string) (runner.SubmissionEndpoint, error) {
	var scope store.AttemptScope
	flags := flag.NewFlagSet("mcp", flag.PanicOnError)
	flags.StringVar(&scope.Repository, "repo", "", "")
	flags.IntVar(&scope.Issue, "issue", 0, "")
	flags.StringVar(&scope.Run, "run", "", "")
	flags.StringVar(&scope.Role, "role", "", "")
	flags.BoolVar(&scope.Edit, "edit", false, "")
	flags.IntVar(&scope.Round, "round", 0, "")
	flags.StringVar(&scope.Base, "base", "", "")
	flags.StringVar(&scope.Head, "head", "", "")
	id := flags.String("attempt", "", "")
	dir := flags.String("attempt-dir", "", "")
	testcmd.Must(flags.Parse(child[1:]))
	return store.OpenSubmissionEndpoint(*dir, *id, scope)
}

func toolItem(frame map[string]any) map[string]any {
	return params(frame)["item"].(map[string]any)
}

func reviewArguments(verdict string) map[string]any {
	return map[string]any{"verdict": verdict, "summary": "Synthetic summary.", "comments": []any{}}
}

func secondSubmission(t *testing.T, f *turnFrames) (map[string]any, map[string]any) {
	t.Helper()
	started, completed := copyFrame(t, f.itemStarted), copyFrame(t, f.itemCompleted)
	toolItem(started)["id"], toolItem(completed)["id"] = "item-fixture-3", "item-fixture-3"
	return started, completed
}

func TestRunTurnAcceptsTheAssignedSubmission(t *testing.T) {
	for name, edit := range map[string]func(*turnFrames){
		"fixture exchange": nil,
		"explicit success flag": func(f *turnFrames) {
			toolItem(f.itemCompleted)["result"].(map[string]any)["isError"] = false
		},
		"agent text before the submission": func(f *turnFrames) {
			text := notice(itemStartedMethod, map[string]any{"threadId": "thread-fixture-1", "turnId": "turn-fixture-1", "item": map[string]any{"type": "agentMessage", "id": "item-fixture-2", "text": `{"verdict":"request_changes"}`}})
			f.frames = []any{f.response, f.started, text, f.itemStarted, f.itemCompleted, f.usage, f.completed}
		},
	} {
		t.Run(name, func(t *testing.T) {
			a, root := turnAttempt(t, func(_ *threadReply, f *turnFrames) {
				if edit != nil {
					edit(f)
				}
			})
			turn, err := runFixtureTurn(t, a)
			if err != nil || turn.ID != "turn-fixture-1" {
				t.Fatalf("runTurn = %+v, %v; want the fixture turn", turn, err)
			}
			if turn.Submission.Review == nil || turn.Submission.Review.Verdict != "approve" || turn.Submission.Coder != nil {
				t.Errorf("submission = %+v, want the approved fixture review", turn.Submission)
			}
			assertEmpty(t, root)
		})
	}
}

func TestRunTurnNamesTheRejectedToolCall(t *testing.T) {
	acknowledged := func(text string) map[string]any {
		return map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}, "structuredContent": nil}
	}
	callError := func(message string) map[string]any {
		return map[string]any{"message": message + agentMarker}
	}
	for name, tc := range map[string]struct {
		status        string
		result, error any
		want          string
	}{
		"approval refusal": {failedStatus, nil, callError("MCP tool call requires approval, but approval policy is never "), "approval required"},
		"MCP error":        {failedStatus, nil, callError("tool call error: Caused by: Mcp error: -32602: "), "MCP error -32602"},
		"other call error": {failedStatus, nil, callError(""), "unclassified call error"},
		"malformed error":  {failedStatus, nil, agentMarker, "unclassified call error"},
		"rejected result":  {failedStatus, acknowledged(mcp.SubmissionRejected), nil, "submission rejected by the MCP server"},
		"failed status":    {failedStatus, acknowledged(mcp.SubmissionAccepted), nil, "no successful completion status"},
		"other reply":      {completedStatus, acknowledged(agentMarker), nil, "unexpected acknowledgement"},
	} {
		t.Run(name, func(t *testing.T) {
			a, root := turnAttempt(t, func(_ *threadReply, f *turnFrames) {
				item := toolItem(f.itemCompleted)
				item["status"], item["result"], item["error"] = tc.status, tc.result, tc.error
			})
			turn, err := runFixtureTurn(t, a)
			if turn != (Turn{}) || !errors.Is(err, errSubmission) || !strings.Contains(err.Error(), "failed tool call: "+tc.want) {
				t.Fatalf("runTurn = %+v, %v; want %q", turn, err, tc.want)
			}
			if strings.Contains(err.Error(), agentMarker) {
				t.Errorf("the error repeats the tool call reply: %v", err)
			}
			assertEmpty(t, root)
		})
	}
}

func submissionCases(t *testing.T) map[string]rejectedTurn {
	return map[string]rejectedTurn{
		"text alone": {
			edit: func(f *turnFrames) {
				text := copyFrame(t, f.itemStarted)
				delete(text, publishKey)
				params(text)["item"] = map[string]any{"type": "agentMessage", "id": "item-fixture-2", "text": `{"verdict":"approve","summary":"Synthetic summary.","comments":[]}`}
				done := copyFrame(t, text)
				done["method"] = itemCompletedMethod
				f.frames = []any{f.response, f.started, text, done, f.usage, f.completed}
			},
			want: errSubmission,
		},
		"missing submission": {
			edit: func(f *turnFrames) { f.frames = []any{f.response, f.started, f.usage, f.completed} },
			want: errSubmission,
		},
		"unfinished submission": {
			edit: func(f *turnFrames) { f.frames = []any{f.response, f.started, f.itemStarted, f.usage, f.completed} },
			want: errSubmission,
		},
		"duplicate submission after completion": {
			edit: func(f *turnFrames) {
				started, completed := secondSubmission(t, f)
				f.frames = []any{f.response, f.started, f.itemStarted, f.itemCompleted, started, completed, f.completed}
			},
			want: errSubmission,
		},
		"concurrent duplicate submission": {
			edit: func(f *turnFrames) {
				started, completed := secondSubmission(t, f)
				f.frames = []any{f.response, f.started, f.itemStarted, started, f.itemCompleted, completed, f.completed}
			},
			want: errSubmission,
		},
		"retry after a rejected submission": {
			edit: func(f *turnFrames) {
				started, completed := secondSubmission(t, f)
				toolItem(f.itemStarted)["arguments"] = reviewArguments("maybe")
				delete(f.itemStarted, publishKey)
				f.frames = []any{f.response, f.started, f.itemStarted, started, completed, f.completed}
			},
			want: errSubmission,
		},
		"completion without a published result": {
			edit: func(f *turnFrames) { delete(f.itemStarted, publishKey) },
			want: errSubmission,
		},
		"published result differs from the tool call": {
			edit: func(f *turnFrames) { f.itemStarted[publishKey] = reviewArguments("approve") },
			want: errSubmission,
		},
		"changed arguments at completion": {
			edit: func(f *turnFrames) { toolItem(f.itemCompleted)["arguments"] = reviewArguments("approve") },
			want: errSubmission,
		},
		"changed tool at completion": {
			edit: func(f *turnFrames) { toolItem(f.itemCompleted)["tool"] = "submit_result" },
			want: errSubmission,
		},
		"started submission not in progress": {
			edit: func(f *turnFrames) { toolItem(f.itemStarted)["status"] = "completed" },
			want: errSubmission,
		},
		"started submission with an error": {
			edit: func(f *turnFrames) { toolItem(f.itemStarted)["error"] = map[string]any{"message": agentMarker} },
			want: errSubmission,
		},
		"started submission with a result": {
			edit: func(f *turnFrames) {
				toolItem(f.itemStarted)["result"] = toolItem(copyFrame(t, f.itemCompleted))["result"]
			},
			want: errSubmission,
		},
		"completion of an unstarted tool call": {
			edit: func(f *turnFrames) {
				text := copyFrame(t, f.itemStarted)
				delete(text, publishKey)
				params(text)["item"] = map[string]any{"type": "agentMessage", "id": "item-fixture-1", "text": agentMarker}
				f.frames = []any{f.response, f.started, text, f.itemCompleted, f.completed}
			},
			want: errSubmission,
		},
	}
}

func submissionFailureCases() map[string]rejectedTurn {
	return map[string]rejectedTurn{
		"tool failure": {
			edit: func(f *turnFrames) {
				item := toolItem(f.itemCompleted)
				item["status"], item["result"], item["error"] = "failed", nil, map[string]any{"message": agentMarker}
			},
			want: errSubmission,
		},
		"tool error with a completed status": {
			edit: func(f *turnFrames) { toolItem(f.itemCompleted)["error"] = map[string]any{"message": agentMarker} },
			want: errSubmission,
		},
		"tool result marked as an error": {
			edit: func(f *turnFrames) { toolItem(f.itemCompleted)["result"].(map[string]any)["isError"] = true },
			want: errSubmission,
		},
		"empty acknowledgement": {
			edit: func(f *turnFrames) { toolItem(f.itemCompleted)["result"] = map[string]any{} },
			want: errSubmission,
		},
		"malformed acknowledgement content": {
			edit: func(f *turnFrames) {
				toolItem(f.itemCompleted)["result"] = map[string]any{"content": mcp.SubmissionAccepted}
			},
			want: errSubmission,
		},
		"extra acknowledgement content": {
			edit: func(f *turnFrames) {
				result := toolItem(f.itemCompleted)["result"].(map[string]any)
				result["content"] = append(result["content"].([]any), map[string]any{"type": "text", "text": agentMarker})
			},
			want: errSubmission,
		},
		"negative acknowledgement without an error flag": {
			edit: func(f *turnFrames) {
				toolItem(f.itemCompleted)["result"] = map[string]any{"content": []any{map[string]any{"type": "text", "text": "Submission rejected"}}}
			},
			want: errSubmission,
		},
		"missing tool result": {
			edit: func(f *turnFrames) { toolItem(f.itemCompleted)["result"] = nil },
			want: errSubmission,
		},
		"unfinished tool status": {
			edit: func(f *turnFrames) { toolItem(f.itemCompleted)["status"] = "inProgress" },
			want: errSubmission,
		},
		"invalid arguments": {
			edit: func(f *turnFrames) {
				toolItem(f.itemStarted)["arguments"], toolItem(f.itemCompleted)["arguments"] = reviewArguments("maybe"), reviewArguments("maybe")
				delete(f.itemStarted, publishKey)
			},
			want: errSubmission,
		},
		"failed turn after the submission": {
			edit: func(f *turnFrames) {
				turnOf(f.completed)["status"], turnOf(f.completed)["error"] = "failed", map[string]any{"message": agentMarker}
			},
			want: errTurnFailed,
		},
		"non-retryable error after the submission": {
			edit: func(f *turnFrames) {
				f.frames = []any{f.response, f.started, f.itemStarted, f.itemCompleted, errorEvent(false), f.completed}
			},
			want: errTurnFailed,
		},
		"oversized error followed by success": {
			edit: func(f *turnFrames) {
				event := errorEvent(true)
				params(event)["error"] = map[string]any{"message": strings.Repeat("x", maxFrame)}
				f.frames = []any{f.response, f.started, f.itemStarted, f.itemCompleted, event, f.usage, f.completed}
			},
			want: errOversized,
		},
	}
}

func submissionIdentityCases(t *testing.T) map[string]rejectedTurn {
	return map[string]rejectedTurn{
		"submission to a stale attempt": {
			edit: func(f *turnFrames) {
				toolItem(f.itemStarted)["server"], toolItem(f.itemCompleted)["server"] = serverPrefix+strings.Repeat("0", 32), serverPrefix+strings.Repeat("0", 32)
				delete(f.itemStarted, publishKey)
			},
			want: errUnassignedTool,
		},
		"tool of the other role": {
			edit: func(f *turnFrames) {
				toolItem(f.itemStarted)["tool"], toolItem(f.itemCompleted)["tool"] = "submit_result", "submit_result"
				delete(f.itemStarted, publishKey)
			},
			want: errUnassignedTool,
		},
		"another tool call after the submission": {
			edit: func(f *turnFrames) {
				started, completed := secondSubmission(t, f)
				toolItem(started)["server"], toolItem(completed)["server"] = otherID, otherID
				delete(started, publishKey)
				f.frames = []any{f.response, f.started, f.itemStarted, f.itemCompleted, started, completed, f.completed}
			},
			want: errUnassignedTool,
		},
	}
}

func liveItemCases() map[string]rejectedTurn {
	cases := make(map[string]rejectedTurn)
	for _, method := range []string{itemStartedMethod, itemCompletedMethod} {
		for name, item := range map[string]map[string]any{
			"missing": {"id": otherID},
			"null":    {"id": otherID, "type": nil},
			"empty":   {"id": otherID, "type": ""},
			"blank":   {"id": otherID, "type": "  "},
		} {
			method, item := method, item
			cases[method+" with "+name+" type"] = rejectedTurn{
				edit: func(f *turnFrames) {
					event := func(kind string) map[string]any {
						fields := map[string]any{"id": otherID, "type": "agentMessage"}
						if kind == method {
							fields = item
						}
						return notice(kind, map[string]any{"threadId": fixtureThread, "turnId": fixtureTurn, "item": fields})
					}
					turnOf(f.completed)["items"] = []any{}
					f.frames = []any{f.response, f.started, f.itemStarted, f.itemCompleted, event(itemStartedMethod), event(itemCompletedMethod), f.completed}
				},
				want: errTurn,
			}
		}
	}
	return cases
}

func terminalItemCases(t *testing.T) map[string]rejectedTurn {
	reported := func(f *turnFrames) map[string]any {
		return toolItem(copyFrame(t, f.itemCompleted))
	}
	return map[string]rejectedTurn{
		"completed turn reports the submission as failed": {
			edit: func(f *turnFrames) {
				item := reported(f)
				item["status"], item["result"], item["error"] = "failed", nil, map[string]any{"message": agentMarker}
				turnOf(f.completed)["items"] = []any{item}
			},
			want: errSubmission,
		},
		"completed turn reports a second submission": {
			edit: func(f *turnFrames) {
				second := reported(f)
				second["id"] = "item-fixture-3"
				turnOf(f.completed)["items"] = []any{reported(f), second}
			},
			want: errSubmission,
		},
		"completed turn repeats the submission": {
			edit: func(f *turnFrames) { turnOf(f.completed)["items"] = []any{reported(f), reported(f)} },
			want: errSubmission,
		},
		"completed turn with a full view omits the submission": {
			edit: func(f *turnFrames) {
				turnOf(f.completed)["itemsView"] = "full"
			},
			want: errSubmission,
		},
		"completed turn with an unknown view omits the submission": {
			edit: func(f *turnFrames) {
				turnOf(f.completed)["itemsView"] = "partial"
			},
			want: errSubmission,
		},
		"completed turn without a view omits the submission": {
			edit: func(f *turnFrames) {
				delete(turnOf(f.completed), "itemsView")
				turnOf(f.completed)["items"] = []any{map[string]any{"type": "agentMessage", "id": "item-fixture-2", "text": agentMarker}}
			},
			want: errSubmission,
		},
		"completed turn with a malformed item": {
			edit: func(f *turnFrames) { turnOf(f.completed)["items"] = []any{agentMarker} },
			want: errMalformed,
		},
		"completed turn with a null item beside the submission": {
			edit: func(f *turnFrames) { turnOf(f.completed)["items"] = []any{reported(f), nil} },
			want: errMalformed,
		},
		"completed turn with an empty item beside the submission": {
			edit: func(f *turnFrames) { turnOf(f.completed)["items"] = []any{map[string]any{}, reported(f)} },
			want: errMalformed,
		},
		"completed turn with an item without an ID": {
			edit: func(f *turnFrames) {
				turnOf(f.completed)["items"] = []any{reported(f), map[string]any{"type": "agentMessage", "text": agentMarker}}
			},
			want: errMalformed,
		},
		"completed turn with a blank item type": {
			edit: func(f *turnFrames) {
				turnOf(f.completed)["items"] = []any{reported(f), map[string]any{"id": otherID, "type": "  "}}
			},
			want: errMalformed,
		},
		"completed turn with an item without a type": {
			edit: func(f *turnFrames) {
				turnOf(f.completed)["items"] = []any{reported(f), map[string]any{"id": "item-fixture-2", "text": agentMarker}}
			},
			want: errMalformed,
		},
	}
}

func TestRunTurnRejectsAnUnverifiedSubmission(t *testing.T) {
	cases := submissionCases(t)
	for _, group := range []map[string]rejectedTurn{submissionFailureCases(), submissionIdentityCases(t), liveItemCases(), terminalItemCases(t)} {
		for name, tc := range group {
			cases[name] = tc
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
