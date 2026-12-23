package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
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
	for {
		var f coderPeerFrame
		err := in.Decode(&f)
		if errors.Is(err, io.EOF) {
			if _, err := os.Stat("shared.txt"); err != nil {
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
			result = map[string]int{"protocolVersion": 1}
		case "session/new":
			server = f.Params.MCPServers[0]
			args := testcmd.Command{Args: server.Args}
			scope := store.AttemptScope{Repository: args.Option("--repo"), Issue: matrixIssue, Role: "coder", Run: args.Option("--run"), Edit: true}
			endpoint, err = store.OpenTurnEndpoint(args.Option("--coder-session-dir"), scope)
			testcmd.Must(err)
			result = map[string]any{"sessionId": "issue-coder", "configOptions": []map[string]string{
				{"id": "mode", "currentValue": "accept-edits"}, {"id": "model", "currentValue": "test"}, {"id": "effort", "currentValue": "high"},
			}}
		case "session/prompt":
			if f.Params.SessionID != "issue-coder" || len(f.Params.Prompt) != 1 {
				return 2
			}
			prompt := f.Params.Prompt[0].Text
			_, nonce, _ := strings.Cut(prompt, "with attempt set to ")
			id, _, _ := strings.Cut(nonce, " ")
			_, branchText, _ := strings.Cut(prompt, "already checked out ")
			branch, _, _ := strings.Cut(branchText, ". Edit files")
			testcmd.Write(os.Getenv("FIXTURE_EVENTS")+".branch", branch)
			testcmd.Append(c.File("turns"), id+"\n")
			if len(c.Data) > 0 {
				switch c.Data[0] {
				case "cancel":
					continue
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
	for _, mode := range []string{"reused", "local head", "published head", "edited comment", "settings", "dirty", "unconfirmed comment", "branch", "issue"} {
		t.Run(mode, func(t *testing.T) {
			e, w, bin := retainedWorker(t)
			gitFixture(t, e.dir, "checkout", "--detach", "-q")
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			session := w.openIssueCoder(ctx, matrixIssue, e.dir)
			defer func() { _ = session.live.Close() }()
			if _, err := session.run(ctx, stepImplement, matrixIssue, e.dir, "", "", "implement", nil); err != nil {
				t.Fatal(err)
			}
			rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}
			l, world := newMarkedLoopOn(t, 2, rev, successCoder(), &fakeGH{initialHead: session.head})
			l.session, l.workDir, l.branch, l.checkpoint.branch = session, e.dir, session.branch, session.branch
			l.newCoder = func(int) runner.Coder { t.Fatal("launched a different fix coder"); return nil }
			rev.onCall = func() {
				entries, err := filepath.Glob(filepath.Join(w.wm.RuntimeRoot(), "coder-session-*", "attempt-*"))
				if err != nil || len(entries) != 0 || testcmd.Exists(filepath.Join(bin, "closed")) {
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
			outcome := l.run(ctx)
			if err := session.live.Close(); err != nil {
				t.Fatal(err)
			}
			turns := strings.Fields(testcmd.Read(filepath.Join(bin, "turns")))
			if mode == "reused" {
				if outcome != reviewApproved || rev.calls != 2 || len(turns) != 2 || turns[0] == turns[1] || len(world.gh.pushes) != 1 || world.historyReads < 3 {
					t.Fatalf("outcome %v, reviews %d, turns %v, pushes %v, readbacks %d", outcome, rev.calls, turns, world.gh.pushes, world.historyReads)
				}
			} else if outcome != reviewEscalated || len(turns) != 1 || len(world.gh.pushes) != 0 {
				t.Fatalf("unauthorized continuation: %v, turns %v, pushes %v", outcome, turns, world.gh.pushes)
			}
			if testcmd.Read(filepath.Join(bin, "starts")) != "start\n" || !testcmd.Exists(filepath.Join(bin, "closed")) {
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
			if got := w.run(ctx, 1, *e.issue()); got != tc.want {
				t.Fatalf("outcome %v, want %v", got, tc.want)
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
