package delivery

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

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/runner/acp"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

type coderPeerFrame struct {
	ID     json.RawMessage
	Method string
	Params struct {
		SessionID  string
		MCPServers []acp.MCPServer
		ConfigID   string
		Value      string
		Prompt     []struct{ Text string }
	}
	Result struct{ Outcome struct{ OptionID string } }
}

func retainedCoderPeer(c testcmd.Command) int {
	in, out := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	send := func(msg map[string]any) { msg["jsonrpc"] = "2.0"; testcmd.Must(out.Encode(msg)) }
	var server acp.MCPServer
	var endpoint runner.SubmissionEndpoint
	var previous json.RawMessage
	settings := []map[string]any{
		{"id": "mode", "currentValue": "accept-edits"}, {"id": "model", "currentValue": "test"}, {"id": "effort", "currentValue": "high"},
	}
	if testcmd.Exists(c.File("offered-models")) {
		options := func(values ...string) []map[string]string {
			var offered []map[string]string
			for _, value := range values {
				offered = append(offered, map[string]string{"value": value})
			}
			return offered
		}
		models := strings.Fields(testcmd.Read(c.File("offered-models")))
		settings[1]["currentValue"], settings[1]["options"] = models[0], options(models...)
		settings[2]["id"], settings[2]["options"] = "thought_level", options("low", "high")
	}
	for {
		var f coderPeerFrame
		err := in.Decode(&f)
		if errors.Is(err, io.EOF) {
			if _, err := os.Stat(".git"); err != nil {
				return 1
			}
			testcmd.Write(c.File("closed"), "closed before worktree release")
			return 0
		}
		testcmd.Must(err)
		var result any
		switch f.Method {
		case "initialize":
			testcmd.Append(c.File("starts"), "start\n")
			if testcmd.Exists(c.File("hold-handshake")) {
				testcmd.Must(os.Remove(c.File("hold-handshake")))
				holdFixture(c)
			}
			result = map[string]int{"protocolVersion": 1}
		case "session/new":
			server = f.Params.MCPServers[0]
			args := testcmd.Command{Args: server.Args}
			issue, err := strconv.Atoi(args.Option("--issue"))
			testcmd.Must(err)
			scope := store.AttemptScope{Repository: args.Option("--repo"), Issue: issue, Role: "coder", Run: args.Option("--run"), Edit: true}
			endpoint, err = store.OpenTurnEndpoint(args.Option("--coder-session-dir"), scope)
			testcmd.Must(err)
			result = map[string]any{"sessionId": "issue-coder", "configOptions": settings}
		case "session/set_config_option":
			for _, option := range settings {
				if option["id"] == f.Params.ConfigID {
					option["currentValue"] = f.Params.Value
				}
			}
			result = map[string]any{"configOptions": settings}
		case "session/prompt":
			if f.Params.SessionID != "issue-coder" || len(f.Params.Prompt) != 1 {
				return 2
			}
			prompt := f.Params.Prompt[0].Text
			testcmd.Write(c.File("last-coder.prompt"), prompt)
			_, nonce, _ := strings.Cut(prompt, "with attempt set to ")
			id, _, _ := strings.Cut(nonce, " ")
			_, branchText, _ := strings.Cut(prompt, "already checked out ")
			branch, _, _ := strings.Cut(branchText, ". Edit files")
			if events := os.Getenv("FIXTURE_EVENTS"); events != "" {
				testcmd.Write(events+".branch", branch)
			}
			testcmd.Append(c.File("turns"), id+"\n")
			testcmd.Append(c.File("prompted-models"), settings[1]["currentValue"].(string)+"\n")
			if len(c.Data) > 0 {
				switch c.Data[0] {
				case "quota", "dirty quota":
					if strings.Contains(prompt, "## Review fix") && !testcmd.Exists(c.File("interrupted")) {
						if c.Data[0] == "dirty quota" {
							testcmd.Write("partial.txt", "unfinished")
						}
						testcmd.Write(c.File("interrupted"), prompt)
						var reply map[string]any
						testcmd.Must(json.Unmarshal([]byte(acpQuotaErrorJSON), &reply))
						reply["id"] = f.ID
						send(reply)
						continue
					}
				case "planned":
					action := nextLiveAction(c, "agy")
					if action == liveHold {
						holdFixture(c)
					} else if action == liveIncomplete {
						send(map[string]any{"id": f.ID, "result": map[string]string{"stopReason": "max_tokens"}})
						continue
					} else if action != liveEdit {
						if action == liveEditQuota {
							testcmd.Write("partial.txt", "unfinished")
						}
						var reply map[string]any
						testcmd.Must(json.Unmarshal([]byte(acpQuotaErrorJSON), &reply))
						reply["id"] = f.ID
						send(reply)
						continue
					}
				case "cancel":
					continue
				case "hold":
					holdFixture(c)
				case "incomplete":
					send(map[string]any{"id": f.ID, "result": map[string]string{"stopReason": "max_tokens"}})
					continue
				}
			}
			if previous != nil && endpoint.Submit(previous) == nil {
				return 3
			}
			payload := map[string]any{"attempt": id, "result": map[string]any{"files": []string{"edit.txt"}, "status": "success", "branch": branch, "summary": "edited", "prUrl": nil, "prTitle": "Apply edit", "prBody": nil}}
			raw, err := json.Marshal(payload)
			testcmd.Must(err)
			call := map[string]any{"tool": "submit_result", "server": server.Name, "arguments": payload}
			send(map[string]any{"id": "submit", "method": "session/request_permission", "params": map[string]any{"sessionId": "issue-coder",
				"toolCall": map[string]any{"toolCallId": "submit", "kind": "other", "rawInput": call}, "options": []map[string]string{{"kind": "allow_once", "optionId": "yes"}}}})
			var permission coderPeerFrame
			testcmd.Must(in.Decode(&permission))
			if permission.Result.Outcome.OptionID != "yes" {
				return 4
			}
			testcmd.Write("edit.txt", id)
			testcmd.Must(endpoint.Submit(raw))
			previous = raw
			send(map[string]any{"method": "session/update", "params": map[string]any{"sessionId": "issue-coder", "update": map[string]string{"sessionUpdate": "tool_call_update", "toolCallId": "submit", "status": "completed"}}})
			result = map[string]string{"stopReason": "end_turn"}
		case "session/cancel":
			continue
		default:
			return 5
		}
		send(map[string]any{"id": f.ID, "result": result})
		if f.Method == "session/prompt" && len(c.Data) > 0 && c.Data[0] == "disconnect" && !testcmd.Exists(c.File("disconnected")) {
			testcmd.Write(c.File("disconnected"), "lost after implementation")
			return 7
		}
	}
}

func retainedWorker(t *testing.T) (*matrixEnv, *issueWorker, string) {
	t.Helper()
	e := newMatrixEnv(t, matrixCell{}, "", false)
	bin := t.TempDir()
	e.cfg.Coder = config.AgentConfig{Provider: "agy", Binary: testcmd.Install(t, filepath.Join(bin, "agy"), "retained-coder")}
	w := &issueWorker{cfg: e.cfg, repoRoot: e.repo, wm: e.wm, logger: discardLogger(), registry: e.registry, coderACP: acp.NativeCommand}
	return e, w, bin
}

func TestIssueCoderReviewContinuation(t *testing.T) {
	for _, mode := range []string{"reused", "local head", "published head", "edited comment", "settings", "dirty", "unconfirmed comment", "branch", "issue", "disconnect", "quota", "checkpoint changed during pause"} {
		t.Run(mode, func(t *testing.T) {
			e, w, bin := retainedWorker(t)
			paused := mode == "quota" || mode == "checkpoint changed during pause"
			if mode == "disconnect" {
				testcmd.Install(t, w.cfg.Coder.Binary, "retained-coder", "disconnect")
			}
			clock := &firingClock{now: time.Now()}
			if paused {
				w.gate = newProviderGate(nil, clock, false, "agy", discardLogger())
				testcmd.Install(t, w.cfg.Coder.Binary, "retained-coder", "quota")
			}
			gitFixture(t, e.dir, "checkout", "--detach", "-q")
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			session := w.openIssueCoder(ctx, matrixIssue, e.dir)
			defer func() { _ = session.close() }()
			if _, err := session.run(ctx, stepImplement, matrixIssue, e.dir, "", "", "implement", nil); err != nil {
				t.Fatal(err)
			}
			rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}
			l, world := newMarkedLoopOn(t, 2, rev, successCoder(), &fakeGH{initialHead: session.head})
			l.session, l.workDir, l.branch, l.checkpoint.branch = session, e.dir, session.branch, session.branch
			l.newCoder = func(int) runner.Coder { t.Fatal("launched a different fix coder"); return nil }
			rev.onCall = func() {
				entries, err := filepath.Glob(filepath.Join(w.wm.RuntimeRoot(), "coder-session-*", "attempt-*"))
				if err != nil || len(entries) != 0 || !paused && testcmd.Exists(filepath.Join(bin, "closed")) {
					t.Fatalf("coder failed to stay idle during review: %v, %v", entries, err)
				}
			}
			l.checkoutHead = func(ctx context.Context, repo, dir, branch string) (string, error) {
				co, err := git.VerifyCheckout(ctx, dir, repo, branch)
				return co.HeadSHA, err
			}
			l.snapshot = func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
				snap, err := world.gh.snapshot(ctx, repo, url)
				snap.HeadRefName = l.branch
				return snap, err
			}
			world.historyHook = func(context.Context) error {
				switch mode {
				case "branch":
					if world.historyReads == 1 {
						gitFixture(t, e.dir, "checkout", "-qb", "other-branch")
					}
				case "issue":
					l.issue.Number++
				case "local head":
					if world.historyReads == 1 {
						gitFixture(t, e.dir, "commit", "--allow-empty", "-qm", "external head")
					}
				case "published head":
					world.gh.remoteHead = publishedSHA(5)
				case "edited comment":
					if world.historyReads == 2 {
						world.comments[0].Edited = true
					}
				case "unconfirmed comment":
					return errors.New("comment unavailable")
				case "settings":
					w.cfg.Coder.Model = "changed"
				case "dirty":
					writeFixture(t, e.dir, "untracked", "outside edit")
				}
				return nil
			}
			waits := 0
			l.coderProvider = "agy"
			l.waitProvider = func(ctx context.Context, provider string) error {
				waits++
				if !paused || waits != 1 || provider != "agy" || !testcmd.Exists(filepath.Join(bin, "closed")) {
					t.Fatalf("unexpected provider wait %d for %q", waits, provider)
				}
				if w.gate.pauses.Available(provider) {
					t.Fatal("limited provider still admits calls")
				}
				clock.advance(w.gate.pauses.Status(provider).NextAttempt)
				if mode == "checkpoint changed during pause" {
					if _, err := l.checkpoint.records.Save(l.checkpoint.rec); err != nil {
						t.Fatal(err)
					}
				}
				return w.gate.waitAvailable(ctx, provider)
			}
			outcome := l.run(ctx)
			if err := session.close(); err != nil {
				t.Fatal(err)
			}
			turns := strings.Fields(testcmd.Read(filepath.Join(bin, "turns")))
			if paused && waits != 1 {
				t.Fatalf("provider waits = %d", waits)
			}
			wantStarts := 1
			if mode == "quota" {
				wantStarts = 2
				if outcome != reviewApproved || rev.calls != 2 || len(turns) != 3 || turns[1] == turns[2] ||
					len(world.gh.pushes) != 1 || len(world.gh.comments) != 2 {
					t.Fatalf("outcome %v, reviews %d, turns %v, actions %v", outcome, rev.calls, turns, world.gh.actionLog)
				}
			} else if mode == "checkpoint changed during pause" {
				if outcome != reviewEscalated || len(turns) != 2 || len(world.gh.pushes) != 0 {
					t.Fatalf("stale checkpoint used: %v, turns %v, pushes %v", outcome, turns, world.gh.pushes)
				}
			} else if mode == "reused" || mode == "disconnect" {
				if mode == "disconnect" {
					wantStarts = 2
				}
				if outcome != reviewApproved || rev.calls != 2 || len(turns) != 2 || turns[0] == turns[1] || len(world.gh.pushes) != 1 || world.historyReads < 3 {
					t.Fatalf("outcome %v, reviews %d, turns %v, pushes %v, readbacks %d", outcome, rev.calls, turns, world.gh.pushes, world.historyReads)
				}
			} else if outcome != reviewEscalated || len(turns) != 1 || len(world.gh.pushes) != 0 {
				t.Fatalf("unauthorized continuation: %v, turns %v, pushes %v", outcome, turns, world.gh.pushes)
			}
			if testcmd.Read(filepath.Join(bin, "starts")) != strings.Repeat("start\n", wantStarts) || !testcmd.Exists(filepath.Join(bin, "closed")) {
				t.Fatal("session lifetime")
			}
		})
	}
}

func TestIssueCoderClosesBeforeRelease(t *testing.T) {
	for _, tc := range []struct {
		name string
		want Result
	}{
		{"merge monitor", ResultMerged}, {"publication failure", ResultFailed}, {"review failure", ResultEscalated}, {"incomplete", ResultFailed}, {"cancel", ResultCanceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, w, bin := retainedWorker(t)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			marker := filepath.Join(bin, "closed")
			switch tc.name {
			case "merge monitor":
				t.Setenv("FIXTURE_MERGED_AFTER_CLOSE", marker)
			case "publication failure":
				t.Setenv("FIXTURE_CREATE_URL", "invalid")
			case "review failure":
				e.cfg.Reviewer = &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: "codex", Skill: "missing.md"}}
				t.Setenv("FIXTURE_DRAFT", "true")
			case "cancel", "incomplete":
				testcmd.Install(t, w.cfg.Coder.Binary, "retained-coder", tc.name)
			}
			if tc.name == "cancel" {
				go func() {
					for !testcmd.Exists(filepath.Join(bin, "turns")) {
						select {
						case <-ctx.Done():
							return
						case <-time.After(5 * time.Millisecond):
						}
					}
					cancel()
				}()
			}
			var publications []string
			w.onPublished = func(url string) { publications = append(publications, url) }
			if got := w.run(ctx, 1, *e.issue()); got != tc.want {
				t.Fatalf("outcome %v, want %v", got, tc.want)
			}
			if tc.name == "merge monitor" || tc.name == "review failure" {
				if len(publications) != 1 || publications[0] == "" {
					t.Fatalf("expected one published PR, got %v", publications)
				}
			} else if len(publications) != 0 {
				t.Fatalf("unexpected publications %v", publications)
			}
			if !testcmd.Exists(marker) || testcmd.Exists(e.dir) {
				t.Fatalf("expected coder shutdown before worktree removal: %s", e.dir)
			}
			sessions, err := filepath.Glob(filepath.Join(w.wm.RuntimeRoot(), "coder-session-*"))
			if err != nil || len(sessions) != 0 {
				t.Fatalf("retained session directories: %v, %v", sessions, err)
			}
		})
	}
}
