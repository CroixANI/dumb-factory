package codex

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"

	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd/codexpeer"
)

const ambientServer = "ambient"

func editScope() store.AttemptScope {
	return store.AttemptScope{Edit: true, Repository: "owner/repo", Issue: 7, Run: "run-1", Role: "coder"}
}

func roleTool(t *testing.T, role string) runner.SubmissionTool {
	t.Helper()
	tool, err := runner.SubmissionToolForRole(role)
	if err != nil {
		t.Fatal(err)
	}
	return tool
}

func toolEntries(t *testing.T, tools ...runner.SubmissionTool) map[string]any {
	t.Helper()
	entries := map[string]any{}
	for _, tool := range tools {
		var schema any
		if err := json.Unmarshal(tool.InputSchema(), &schema); err != nil {
			t.Fatal(err)
		}
		entries[tool.Name()] = map[string]any{"name": tool.Name(), "inputSchema": schema}
	}
	return entries
}

func serverEntry(name string, tools map[string]any) map[string]any {
	return map[string]any{
		"authStatus": "unsupported", "name": name, "resourceTemplates": []any{}, "resources": []any{},
		"runtimeStatus": "connected", "tools": tools,
	}
}

func inventoryPageFrame(id int, cursor any, servers ...any) []any {
	return []any{map[string]any{"id": id, "result": map[string]any{"data": append([]any{}, servers...), "nextCursor": cursor}}}
}

func pageResult(r *threadReply, page int) map[string]any {
	return r.inventory[page][len(r.inventory[page])-1].(map[string]any)["result"].(map[string]any)
}

func listedServer(r *threadReply) map[string]any {
	return pageResult(r, 0)["data"].([]any)[0].(map[string]any)
}

func listedTool(r *threadReply) map[string]any {
	return listedServer(r)["tools"].(map[string]any)["submit_review"].(map[string]any)
}

func inventoryAttempt(t *testing.T, scope store.AttemptScope, edit func(*threadReply)) (Attempt, string) {
	t.Helper()
	a, root := threadAttempt(t, Settings{}, edit)
	a.Scope = scope
	return a, root
}

func inventoryRequest(t *testing.T, id int, cursor string) []byte {
	t.Helper()
	if cursor == "" {
		frame, err := json.Marshal(fixtureFrame(t, inventoryStep))
		if err != nil {
			t.Fatal(err)
		}
		return frame
	}
	frame, err := json.Marshal(map[string]any{"id": id, "method": inventoryMethod, "params": map[string]any{"threadId": "thread-fixture-1", "cursor": cursor}})
	if err != nil {
		t.Fatal(err)
	}
	return frame
}

func TestOpenSessionVerifiesTheCompleteInventory(t *testing.T) {
	for name, tc := range map[string]struct {
		scope   store.AttemptScope
		edit    func(*threadReply)
		cursors []string
	}{
		"fixture page": {scope: reviewScope()},
		"later page": {
			scope: reviewScope(),
			edit: func(r *threadReply) {
				assigned := listedServer(r)
				r.inventory = [][]any{inventoryPageFrame(3, "page 2"), inventoryPageFrame(4, "page-3", assigned), inventoryPageFrame(5, nil)}
			},
			cursors: []string{"page 2", "page-3"},
		},
		"informational notice": {
			scope: reviewScope(),
			edit: func(r *threadReply) {
				r.inventory[0] = append([]any{map[string]any{"method": informational, "params": map[string]any{}}}, r.inventory[0]...)
			},
		},
		"edit coder": {
			scope: editScope(),
			edit: func(r *threadReply) {
				listedServer(r)["tools"] = toolEntries(t, runner.EditSubmissionTool())
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			a, root := inventoryAttempt(t, tc.scope, tc.edit)
			s, err := openSession(context.Background(), a)
			if err != nil {
				t.Fatalf("openSession: %v", err)
			}
			if err := s.server.close(); err != nil {
				t.Errorf("close: %v", err)
			}
			if err := s.attempt.Cleanup(); err != nil {
				t.Error(err)
			}
			assertEmpty(t, root)
			requests := peerRequests(t, a)[1:]
			cursors := append([]string{""}, tc.cursors...)
			if len(requests) != len(cursors) {
				t.Fatalf("inventory requests = %q, want %d", requests, len(cursors))
			}
			for i, cursor := range cursors {
				if want := inventoryRequest(t, i+3, cursor); !codexpeer.SameJSON([]byte(requests[i]), want) {
					t.Errorf("inventory request %d = %s, want %s", i, requests[i], want)
				}
			}
			assertNoAssignment(t, a)
		})
	}
}

type rejectedInventory struct {
	scope store.AttemptScope
	edit  func(*threadReply)
	want  error
}

func inventoryPagingCases() map[string]rejectedInventory {
	return map[string]rejectedInventory{
		"missing assigned server": {edit: func(r *threadReply) { r.inventory = [][]any{inventoryPageFrame(3, nil)} }, want: errInventory},
		"missing data":            {edit: func(r *threadReply) { delete(pageResult(r, 0), "data") }, want: errInventory},
		"null data":               {edit: func(r *threadReply) { pageResult(r, 0)["data"] = nil }, want: errInventory},
		"missing cursor":          {edit: func(r *threadReply) { delete(pageResult(r, 0), "nextCursor") }, want: errInventory},
		"empty cursor":            {edit: func(r *threadReply) { pageResult(r, 0)["nextCursor"] = "" }, want: errInventory},
		"malformed cursor":        {edit: func(r *threadReply) { pageResult(r, 0)["nextCursor"] = 2 }, want: errMalformed},
		"malformed data":          {edit: func(r *threadReply) { pageResult(r, 0)["data"] = "servers" }, want: errMalformed},
		"missing page": {
			edit: func(r *threadReply) { pageResult(r, 0)["nextCursor"], r.hangUp = "page-2", true },
			want: io.ErrUnexpectedEOF,
		},
		"repeated cursor": {
			edit: func(r *threadReply) {
				r.inventory = [][]any{inventoryPageFrame(3, "page-2", listedServer(r)), inventoryPageFrame(4, "page-2")}
			},
			want: errInventory,
		},
		"cursor cycle": {
			edit: func(r *threadReply) {
				r.inventory = [][]any{inventoryPageFrame(3, "page-2"), inventoryPageFrame(4, "page-3", listedServer(r)), inventoryPageFrame(5, "page-2")}
			},
			want: errInventory,
		},
		"endless pages": {
			edit: func(r *threadReply) {
				assigned := listedServer(r)
				r.inventory = nil
				for i := 0; i <= maxInventoryPages; i++ {
					r.inventory = append(r.inventory, inventoryPageFrame(3+i, "page-"+strconv.Itoa(i+2)))
				}
				r.inventory[0] = inventoryPageFrame(3, "page-2", assigned)
			},
			want: errInventory,
		},
		"additional server": {
			edit: func(r *threadReply) {
				r.inventory = [][]any{inventoryPageFrame(3, nil, listedServer(r), serverEntry(ambientServer, map[string]any{}))}
			},
			want: errInventory,
		},
		"additional server first": {
			edit: func(r *threadReply) {
				r.inventory = [][]any{inventoryPageFrame(3, nil, serverEntry(ambientServer, map[string]any{}), listedServer(r))}
			},
			want: errInventory,
		},
		"additional server on a later page": {
			edit: func(r *threadReply) {
				tools := listedServer(r)["tools"].(map[string]any)
				r.inventory = [][]any{inventoryPageFrame(3, "page-2", listedServer(r)), inventoryPageFrame(4, nil, serverEntry(ambientServer, tools))}
			},
			want: errInventory,
		},
		"repeated server": {
			edit: func(r *threadReply) {
				r.inventory = [][]any{inventoryPageFrame(3, "page-2", listedServer(r)), inventoryPageFrame(4, nil, listedServer(r))}
			},
			want: errInventory,
		},
		"other attempt server": {
			edit: func(r *threadReply) { listedServer(r)["name"] = serverPrefix + strings.Repeat("0", 32) },
			want: errInventory,
		},
	}
}

func inventoryServerCases(t *testing.T) map[string]rejectedInventory {
	return map[string]rejectedInventory{
		"starting server":           {edit: func(r *threadReply) { listedServer(r)["runtimeStatus"] = "starting" }, want: errInventory},
		"failed server":             {edit: func(r *threadReply) { listedServer(r)["runtimeStatus"] = "failed" }, want: errInventory},
		"unreported runtime status": {edit: func(r *threadReply) { delete(listedServer(r), "runtimeStatus") }, want: errInventory},
		"login required":            {edit: func(r *threadReply) { listedServer(r)["authStatus"] = "notLoggedIn" }, want: errInventory},
		"server resources": {
			edit: func(r *threadReply) {
				listedServer(r)["resources"] = []any{map[string]any{"uri": "file:///fixture", "name": "fixture"}}
			},
			want: errInventory,
		},
		"resource templates": {edit: func(r *threadReply) { listedServer(r)["resourceTemplates"] = []any{map[string]any{}} }, want: errInventory},
		"missing resources":  {edit: func(r *threadReply) { delete(listedServer(r), "resources") }, want: errInventory},
		"wrong schema": {
			edit: func(r *threadReply) { listedTool(r)["inputSchema"] = map[string]any{"type": "object"} },
			want: errInventory,
		},
		"extended schema": {
			edit: func(r *threadReply) { listedTool(r)["inputSchema"].(map[string]any)["additionalProperties"] = true },
			want: errInventory,
		},
		"missing schema": {edit: func(r *threadReply) { delete(listedTool(r), "inputSchema") }, want: errInventory},
		"renamed tool":   {edit: func(r *threadReply) { listedTool(r)["name"] = "submit_result" }, want: errInventory},
		"no tools":       {edit: func(r *threadReply) { listedServer(r)["tools"] = map[string]any{} }, want: errInventory},
		"coder tool": {
			edit: func(r *threadReply) { listedServer(r)["tools"] = toolEntries(t, runner.EditSubmissionTool()) },
			want: errInventory,
		},
		"additional tool": {
			edit: func(r *threadReply) {
				listedServer(r)["tools"] = toolEntries(t, roleTool(t, "reviewer"), runner.EditSubmissionTool())
			},
			want: errInventory,
		},
		"reviewer tool for a coder": {scope: editScope(), want: errInventory},
		"coder tool with another schema": {
			scope: editScope(),
			edit:  func(r *threadReply) { listedServer(r)["tools"] = toolEntries(t, roleTool(t, "coder")) },
			want:  errInventory,
		},
		"approval request while listing": {
			edit: func(r *threadReply) {
				request := map[string]any{"id": "request-1", "method": "item/commandExecution/requestApproval", "params": map[string]any{}}
				r.inventory[0] = append([]any{request}, r.inventory[0]...)
			},
			want: errUnexpectedTraffic,
		},
		"turn event while listing": {
			edit: func(r *threadReply) {
				event := map[string]any{"method": "turn/started", "params": map[string]any{"threadId": "thread-fixture-1"}}
				r.inventory[0] = append([]any{event}, r.inventory[0]...)
			},
			want: errUnexpectedTraffic,
		},
		"repeated started thread while listing": {
			edit: func(r *threadReply) { r.inventory[0] = append([]any{r.notice}, r.inventory[0]...) },
			want: errUnexpectedTraffic,
		},
	}
}

func TestOpenSessionRejectsAnUnverifiedInventoryBeforeAssignment(t *testing.T) {
	cases := inventoryPagingCases()
	for name, tc := range inventoryServerCases(t) {
		cases[name] = tc
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			scope := tc.scope
			if scope.Role == "" {
				scope = reviewScope()
			}
			a, root := inventoryAttempt(t, scope, tc.edit)
			s, err := openSession(context.Background(), a)
			if s != nil || !errors.Is(err, tc.want) {
				t.Fatalf("openSession = %v, %v; want %v", s, err, tc.want)
			}
			assertEmpty(t, root)
			assertNoAssignment(t, a)
		})
	}
}

func TestRunStopsBeforeTheTurnWhenTheAssignmentChanged(t *testing.T) {
	a, root := inventoryAttempt(t, reviewScope(), nil)
	changed := errors.New("assignment changed")
	calls := 0
	a.BeforeTurn = func(context.Context) error {
		calls++
		return changed
	}
	turn, report, err := Run(context.Background(), a, fixturePrompt(t))
	if !errors.Is(err, changed) || turn.Submission.Review != nil || calls != 1 {
		t.Fatalf("Run = %+v, %v after %d checks", turn, err, calls)
	}
	if report.Attempt.FailurePhase != phaseInventory || report.Attempt.TurnID != "" {
		t.Errorf("report = %+v", report.Attempt)
	}
	assertEmpty(t, root)
	assertNoAssignment(t, a)
}

func TestOpenSessionReportsARefusedInventoryPage(t *testing.T) {
	a, root := inventoryAttempt(t, reviewScope(), func(r *threadReply) {
		refusal := map[string]any{"id": 4, "error": map[string]any{"code": -32602, "message": agentMarker}}
		r.inventory = [][]any{inventoryPageFrame(3, "page-2", listedServer(r)), {refusal}}
	})
	s, err := openSession(context.Background(), a)
	var refused *rpcError
	if s != nil || !errors.As(err, &refused) || refused.code != -32602 {
		t.Fatalf("openSession = %v, %v; want the refusal code", s, err)
	}
	if strings.Contains(err.Error(), agentMarker) {
		t.Errorf("error %v repeats the server message", err)
	}
	assertEmpty(t, root)
	assertNoAssignment(t, a)
}
