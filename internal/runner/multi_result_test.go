package runner

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"
)

//go:embed testdata/claude-background-result.jsonl
var claudeBackgroundResultJSONL string

const (
	backgroundOrigin = `"origin":{"kind":"task-notification"},`
	mainTurnMessage  = `{"type":"assistant","parent_tool_use_id":null,"message":{"id":"m9","content":[{"type":"text","text":"more"}]}}`
	approvePayload   = `{"verdict":"approve","summary":"approved","comments":[]}`
	changesPayload   = `{"verdict":"request_changes","summary":"changes","comments":[]}`
)

func claudeResult(extra, payload string) string {
	return `{"type":"result","subtype":"success","is_error":false,"session_id":"s1",` + extra + `"structured_output":` + payload + `}`
}

func checkBackgroundMetrics(t *testing.T, m Metrics) {
	t.Helper()
	checkTokens(t, "both results", m, tokenWant{input: tokens(3342), output: tokens(280), cacheRead: tokens(3000), cacheWrite: tokens(320)})
	if m.NumTurns == nil || *m.NumTurns != 15 || m.CostUSD == nil || *m.CostUSD != 0.375 {
		t.Fatalf("turns or cost miscounted: %+v", m)
	}
}

func TestReviewerAcceptsBackgroundFollowUpResult(t *testing.T) {
	dir := t.TempDir()
	r := &SubprocessReviewer{Binary: writeFakeBinary(t, dir, "claude", "claude-stream", claudeBackgroundResultJSONL), SuppressStderr: true}
	res, err := r.Review(context.Background(), "p", dir)
	if err != nil {
		t.Fatal(err)
	}
	if res.Verdict != VerdictApprove || res.Summary != "second" || res.DurationMS != 1500 || res.NumTurns != 15 || res.CostUSD != 0.375 {
		t.Fatalf("unexpected result: %+v", res)
	}
	checkBackgroundMetrics(t, res.Metrics)
}

func TestCoderCommitsOnlyTheLastBackgroundResult(t *testing.T) {
	coderPayload := func(status, files string) string {
		return `{"status":"` + status + `","prUrl":null,"branch":"feat/x","summary":"s","files":` + files + `}`
	}
	first := `{"verdict":"approve","summary":"first","comments":[]}`
	second := `{"verdict":"approve","summary":"second","comments":[]}`
	for _, tc := range []struct {
		name, last, wantStatus, wantFiles string
	}{
		{"later success", coderPayload("success", `["a.go","b.go"]`), "success", "a.go b.go"},
		{"later failure", coderPayload("failed", `[]`), "failed", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream := strings.NewReplacer(first, coderPayload("success", `["a.go"]`), second, tc.last).Replace(claudeBackgroundResultJSONL)
			dir := t.TempDir()
			var committed []string
			c := &SubprocessCoder{Binary: writeFakeBinary(t, dir, "claude", "claude-stream", stream), SuppressStderr: true,
				BeginEdits: func(context.Context, string) (string, func(context.Context, []string, string) error, error) {
					return "feat/x", func(_ context.Context, files []string, _ string) error {
						committed = append(committed, files...)
						return nil
					}, nil
				}}
			res, err := c.Run(context.Background(), "p", dir)
			if err != nil {
				t.Fatal(err)
			}
			if res.Status != tc.wantStatus || strings.Join(committed, " ") != tc.wantFiles {
				t.Fatalf("status=%q committed=%v", res.Status, committed)
			}
			checkBackgroundMetrics(t, res.Metrics)
		})
	}
}

func TestClaudeLastTerminalResultDecides(t *testing.T) {
	approve, changes := claudeResult("", approvePayload), claudeResult("", changesPayload)
	laterApprove, laterChanges := claudeResult(backgroundOrigin, approvePayload), claudeResult(backgroundOrigin, changesPayload)
	laterEmpty := `{"type":"result","subtype":"success","is_error":false,"session_id":"s1","num_turns":0,"result":"",` + strings.TrimSuffix(backgroundOrigin, ",") + `}`
	fromOrigin := func(origin string) string {
		return strings.Replace(laterApprove, `{"kind":"task-notification"}`, origin, 1)
	}
	indexed := func(result, index string) string {
		return strings.Replace(result, `"type":"result",`, `"type":"result","result_index":`+index+`,`, 1)
	}
	subagentMessage := strings.Replace(mainTurnMessage, `"parent_tool_use_id":null`, `"parent_tool_use_id":"tool1"`, 1)
	for _, tc := range []struct {
		name    string
		lines   []string
		verdict string
		wantErr string
	}{
		{"approval withdrawn", []string{approve, laterChanges}, VerdictRequestChanges, ""},
		{"changes resolved", []string{changes, laterApprove}, VerdictApprove, ""},
		{"three results", []string{approve, laterApprove, laterChanges}, VerdictRequestChanges, ""},
		{"batched empty result before the answer", []string{approve, laterEmpty, laterChanges}, VerdictRequestChanges, ""},
		{"report of an own subagent", []string{changes, fromOrigin(`{"kind":"peer","from":"helper","senderTaskId":"a1"}`)}, VerdictApprove, ""},
		{"indexes in order", []string{indexed(changes, "0"), indexed(laterApprove, "1")}, VerdictApprove, ""},
		{"earlier turn limit", []string{`{"type":"result","subtype":"error_max_turns","is_error":true,"session_id":"s1"}`, laterApprove}, "", "error_max_turns"},
		{"error between two successes", []string{approve, strings.Replace(laterApprove, `"is_error":false`, `"is_error":true`, 1), laterApprove}, "", "error envelope"},
		{"message from another session", []string{changes, fromOrigin(`{"kind":"peer","from":"uds:x","verifiedPeerPid":7}`)}, "", "contradictory"},
		{"peer that names a task and a session", []string{changes, fromOrigin(`{"kind":"peer","from":"x","senderTaskId":"a1","fromSession":"s9"}`)}, "", "contradictory"},
		{"peer that names a task and a process", []string{changes, fromOrigin(`{"kind":"peer","from":"x","senderTaskId":"a1","verifiedPeerPid":7}`)}, "", "contradictory"},
		{"channel message", []string{changes, fromOrigin(`{"kind":"channel","server":"x"}`)}, "", "contradictory"},
		{"coordinator message", []string{changes, fromOrigin(`{"kind":"coordinator"}`)}, "", "contradictory"},
		{"unclassified message", []string{changes, fromOrigin(`{"kind":"unclassified"}`)}, "", "contradictory"},
		{"unknown origin", []string{changes, fromOrigin(`{"kind":"new-kind"}`)}, "", "contradictory"},
		{"unreadable origin", []string{changes, fromOrigin(`"task-notification"`)}, "", "contradictory"},
		{"external event", []string{changes, fromOrigin(`{"kind":"task-notification","subkind":"external-event"}`)}, "", "contradictory"},
		{"scheduled trigger", []string{changes, fromOrigin(`{"kind":"task-notification","subkind":"scheduled-trigger"}`)}, "", "contradictory"},
		{"notification from another session", []string{changes, fromOrigin(`{"kind":"task-notification","subkind":"peer-send-message"}`)}, "", "contradictory"},
		{"first result of a foreign turn", []string{fromOrigin(`{"kind":"peer","from":"uds:x"}`)}, "", "contradictory"},
		{"follow-up without a session", []string{changes, strings.Replace(laterApprove, `"session_id":"s1",`, "", 1)}, "", "contradictory"},
		{"first result without a session", []string{strings.Replace(changes, `"session_id":"s1",`, "", 1), laterApprove}, "", "contradictory"},
		{"repeated index", []string{indexed(approve, "0"), indexed(laterChanges, "1"), indexed(laterApprove, "0")}, "", "contradictory"},
		{"lost result between two", []string{indexed(approve, "0"), indexed(laterApprove, "2")}, "", "contradictory"},
		{"lost first result", []string{indexed(approve, "1")}, "", "contradictory"},
		{"unreadable index", []string{indexed(approve, `"0"`)}, "", "contradictory"},
		{"automatic continuation", []string{approve, strings.Replace(laterChanges, "task-notification", "auto-continuation", 1)}, VerdictRequestChanges, ""},
		{"subagent message after the result", []string{approve, subagentMessage}, VerdictApprove, ""},
		{"task events after the result", []string{approve, `{"type":"system","subtype":"task_notification","status":"stopped"}`}, VerdictApprove, ""},
		{"later error", []string{approve, strings.Replace(laterApprove, `"is_error":false`, `"is_error":true`, 1)}, "", "error envelope"},
		{"later error subtype", []string{approve, `{"type":"result","subtype":"error_max_structured_output_retries","is_error":false,"origin":{"kind":"task-notification"}}`}, "", "error envelope"},
		{"later result without output", []string{approve, laterEmpty}, "", "no structured output"},
		{"later result quoting a verdict", []string{approve, `{"type":"result","is_error":false,"session_id":"s1","origin":{"kind":"task-notification"},"result":"{\"verdict\":\"approve\",\"summary\":\"x\",\"comments\":[]}"}`}, "", "no structured output"},
		{"later invalid verdict", []string{approve, strings.Replace(laterApprove, `"approve"`, `"maybe"`, 1)}, "", "maybe"},
		{"later turn without a result", []string{approve, mainTurnMessage}, "", "another turn"},
		{"later turn only started", []string{approve, `{"type":"system","subtype":"init"}`}, "", "another turn"},
		{"later truncated result", []string{approve, laterChanges[:len(laterChanges)-2]}, "", "another turn"},
		{"repeated result without origin", []string{approve, approve}, "", "contradictory"},
		{"conflicting result without origin", []string{changes, approve}, "", "contradictory"},
		{"result of a new prompt", []string{approve, strings.Replace(laterApprove, "task-notification", "human", 1)}, "", "contradictory"},
		{"result of another session", []string{approve, strings.Replace(laterApprove, `"s1"`, `"s2"`, 1)}, "", "contradictory"},
		{"contradiction before a valid follow-up", []string{changes, approve, laterApprove}, "", "contradictory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := parseStream(&claudeDecoder{}, strings.Join(tc.lines, "\n"), ParseReviewOutput)
			err = classifyReviewStreamError(err)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("result = %+v, error = %v, want %q", res, err, tc.wantErr)
				}
				if want := tc.wantErr == "no structured output" || tc.wantErr == "maybe"; IsRejectedAnswer(err) != want {
					t.Fatalf("rejected answer = %t for %v, want %t", !want, err, want)
				}
				return
			}
			if err != nil || res.Verdict != tc.verdict {
				t.Fatalf("result = %+v, error = %v, want %s", res, err, tc.verdict)
			}
		})
	}
}

func TestOnlyAReviewerRejectsAFollowUpWithoutStructuredOutput(t *testing.T) {
	coderPayload := `{"status":"success","prUrl":null,"branch":"feat/x","summary":"s","files":["a.go"]}`
	empty := `{"type":"result","subtype":"success","is_error":false,"session_id":"s1","num_turns":0,"result":"","origin":{"kind":"task-notification"}}`
	for _, role := range []string{"coder", "reviewer"} {
		t.Run(role, func(t *testing.T) {
			dir := t.TempDir()
			payload := coderPayload
			if role == "reviewer" {
				payload = approvePayload
			}
			binary := writeFakeBinary(t, dir, "claude", "claude-stream", claudeResult("", payload)+"\n"+empty)
			var err error
			if role == "reviewer" {
				_, err = (&SubprocessReviewer{Binary: binary, SuppressStderr: true}).Review(context.Background(), "p", dir)
			} else {
				_, err = (&SubprocessCoder{Binary: binary, SuppressStderr: true}).Run(context.Background(), "p", dir)
			}
			if err == nil || !strings.Contains(err.Error(), "the last of 2 claude terminal results has no structured output") {
				t.Fatalf("error = %v", err)
			}
			if IsRejectedAnswer(err) != (role == "reviewer") {
				t.Fatalf("rejected answer = %t for the %s", IsRejectedAnswer(err), role)
			}
		})
	}
}

func TestClaudeOversizedTurnAfterResultFails(t *testing.T) {
	big := strings.Replace(mainTurnMessage, "more", strings.Repeat("x", 1000), 1)
	_, err := parseStreamWithLimit(&claudeDecoder{}, claudeResult("", approvePayload)+"\n"+big, ParseReviewOutput, 512)
	if !errors.Is(err, errNoTerminalResult) {
		t.Fatalf("error = %v", err)
	}
}

func TestResultTotalsKeepUnknownMetricsUnknown(t *testing.T) {
	first := `"num_turns":2,"total_cost_usd":0.5,"usage":{"input_tokens":10,"output_tokens":4},`
	for _, tc := range []struct {
		name, second string
		cost         *float64
		turns        *int
		want         tokenWant
	}{
		{"output missing", `"num_turns":1,"total_cost_usd":0.75,"usage":{"input_tokens":5},`, ptr(0.75), ptr(3), tokenWant{input: tokens(15)}},
		{"cost zeroed by a crash", `"num_turns":0,"total_cost_usd":0,"usage":{"input_tokens":0,"output_tokens":0},`, ptr(0.5), ptr(2), tokenWant{input: tokens(10), output: tokens(4)}},
		{"nothing reported", ``, nil, nil, tokenWant{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			stream := claudeResult(first, approvePayload) + "\n" + claudeResult(backgroundOrigin+tc.second, approvePayload)
			r := &SubprocessReviewer{Binary: writeFakeBinary(t, dir, "claude", "claude-stream", stream), SuppressStderr: true}
			res, err := r.Review(context.Background(), "p", dir)
			if err != nil {
				t.Fatal(err)
			}
			checkTokens(t, tc.name, res.Metrics, tc.want)
			if !equalPtr(res.Metrics.CostUSD, tc.cost) || !equalPtr(res.Metrics.NumTurns, tc.turns) {
				t.Fatalf("metrics = %+v", res.Metrics)
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }

func equalPtr[T comparable](a, b *T) bool {
	return a == b || a != nil && b != nil && *a == *b
}

func TestQuotaFollowsTheLastClaudeResult(t *testing.T) {
	reset := time.Now().Add(2 * time.Hour).Truncate(time.Second)
	rejected := fmt.Sprintf(`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":%d}}`, reset.Unix())
	success := claudeResult(`"num_turns":3,`, approvePayload)
	empty := `{"type":"result","subtype":"success","is_error":false,"session_id":"s1","num_turns":0,"result":"","origin":{"kind":"task-notification"}}`
	limit := `{"type":"result","subtype":"success","is_error":true,"session_id":"s1","result":"You've hit your 5-hour limit"}`
	attributed := strings.Replace(limit, `"result":"You`, backgroundOrigin+`"result":"You`, 1)
	unrelated := strings.Replace(attributed, "You've hit your 5-hour limit", "Connection lost", 1)
	for _, tc := range []struct {
		name  string
		lines []string
		quota bool
	}{
		{"limit in the follow-up", []string{success, rejected, attributed}, true},
		{"limit without origin", []string{success, rejected, limit}, true},
		{"limit before an unrelated failure", []string{rejected, success, unrelated}, false},
		{"limit before a success", []string{rejected, limit, claudeResult(backgroundOrigin+`"num_turns":1,`, approvePayload)}, true},
		{"limit before an empty result and a failure", []string{success, rejected, empty, unrelated}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			binary := writeFakeBinary(t, dir, "claude", "claude-stream", strings.Join(tc.lines, "\n"))
			_, err := (&SubprocessReviewer{Binary: binary, SuppressStderr: true}).Review(context.Background(), "p", dir)
			qe, ok := AsQuotaError(err)
			if ok != tc.quota || ok && !qe.ResetAt.Equal(reset) {
				t.Fatalf("quota = %v, error = %v", ok, err)
			}
		})
	}
}

func TestCoderNeverCommitsARejectedStream(t *testing.T) {
	payload := `{"status":"success","prUrl":null,"branch":"feat/x","summary":"s","files":["a.go"]}`
	first, later := claudeResult("", payload), claudeResult(backgroundOrigin, payload)
	lateError := strings.Replace(later, `"is_error":false`, `"is_error":true`, 1)
	for _, tc := range []struct {
		name, mode string
		lines      []string
		wantErr    string
		accepted   bool
	}{
		{"accepted follow-up", "claude-stream", []string{first, later}, "", true},
		{"late error", "claude-stream", []string{first, lateError}, "error envelope", false},
		{"early error", "claude-stream", []string{strings.Replace(first, `"is_error":false`, `"is_error":true`, 1), later}, "error envelope", false},
		{"unfinished turn", "claude-stream", []string{first, mainTurnMessage}, "another turn", false},
		{"contradiction", "claude-stream", []string{first, first}, "contradictory", false},
		{"failed process", "claude-stream-failed", []string{first, later}, "exited after", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			var logs strings.Builder
			commits := 0
			c := &SubprocessCoder{Binary: writeFakeBinary(t, dir, "claude", tc.mode, strings.Join(tc.lines, "\n")), SuppressStderr: true,
				Logger: slog.New(slog.NewTextHandler(&logs, nil)),
				BeginEdits: func(context.Context, string) (string, func(context.Context, []string, string) error, error) {
					return "feat/x", func(context.Context, []string, string) error {
						commits++
						return nil
					}, nil
				}}
			_, err := c.Run(context.Background(), "p", dir)
			if tc.accepted != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want %q", err, tc.wantErr)
			}
			if tc.accepted != (commits == 1) || commits > 1 {
				t.Fatalf("commits = %d", commits)
			}
			several := tc.name != "unfinished turn"
			if strings.Contains(logs.String(), "the last one was accepted") != tc.accepted ||
				strings.Contains(logs.String(), "none was accepted") != (several && !tc.accepted) {
				t.Fatalf("misleading log: %s", logs.String())
			}
		})
	}
}

func TestReviewerRejectsFailedProcessWithSeveralResults(t *testing.T) {
	dir := t.TempDir()
	r := &SubprocessReviewer{Binary: writeFakeBinary(t, dir, "claude", "claude-stream-failed", claudeBackgroundResultJSONL), SuppressStderr: true}
	if res, err := r.Review(context.Background(), "p", dir); err == nil || !strings.Contains(err.Error(), "exited after") {
		t.Fatalf("result = %+v, error = %v", res, err)
	}
}
