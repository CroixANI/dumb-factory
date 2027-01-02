package delivery

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/mcp"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/runner/codex"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
	"dumb-factory/internal/testcmd/codexpeer"
)

const (
	codexReviewPeerMode  = "codex-review-peer"
	codexStalledPeerMode = "codex-stalled-peer"
	peerRequestsFile     = "requests.jsonl"
	peerChildFile        = "child.json"
	fixtureServer        = "attempt-fixture"
	fixtureWorktree      = "/fixture/worktree"
	maxPeerFrame         = 1 << 24
)

func serveCodexReviewPeer(c testcmd.Command) int {
	steps, err := codexpeer.Exchange(codexpeer.Version)
	testcmd.Must(err)
	server, child, ok := registeredReviewChild(c.Args)
	if !ok {
		return 2
	}
	data, err := json.Marshal(child)
	testcmd.Must(err)
	testcmd.Write(c.File(peerChildFile), string(data))
	arguments := json.RawMessage(c.Data[0])
	frames := bufio.NewScanner(os.Stdin)
	frames.Buffer(nil, maxPeerFrame)
	replace := map[string]string{fixtureServer: server}
	for _, step := range steps {
		if step.From == codexpeer.FromClient {
			if !frames.Scan() {
				return 1
			}
			testcmd.Append(c.File(peerRequestsFile), frames.Text()+"\n")
			var request peerRequest
			testcmd.Must(json.Unmarshal(frames.Bytes(), &request))
			if request.Method == "thread/start" {
				replace[fixtureWorktree] = request.Params.Cwd
			}
			if request.Method == "initialize" && len(c.Data) == 3 {
				testcmd.Write(c.Data[1], c.Data[2])
			}
			continue
		}
		frame, completed := peerFrame(step.Frame, replace, arguments)
		if completed {
			publishReview(child, arguments)
		}
		_, err := os.Stdout.Write(append(frame, '\n'))
		testcmd.Must(err)
	}
	for frames.Scan() {
		testcmd.Append(c.File(peerRequestsFile), frames.Text()+"\n")
	}
	return 0
}

func stallCodexPeer(c testcmd.Command) int {
	frames := bufio.NewScanner(os.Stdin)
	frames.Buffer(nil, maxPeerFrame)
	for frames.Scan() {
		testcmd.Append(c.File(peerRequestsFile), frames.Text()+"\n")
	}
	return 0
}

func peerFrame(raw json.RawMessage, replace map[string]string, arguments json.RawMessage) ([]byte, bool) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var frame map[string]any
	testcmd.Must(decoder.Decode(&frame))
	completed := false
	if params, ok := frame["params"].(map[string]any); ok {
		if item, ok := params["item"].(map[string]any); ok && item["type"] == "mcpToolCall" {
			item["arguments"] = arguments
			completed = frame["method"] == "item/completed"
		}
	}
	data, err := json.Marshal(replaceStrings(frame, replace))
	testcmd.Must(err)
	return data, completed
}

func replaceStrings(value any, replace map[string]string) any {
	switch v := value.(type) {
	case map[string]any:
		for key, field := range v {
			v[key] = replaceStrings(field, replace)
		}
	case []any:
		for i, field := range v {
			v[i] = replaceStrings(field, replace)
		}
	case string:
		if next, ok := replace[v]; ok {
			return next
		}
	}
	return value
}

func registeredReviewChild(args []string) (string, []string, bool) {
	overrides, ok := codexpeer.Overrides(args)
	if !ok {
		return "", nil, false
	}
	for _, override := range overrides {
		rest, ok := strings.CutPrefix(override, "mcp_servers={")
		if !ok {
			continue
		}
		server, rest, _ := strings.Cut(rest, "=")
		_, rest, _ = strings.Cut(rest, ",args=[")
		var child []string
		for strings.HasPrefix(rest, `"`) {
			quoted, err := strconv.QuotedPrefix(rest)
			testcmd.Must(err)
			value, err := strconv.Unquote(quoted)
			testcmd.Must(err)
			child = append(child, value)
			rest = strings.TrimPrefix(rest[len(quoted):], ",")
		}
		return server, child, len(child) > 0
	}
	return "", nil, false
}

func publishReview(child []string, arguments json.RawMessage) {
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
	endpoint, err := store.OpenSubmissionEndpoint(*dir, *id, scope)
	testcmd.Must(err)
	frame, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{
		"name": endpoint.Name(), "arguments": arguments,
		"_meta": map[string]any{"io.modelcontextprotocol/protocolVersion": "2026-07-28", "io.modelcontextprotocol/clientCapabilities": map[string]any{}},
	}})
	testcmd.Must(err)
	testcmd.Must(mcp.Serve(bytes.NewReader(append(frame, '\n')), io.Discard, endpoint))
}

type peerRequest struct {
	Method string
	Params struct {
		Cwd            string
		Sandbox        string
		ApprovalPolicy string
		Input          []struct{ Type, Text string }
	}
}

func offlinePeerAttempt(t *testing.T, attempt codex.Attempt, arguments string, duringInitialize ...string) codex.Attempt {
	t.Helper()
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", filepath.Join(parent, "codex home"))
	attempt.Root = filepath.Join(parent, "runtime")
	if err := os.Mkdir(attempt.Root, store.DirPerm); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(attempt.Root, store.DirPerm); err != nil {
		t.Fatal(err)
	}
	attempt.Child = filepath.Join(parent, "dumb-factory")
	testcmd.Write(attempt.Child, "")
	attempt.Executable = testcmd.Install(t, filepath.Join(parent, "codex"), codexReviewPeerMode, append([]string{arguments}, duringInitialize...)...)
	return attempt
}

func TestAppServerReviewRechecksTheCheckoutBeforeTheTurn(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, dir string) (string, string){
		"dirty worktree": func(_ *testing.T, dir string) (string, string) {
			return filepath.Join(dir, "untracked.txt"), "written during startup\n"
		},
		"switched branch": func(t *testing.T, dir string) (string, string) {
			reviewGit(t, dir, "branch", "other")
			return filepath.Join(dir, ".git", "HEAD"), "ref: refs/heads/other\n"
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := pinnedReviewFixture(t)
			p, attempt := prepareAppServerFixture(t, a)
			path, content := change(t, a.workDir)
			attempt = offlinePeerAttempt(t, attempt, `{"verdict":"approve","summary":"Synthetic approval.","comments":[]}`, path, content)
			result, err := p.reviewAppServer(context.Background(), attempt, codex.Run)
			if result != nil || !errors.Is(err, errAppServerReview) {
				t.Fatalf("review = %+v, %v", result, err)
			}
			requests, _ := peerRecords(t, attempt)
			var methods []string
			for _, request := range requests {
				methods = append(methods, request.Method)
			}
			if want := []string{"initialize", "initialized", "thread/start", "mcpServerStatus/list"}; !slices.Equal(methods, want) {
				t.Fatalf("client methods = %q, want %q", methods, want)
			}
			entries, err := os.ReadDir(attempt.Root)
			if err != nil || len(entries) != 0 {
				t.Fatalf("attempt state after abort = %v, %v", entries, err)
			}
		})
	}
}

func TestAppServerReviewRechecksAdmissionBeforeTheTurn(t *testing.T) {
	methodsBeforeTurn := []string{"initialize", "initialized", "thread/start", "mcpServerStatus/list"}
	for name, tc := range map[string]struct {
		phase    string
		admitted bool
	}{
		"drain during thread start":        {phase: "thread"},
		"drain during inventory discovery": {phase: "inventory"},
		"drain during the admitted turn":   {phase: "turn", admitted: true},
	} {
		t.Run(name, func(t *testing.T) {
			a := pinnedReviewFixture(t)
			p, attempt := prepareAppServerFixture(t, a)
			attempt = offlinePeerAttempt(t, attempt, `{"verdict":"approve","summary":"Synthetic approval.","comments":[]}`)
			controller := shutdown.New(context.Background())
			run := func(ctx context.Context, a codex.Attempt, prompt string) (codex.Turn, codex.Report, error) {
				report := a.OnReport
				a.OnReport = func(r codex.Report) {
					if r.Attempt.FailurePhase == tc.phase {
						controller.Stop()
					}
					report(r)
				}
				return codex.Run(ctx, a, prompt)
			}
			result, err := p.reviewAppServer(controller.Execution(), attempt, run)
			if !controller.Stopping() || controller.Execution().Err() != nil {
				t.Fatalf("drain state = %t, %v", controller.Stopping(), controller.Execution().Err())
			}
			want := methodsBeforeTurn
			if tc.admitted {
				want = append(slices.Clone(methodsBeforeTurn), "turn/start")
				if err != nil || result == nil || result.Verdict != runner.VerdictApprove {
					t.Fatalf("review = %+v, %v", result, err)
				}
			} else if result != nil || !shutdown.IsStopped(err) {
				t.Fatalf("review = %+v, %v", result, err)
			}
			requests, _ := peerRecords(t, attempt)
			var methods []string
			for _, request := range requests {
				methods = append(methods, request.Method)
			}
			if !slices.Equal(methods, want) {
				t.Fatalf("client methods = %q, want %q", methods, want)
			}
			entries, err := os.ReadDir(attempt.Root)
			if err != nil || len(entries) != 0 {
				t.Fatalf("attempt state after the review = %v, %v", entries, err)
			}
		})
	}
}

func peerRecords(t *testing.T, a codex.Attempt) ([]peerRequest, []string) {
	t.Helper()
	dir := filepath.Dir(a.Executable)
	var requests []peerRequest
	for _, line := range strings.Split(strings.TrimSuffix(testcmd.Read(filepath.Join(dir, peerRequestsFile)), "\n"), "\n") {
		var request peerRequest
		if err := json.Unmarshal([]byte(line), &request); err != nil {
			t.Fatal(err)
		}
		requests = append(requests, request)
	}
	var child []string
	if err := json.Unmarshal([]byte(testcmd.Read(filepath.Join(dir, peerChildFile))), &child); err != nil {
		t.Fatal(err)
	}
	return requests, child
}

func TestAppServerReviewReachesAnOfflinePeer(t *testing.T) {
	for name, arguments := range map[string]string{
		"approval":        `{"verdict":"approve","summary":"The fixture revisions meet the fixture task.","comments":[{"file":"fixture.go","line":1,"severity":"suggestion","comment":"Synthetic suggestion."}]}`,
		"request changes": `{"verdict":"request_changes","summary":"Add a test.","comments":[{"file":"sample.txt","line":2,"severity":"major","comment":"Cover the change."}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			a := pinnedReviewFixture(t)
			p, attempt := prepareAppServerFixture(t, a)
			attempt = offlinePeerAttempt(t, attempt, arguments)
			var reports []codex.Report
			run := func(ctx context.Context, a codex.Attempt, prompt string) (codex.Turn, codex.Report, error) {
				turn, report, err := codex.Run(ctx, a, prompt)
				reports = append(reports, report)
				return turn, report, err
			}
			result, err := p.reviewAppServer(context.Background(), attempt, run)
			if err != nil {
				t.Fatal(err)
			}
			var want runner.ReviewResult
			if err := json.Unmarshal([]byte(arguments), &want); err != nil {
				t.Fatal(err)
			}
			base := gitFixture(t, a.workDir, "rev-parse", reviewBaseRef)
			if result.Verdict != want.Verdict || result.Summary != want.Summary || !slices.Equal(result.Comments, want.Comments) || result.BaseSHA != base {
				t.Fatalf("result = %+v, want %+v", result, want)
			}
			requests, child := peerRecords(t, attempt)
			var methods []string
			for _, request := range requests {
				methods = append(methods, request.Method)
			}
			if want := []string{"initialize", "initialized", "thread/start", "mcpServerStatus/list", "turn/start"}; !slices.Equal(methods, want) {
				t.Fatalf("client methods = %q, want %q", methods, want)
			}
			thread, turn := requests[2].Params, requests[4].Params
			if thread.Cwd != a.workDir || thread.Sandbox != "read-only" || thread.ApprovalPolicy != "never" {
				t.Fatalf("thread request = %+v", thread)
			}
			if len(turn.Input) != 1 || turn.Input[0].Type != "text" || turn.Input[0].Text != p.prompt {
				t.Fatal("the turn does not carry the pinned assignment")
			}
			scope := store.AttemptScope{Repository: "o/r", Issue: 266, Run: "run-1", Role: workerReviewer, Round: 2, Base: base, Head: a.head}
			wantChild := scope.ServerArgs()
			if len(child) < len(wantChild) || !slices.Equal(child[:len(wantChild)], wantChild) || slices.Contains(child, "--edit") {
				t.Fatalf("submission child = %q, want %q", child, wantChild)
			}
			if len(reports) != 1 || reports[0].Attempt.SkillDigest != contentDigest("CUSTOM REVIEW SKILL\nInspect related code.") || reports[0].Attempt.PromptBytes != len(p.prompt) {
				t.Fatalf("reports = %+v", reports)
			}
		})
	}
}

func TestWorkerAppServerReviewRunsWithinTheReviewerDeadline(t *testing.T) {
	arguments := `{"verdict":"approve","summary":"Synthetic approval.","comments":[]}`
	for name, tc := range map[string]struct {
		mode  string
		limit time.Duration
	}{
		"answering peer": {mode: codexReviewPeerMode},
		"stalled peer":   {mode: codexStalledPeerMode, limit: 200 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			a := pinnedReviewFixture(t)
			p, err := a.prepareAppServer(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("XDG_CACHE_HOME", t.TempDir())
			t.Setenv("CODEX_HOME", filepath.Join(t.TempDir(), "codex home"))
			wm, err := git.NewWorktreeManager(a.workDir, "o", "r")
			if err != nil {
				t.Fatal(err)
			}
			binary := testcmd.Install(t, filepath.Join(t.TempDir(), "codex"), tc.mode, arguments)
			p.agent = config.AgentConfig{Provider: runner.ProviderCodex, Binary: binary, Model: "gpt-fixture", Transport: transportAppServer}
			w := &issueWorker{wm: wm, reviewLimit: tc.limit}
			if tc.limit == 0 && w.reviewTimeout() != runner.ReviewerTimeout {
				t.Fatalf("default review deadline = %s", w.reviewTimeout())
			}
			started := time.Now()
			result, err := w.reviewAppServer(context.Background(), p)
			if tc.limit == 0 {
				if err != nil || result == nil || result.Verdict != runner.VerdictApprove || result.BaseSHA != p.appServer.base {
					t.Fatalf("review = %+v, %v", result, err)
				}
			} else if result != nil || !errors.Is(err, errAppServerDeadline) || time.Since(started) > 30*time.Second {
				t.Fatalf("stalled review = %+v, %v after %s", result, err, time.Since(started))
			}
			requests := peerRequestsOf(t, binary)
			if len(requests) == 0 || requests[0].Method != "initialize" {
				t.Fatalf("peer requests = %+v", requests)
			}
			entries, err := os.ReadDir(wm.RuntimeRoot())
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				if strings.HasPrefix(entry.Name(), "attempt-") {
					t.Fatalf("attempt state left after the review: %s", entry.Name())
				}
			}
		})
	}
}

func peerRequestsOf(t *testing.T, binary string) []peerRequest {
	t.Helper()
	var requests []peerRequest
	for _, line := range strings.Split(strings.TrimSuffix(testcmd.Read(filepath.Join(filepath.Dir(binary), peerRequestsFile)), "\n"), "\n") {
		var request peerRequest
		if err := json.Unmarshal([]byte(line), &request); err != nil {
			t.Fatal(err)
		}
		requests = append(requests, request)
	}
	return requests
}
