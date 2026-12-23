package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"dumb-factory/internal/git/gittest"
	"dumb-factory/internal/runner/acp"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

const acpE2EFinding = "Include the second line in edit.txt."

var acpE2ETurnID = regexp.MustCompile(`with attempt set to ([0-9a-f]{32}) and result set to`)

type acpE2EFrame struct {
	ID     json.RawMessage
	Method string
	Params struct {
		Cwd, SessionID string
		MCPServers     []acp.MCPServer
		Prompt         []struct{ Text string }
	}
	Result struct{ Outcome struct{ OptionID string } }
}

func runACPE2ECoder(t *testing.T, dir string, args []string) {
	t.Helper()
	cwd, err := os.Getwd()
	if err != nil || !slices.Equal(args, []string{"acp", "--sandbox", "--include-default-customizations=false"}) {
		t.Fatalf("ACP launch %q: %v", args, err)
	}
	session := fmt.Sprintf("session-%d", os.Getpid())
	in, out := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	send := func(frame e2eJSON) {
		frame["jsonrpc"] = "2.0"
		if err := out.Encode(frame); err != nil {
			t.Fatal(err)
		}
	}
	var server acp.MCPServer
	for {
		var f acpE2EFrame
		if err := in.Decode(&f); errors.Is(err, io.EOF) {
			if _, err := os.Stat(".git"); err != nil {
				t.Fatalf("checkout released before coder: %v", err)
			}
			appendResumeE2E(t, filepath.Join(dir, "acp-closed"), session+"\n")
			return
		} else if err != nil {
			t.Fatal(err)
		}
		var result any
		switch f.Method {
		case "initialize":
			result = e2eJSON{"protocolVersion": 1}
		case "session/new":
			if f.Params.Cwd != cwd || len(f.Params.MCPServers) != 1 {
				t.Fatal("missing issue checkout or submission server")
			}
			server = f.Params.MCPServers[0]
			appendResumeE2E(t, filepath.Join(dir, "acp-sessions"), session+"\n")
			result = e2eJSON{"sessionId": session, "configOptions": []e2eJSON{
				{"id": "mode", "currentValue": "accept-edits"}, {"id": "model", "currentValue": "test"}, {"id": "effort", "currentValue": "high"},
			}}
		case "session/prompt":
			if f.Params.SessionID != session || len(f.Params.Prompt) != 1 {
				t.Fatalf("foreign or empty turn: %+v", f.Params)
			}
			prompt := f.Params.Prompt[0].Text
			id := acpE2ETurnID.FindStringSubmatch(prompt)
			if id == nil {
				t.Fatal("missing turn ID")
			}
			requireResumeE2EText(t, prompt, "submit_result on "+server.Name, "GitHub Issue #97")
			appendResumeE2E(t, filepath.Join(dir, "acp-turns"), session+" "+id[1]+"\n")
			body := "first line\n"
			if strings.Contains(prompt, "## Review fix") {
				requireResumeE2EText(t, prompt, acpE2EFinding, "after review round 1/3")
				if readResumeE2E(t, "edit.txt") != body {
					t.Fatal("fix started on the wrong content")
				}
				if testcmd.Exists(filepath.Join(dir, "hold-fix")) {
					writeCLIFile(t, dir, "fix-started", session, 0600)
					continue
				}
				body += "second line\n"
			}
			completeACPE2EEdit(t, cwd, session, server, id[1], body, in, send)
			stop := "end_turn"
			if testcmd.Exists(filepath.Join(dir, "incomplete")) {
				stop = "max_tokens"
			}
			result = e2eJSON{"stopReason": stop}
		case "session/cancel":
			appendResumeE2E(t, filepath.Join(dir, "acp-cancels"), session+"\n")
			continue
		default:
			t.Fatalf("unexpected ACP method %s", f.Method)
		}
		send(e2eJSON{"id": f.ID, "result": result})
	}
}

func completeACPE2EEdit(t *testing.T, cwd, session string, server acp.MCPServer, attempt, body string, in *json.Decoder, send func(e2eJSON)) {
	t.Helper()
	allow := func(id, kind string, input e2eJSON) {
		t.Helper()
		send(e2eJSON{"id": id, "method": "session/request_permission", "params": e2eJSON{
			"sessionId": session, "toolCall": e2eJSON{"kind": kind, "toolCallId": id, "rawInput": input},
			"options": []e2eJSON{{"kind": "allow_once", "optionId": "yes"}, {"kind": "reject_once", "optionId": "no"}},
		}})
		var permission acpE2EFrame
		if err := in.Decode(&permission); err != nil || permission.Result.Outcome.OptionID != "yes" {
			t.Fatalf("%s permission: %+v, %v", id, permission, err)
		}
	}
	allow("write", "edit", e2eJSON{"tool": "write_file", "cwd": cwd, "path": "edit.txt", "content": body})
	gittest.WriteFile(t, cwd, "edit.txt", body)
	payload := e2eJSON{"attempt": attempt, "result": e2eJSON{
		"status": "success", "files": []string{"edit.txt"}, "branch": gittest.Git(t, cwd, false, "branch", "--show-current"),
		"summary": "Update edit.txt", "prTitle": "Update edit.txt", "prBody": nil, "prUrl": nil,
	}}
	allow("submit", "other", e2eJSON{"tool": "submit_result", "server": server.Name, "arguments": payload})
	submitACPE2E(t, server, payload)
	send(e2eJSON{"method": "session/update", "params": e2eJSON{
		"sessionId": session, "update": e2eJSON{"sessionUpdate": "tool_call_update", "toolCallId": "submit", "status": "completed"},
	}})
}

func submitACPE2E(t *testing.T, server acp.MCPServer, payload e2eJSON) {
	t.Helper()
	request, err := json.Marshal(e2eJSON{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": e2eJSON{
		"name": "submit_result", "arguments": payload,
		"_meta": e2eJSON{"io.modelcontextprotocol/protocolVersion": "2026-07-28", "io.modelcontextprotocol/clientCapabilities": e2eJSON{}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(server.Command, append([]string{"-test.run=^TestHelperProcessRun$", "--"}, server.Args...)...)
	cmd.Stdin = bytes.NewReader(append(request, '\n'))
	raw, err := cmd.CombinedOutput()
	var response struct{ Result *struct{ IsError bool } }
	if err != nil || json.Unmarshal(raw, &response) != nil || response.Result == nil || response.Result.IsError {
		t.Fatalf("submit_result: %s (%v)", raw, err)
	}
}

func acpE2EReview(t *testing.T, dir string, call resumeE2EHarnessCall, args []string) e2eJSON {
	t.Helper()
	active, err := filepath.Glob(filepath.Join(dir, "dumb-factory", "o-r", "*", "coder-session-*", "attempt-*"))
	if err != nil || len(active) != 0 || strings.Contains(call.Prompt, "submit_result") || slices.Contains(args, "--mcp-config") {
		t.Fatalf("reviewer received coder authority: %v, %q, %v", active, args, err)
	}
	rec := call.Record
	if rec.Phase != store.ReviewPhaseReview || rec.HeadSHA != call.Head || rec.Branch != call.Branch || rec.MaxRounds != 3 {
		t.Fatalf("reviewer checkpoint: %+v", rec)
	}
	requireResumeE2EText(t, call.Prompt, fmt.Sprintf("Review round %d/3", rec.Round), resumeE2EURL)
	appendResumeE2E(t, filepath.Join(dir, "reviewed-heads"), call.Head+"\n")
	if rec.Round == 1 && readResumeE2E(t, "edit.txt") == "first line\n" {
		return e2eJSON{"verdict": "request_changes", "summary": "One line is missing.", "comments": []e2eJSON{{"file": "edit.txt", "line": 1, "severity": "blocker", "comment": acpE2EFinding}}}
	}
	if rec.Round != 2 || readResumeE2E(t, "edit.txt") != "first line\nsecond line\n" {
		t.Fatalf("unexpected review round or fix at %s", call.Head)
	}
	return e2eJSON{"verdict": "approve", "summary": "Both lines are present.", "comments": []e2eJSON{}}
}
