package codex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"dumb-factory/internal/testcmd"
	"dumb-factory/internal/testcmd/codexpeer"
)

const (
	requestsFile       = "requests.jsonl"
	laterFramesFile    = "later-frames.jsonl"
	hangUpAfterReply   = "hang-up"
	threadStartStep    = 3
	threadReplyStep    = 4
	threadNoticeStep   = 5
	inventoryStep      = 6
	inventoryReplyStep = 7
	informational      = "fixture/informational"
	assignedServer     = "attempt-fixture"
)

func serveThread(c testcmd.Command) int {
	if _, ok := codexpeer.Overrides(c.Args); !ok {
		return 2
	}
	steps, err := codexpeer.Exchange(codexpeer.Version)
	testcmd.Must(err)
	frames := bufio.NewScanner(os.Stdin)
	frames.Buffer(nil, maxFrame)
	if err := replaySteps(frames, steps[:initializationSteps]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	script := strings.ReplaceAll(testcmd.Read(c.Data[0]), strconv.Quote(assignedServer), strconv.Quote(registeredServer(c.Args)))
	batches := strings.Split(strings.TrimSuffix(script, "\n"), "\n")
	for i := 0; frames.Scan(); i++ {
		var request struct{ Method string }
		testcmd.Must(json.Unmarshal(frames.Bytes(), &request))
		record := requestsFile
		if i >= len(batches) && request.Method != inventoryMethod {
			record = laterFramesFile
		}
		testcmd.Append(c.File(record), frames.Text()+"\n")
		if i >= len(batches) {
			continue
		}
		var batch []json.RawMessage
		testcmd.Must(json.Unmarshal([]byte(batches[i]), &batch))
		for _, frame := range batch {
			if runDirective(c, frame) {
				continue
			}
			line, arguments := publishDirective(frame)
			testcmd.Must(writeAll(os.Stdout, append(line, '\n')))
			if arguments != nil {
				publish(c.Args, arguments)
			}
		}
		if i == len(batches)-1 && len(c.Data) > 1 {
			testcmd.Must(os.Stdout.Close())
		}
	}
	return 0
}

func registeredServer(args []string) string {
	overrides, _ := codexpeer.Overrides(args)
	for _, override := range overrides {
		if rest, ok := strings.CutPrefix(override, serversConfig+"={"); ok {
			name, _, _ := strings.Cut(rest, "=")
			return name
		}
	}
	return ""
}

type threadReply struct {
	response  map[string]any
	result    map[string]any
	thread    map[string]any
	notice    map[string]any
	started   map[string]any
	frames    []any
	inventory [][]any
	turn      []any
	after     [][]any
	hangUp    bool
}

func fixtureFrame(t *testing.T, step int) map[string]any {
	t.Helper()
	steps, err := codexpeer.Exchange(codexpeer.Version)
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(steps[step].Frame))
	decoder.UseNumber()
	var frame map[string]any
	if err := decoder.Decode(&frame); err != nil {
		t.Fatal(err)
	}
	return frame
}

func newThreadReply(t *testing.T, dir string) *threadReply {
	t.Helper()
	r := &threadReply{response: fixtureFrame(t, threadReplyStep), notice: fixtureFrame(t, threadNoticeStep)}
	r.result = r.response["result"].(map[string]any)
	r.thread = r.result["thread"].(map[string]any)
	r.started = r.notice["params"].(map[string]any)["thread"].(map[string]any)
	r.result["cwd"], r.thread["cwd"], r.started["cwd"] = dir, dir, dir
	r.frames = []any{r.response, r.notice}
	r.inventory = [][]any{{fixtureFrame(t, inventoryReplyStep)}}
	return r
}

func threadAttempt(t *testing.T, settings Settings, edit func(*threadReply)) (Attempt, string) {
	t.Helper()
	root := runtimeRoot(t, resolvedTempDir(t))
	a := newAttempt(t, root)
	a.Settings = settings
	reply := newThreadReply(t, a.Dir)
	if edit != nil {
		edit(reply)
	}
	batches := append([][]any{reply.frames}, reply.inventory...)
	if reply.turn != nil {
		batches = append(batches, reply.turn)
	}
	batches = append(batches, reply.after...)
	var script bytes.Buffer
	for _, batch := range batches {
		data, err := json.Marshal(batch)
		if err != nil {
			t.Fatal(err)
		}
		script.Write(append(data, '\n'))
	}
	replyFile := filepath.Join(t.TempDir(), "reply.jsonl")
	testcmd.Write(replyFile, script.String())
	data := []string{replyFile}
	if reply.hangUp {
		data = append(data, hangUpAfterReply)
	}
	a.Executable = install(t, threadMode, data...)
	return a, root
}

func peerFile(a Attempt, name string) string {
	return filepath.Join(filepath.Dir(a.Executable), name)
}

func peerRequests(t *testing.T, a Attempt) []string {
	t.Helper()
	return strings.Split(strings.TrimSuffix(testcmd.Read(peerFile(a, requestsFile)), "\n"), "\n")
}

func assertNoAssignment(t *testing.T, a Attempt) {
	t.Helper()
	if testcmd.Exists(peerFile(a, laterFramesFile)) {
		t.Errorf("client sent %q after the thread start", testcmd.Read(peerFile(a, laterFramesFile)))
	}
}

func TestOpenSessionStartsAVerifiedReadOnlyThread(t *testing.T) {
	fixtureParams := fixtureFrame(t, threadStartStep)["params"].(map[string]any)
	for name, tc := range map[string]struct {
		settings Settings
		edit     func(*threadReply)
		request  func(dir string) map[string]any
		want     Thread
	}{
		"fixture model": {
			settings: Settings{Model: "gpt-fixture"},
			request: func(dir string) map[string]any {
				fixtureParams["cwd"] = dir
				return fixtureParams
			},
			want: Thread{ID: "thread-fixture-1", Model: "gpt-fixture", Effort: "high"},
		},
		"defaults": {
			request: func(dir string) map[string]any {
				return map[string]any{"cwd": dir, "ephemeral": true, "approvalPolicy": "never", "sandbox": "read-only"}
			},
			want: Thread{ID: "thread-fixture-1", Model: "gpt-fixture", Effort: "high"},
		},
		"default without effort": {
			edit: func(r *threadReply) { r.result["reasoningEffort"] = nil },
			request: func(dir string) map[string]any {
				return map[string]any{"cwd": dir, "ephemeral": true, "approvalPolicy": "never", "sandbox": "read-only"}
			},
			want: Thread{ID: "thread-fixture-1", Model: "gpt-fixture"},
		},
		"requested model and effort": {
			settings: Settings{Model: "gpt-requested", Effort: "low"},
			edit: func(r *threadReply) {
				r.result["model"], r.result["reasoningEffort"] = "gpt-requested", "low"
				r.frames = []any{map[string]any{"method": informational, "params": map[string]any{}}, r.notice, r.response}
			},
			request: func(dir string) map[string]any {
				return map[string]any{
					"cwd": dir, "ephemeral": true, "approvalPolicy": "never", "sandbox": "read-only",
					"model": "gpt-requested", "config": map[string]any{"model_reasoning_effort": "low"},
				}
			},
			want: Thread{ID: "thread-fixture-1", Model: "gpt-requested", Effort: "low"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			a, root := threadAttempt(t, tc.settings, tc.edit)
			s, err := openSession(context.Background(), a)
			if err != nil {
				t.Fatalf("openSession: %v", err)
			}
			if s.thread != tc.want {
				t.Errorf("thread = %+v, want %+v", s.thread, tc.want)
			}
			if err := s.server.close(); err != nil {
				t.Errorf("close: %v", err)
			}
			if err := s.attempt.Cleanup(); err != nil {
				t.Error(err)
			}
			assertEmpty(t, root)
			want, err := json.Marshal(map[string]any{"id": 2, "method": threadStartMethod, "params": tc.request(a.Dir)})
			if err != nil {
				t.Fatal(err)
			}
			if got := peerRequests(t, a)[0]; !codexpeer.SameJSON([]byte(got), want) {
				t.Errorf("thread request = %s, want %s", got, want)
			}
			assertNoAssignment(t, a)
		})
	}
}

type rejectedThread struct {
	settings Settings
	edit     func(*threadReply)
	want     error
}

func startupEventCases() map[string]rejectedThread {
	cases := map[string]rejectedThread{}
	for _, method := range []string{"turn/started", "turn/completed", "thread/tokenUsage/updated", "item/completed", "error"} {
		event := map[string]any{"method": method, "params": map[string]any{"threadId": "thread-fixture-1"}}
		cases[method+" before the response"] = rejectedThread{
			edit: func(r *threadReply) { r.frames = []any{event, r.response, r.notice} },
			want: errUnexpectedTraffic,
		}
		cases[method+" before the started thread"] = rejectedThread{
			edit: func(r *threadReply) { r.frames = []any{r.response, event, r.notice} },
			want: errUnexpectedTraffic,
		}
	}
	return cases
}

func threadStatusCases() map[string]rejectedThread {
	cases := map[string]rejectedThread{}
	for _, message := range []string{"thread", "started thread"} {
		pick := func(r *threadReply) map[string]any {
			if message == "thread" {
				return r.thread
			}
			return r.started
		}
		cases[message+" with active status"] = rejectedThread{
			edit: func(r *threadReply) { pick(r)["status"] = map[string]any{"type": "active", "activeFlags": []any{}} },
			want: errThread,
		}
		cases[message+" with not loaded status"] = rejectedThread{
			edit: func(r *threadReply) { pick(r)["status"] = map[string]any{"type": "notLoaded"} },
			want: errThread,
		}
		cases[message+" without status"] = rejectedThread{
			edit: func(r *threadReply) { delete(pick(r), "status") },
			want: errThread,
		}
		cases[message+" with null status"] = rejectedThread{
			edit: func(r *threadReply) { pick(r)["status"] = nil },
			want: errThread,
		}
		cases[message+" with status without type"] = rejectedThread{
			edit: func(r *threadReply) { pick(r)["status"] = map[string]any{} },
			want: errThread,
		}
		cases[message+" with malformed status"] = rejectedThread{
			edit: func(r *threadReply) { pick(r)["status"] = "idle" },
			want: errMalformed,
		}
		cases[message+" with malformed status type"] = rejectedThread{
			edit: func(r *threadReply) { pick(r)["status"] = map[string]any{"type": 1} },
			want: errMalformed,
		}
	}
	return cases
}

func TestOpenSessionRejectsAnUnverifiedThreadBeforeAssignment(t *testing.T) {
	cases := map[string]rejectedThread{
		"other requested model":  {settings: Settings{Model: "gpt-requested"}, want: errThread},
		"other requested effort": {settings: Settings{Effort: "low"}, want: errThread},
		"unreported requested effort": {
			settings: Settings{Effort: "high"},
			edit:     func(r *threadReply) { r.result["reasoningEffort"] = nil },
			want:     errThread,
		},
		"missing model":          {edit: func(r *threadReply) { r.result["model"] = "" }, want: errThread},
		"other directory":        {edit: func(r *threadReply) { r.result["cwd"] = filepath.Dir(r.result["cwd"].(string)) }, want: errThread},
		"other thread directory": {edit: func(r *threadReply) { r.thread["cwd"] = filepath.Dir(r.thread["cwd"].(string)) }, want: errThread},
		"relative directory":     {edit: func(r *threadReply) { r.result["cwd"] = "work tree" }, want: errThread},
		"missing directory": {
			edit: func(r *threadReply) { r.result["cwd"] = filepath.Join(r.result["cwd"].(string), "missing") },
			want: errThread,
		},
		"writable sandbox": {
			edit: func(r *threadReply) {
				r.result["sandbox"] = map[string]any{"type": "workspaceWrite", "writableRoots": []any{}, "networkAccess": false}
			},
			want: errThread,
		},
		"full access":        {edit: func(r *threadReply) { r.result["sandbox"] = map[string]any{"type": "dangerFullAccess"} }, want: errThread},
		"networked sandbox":  {edit: func(r *threadReply) { r.result["sandbox"] = map[string]any{"type": "readOnly", "networkAccess": true} }, want: errThread},
		"unreported network": {edit: func(r *threadReply) { r.result["sandbox"] = map[string]any{"type": "readOnly"} }, want: errThread},
		"interactive policy": {edit: func(r *threadReply) { r.result["approvalPolicy"] = "on-request" }, want: errThread},
		"untrusted policy":   {edit: func(r *threadReply) { r.result["approvalPolicy"] = "untrusted" }, want: errThread},
		"granular policy": {
			edit: func(r *threadReply) {
				r.result["approvalPolicy"] = map[string]any{"granular": map[string]any{"sandbox_approval": true}}
			},
			want: errThread,
		},
		"persistent thread":         {edit: func(r *threadReply) { r.thread["ephemeral"] = false }, want: errThread},
		"thread with history":       {edit: func(r *threadReply) { r.thread["turns"] = []any{map[string]any{"id": "turn-old"}} }, want: errThread},
		"thread without history":    {edit: func(r *threadReply) { delete(r.thread, "turns") }, want: errThread},
		"thread with null history":  {edit: func(r *threadReply) { r.thread["turns"] = nil }, want: errThread},
		"other CLI version":         {edit: func(r *threadReply) { r.thread["cliVersion"] = "0.150.0" }, want: errThread},
		"missing thread ID":         {edit: func(r *threadReply) { r.thread["id"] = "" }, want: errThread},
		"other started thread":      {edit: func(r *threadReply) { r.started["id"] = "thread-other" }, want: errThread},
		"persistent started thread": {edit: func(r *threadReply) { r.started["ephemeral"] = false }, want: errThread},
		"started thread with history": {
			edit: func(r *threadReply) { r.started["turns"] = []any{map[string]any{"id": "turn-old"}} },
			want: errThread,
		},
		"started thread without history":     {edit: func(r *threadReply) { delete(r.started, "turns") }, want: errThread},
		"started thread with null history":   {edit: func(r *threadReply) { r.started["turns"] = nil }, want: errThread},
		"started thread other CLI version":   {edit: func(r *threadReply) { r.started["cliVersion"] = "0.150.0" }, want: errThread},
		"started thread without CLI version": {edit: func(r *threadReply) { delete(r.started, "cliVersion") }, want: errThread},
		"repeated started thread": {
			edit: func(r *threadReply) { r.frames = []any{r.notice, r.notice, r.response} },
			want: errUnexpectedTraffic,
		},
		"approval request": {
			edit: func(r *threadReply) {
				request := map[string]any{"id": "request-1", "method": "item/commandExecution/requestApproval", "params": map[string]any{}}
				r.frames = []any{request, r.response, r.notice}
			},
			want: errUnexpectedTraffic,
		},
		"malformed started thread": {
			edit: func(r *threadReply) { r.notice["params"] = map[string]any{"thread": "thread-fixture-1"} },
			want: errMalformed,
		},
		"stream ends before the started thread": {
			edit: func(r *threadReply) { r.frames, r.inventory, r.hangUp = []any{r.response}, nil, true },
			want: io.ErrUnexpectedEOF,
		},
	}
	for name, tc := range startupEventCases() {
		cases[name] = tc
	}
	for name, tc := range threadStatusCases() {
		cases[name] = tc
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			a, root := threadAttempt(t, tc.settings, tc.edit)
			s, err := openSession(context.Background(), a)
			if s != nil || !errors.Is(err, tc.want) {
				t.Fatalf("openSession = %v, %v; want %v", s, err, tc.want)
			}
			assertEmpty(t, root)
			assertNoAssignment(t, a)
		})
	}
}

func TestOpenSessionReportsARefusedThread(t *testing.T) {
	a, root := threadAttempt(t, Settings{}, func(r *threadReply) {
		r.frames = []any{map[string]any{"id": 2, "error": map[string]any{"code": -32600, "message": agentMarker}}}
	})
	s, err := openSession(context.Background(), a)
	var refused *rpcError
	if s != nil || !errors.As(err, &refused) || refused.code != -32600 {
		t.Fatalf("openSession = %v, %v; want the refusal code", s, err)
	}
	if bytes.Contains([]byte(err.Error()), []byte(agentMarker)) {
		t.Errorf("error %v repeats the server message", err)
	}
	assertEmpty(t, root)
	assertNoAssignment(t, a)
}
