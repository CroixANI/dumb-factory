package codexpeer

import (
	"bytes"
	"encoding/json"
	"testing"

	"dumb-factory/internal/mcp"
	"dumb-factory/internal/runner"
)

var mcpMeta = map[string]any{
	"io.modelcontextprotocol/protocolVersion":    "2026-07-28",
	"io.modelcontextprotocol/clientCapabilities": map[string]any{},
}

type mcpReply struct {
	Result map[string]json.RawMessage `json:"result"`
	Error  json.RawMessage            `json:"error"`
}

func mcpCall(t *testing.T, tool runner.SubmissionTool, method string, params map[string]any) map[string]json.RawMessage {
	t.Helper()
	params["_meta"] = mcpMeta
	frame, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		t.Fatal(err)
	}
	endpoint := runner.SubmissionEndpoint{SubmissionTool: tool, Submit: func(arguments json.RawMessage) error {
		_, err := tool.Parse(tool.Name(), arguments)
		return err
	}}
	var out bytes.Buffer
	if err := mcp.Serve(bytes.NewReader(append(frame, '\n')), &out, endpoint); err != nil {
		t.Fatal(err)
	}
	var reply mcpReply
	if err := json.Unmarshal(out.Bytes(), &reply); err != nil || reply.Error != nil || reply.Result == nil {
		t.Fatalf("%s: reply %q, %v", method, out.Bytes(), err)
	}
	return reply.Result
}

func sameValue(t *testing.T, got json.RawMessage, want any) bool {
	t.Helper()
	encoded, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	return SameJSON(got, encoded)
}

func TestFixtureMatchesReviewerSubmission(t *testing.T) {
	steps, err := Exchange(Version)
	if err != nil {
		t.Fatal(err)
	}
	tool, err := runner.SubmissionToolForRole("reviewer")
	if err != nil {
		t.Fatal(err)
	}
	var listed []json.RawMessage
	if err := json.Unmarshal(mcpCall(t, tool, "tools/list", map[string]any{})["tools"], &listed); err != nil || len(listed) != 1 {
		t.Fatalf("tools/list = %q, %v", listed, err)
	}
	advertised, calls := 0, 0
	for i, step := range steps {
		body, err := payload(step.Frame)
		if err != nil {
			continue
		}
		if entry, ok := lookup(body, "/data/0/tools/"+tool.Name()); ok && entry != nil {
			advertised++
			if !sameValue(t, listed[0], entry) {
				t.Errorf("step %d advertises %v, the reviewer MCP server lists %s", i+1, entry, listed[0])
			}
		}
		item, _ := lookup(body, "/item")
		fields, _ := item.(map[string]any)
		if fields["type"] != "mcpToolCall" {
			continue
		}
		calls++
		if fields["tool"] != tool.Name() {
			t.Errorf("step %d calls %v, want %s", i+1, fields["tool"], tool.Name())
		}
		result := mcpCall(t, tool, "tools/call", map[string]any{"name": tool.Name(), "arguments": fields["arguments"]})
		if string(result["isError"]) != "false" {
			t.Errorf("step %d: the reviewer MCP server rejects the arguments: %s", i+1, result["content"])
		}
		if content, ok := lookup(fields, "/result/content"); ok && content != nil && !sameValue(t, result["content"], content) {
			t.Errorf("step %d acknowledges %v, the reviewer MCP server answers %s", i+1, content, result["content"])
		}
	}
	if advertised != 1 || calls == 0 {
		t.Fatalf("fixture advertises %s %d times and calls it %d times", tool.Name(), advertised, calls)
	}
}
