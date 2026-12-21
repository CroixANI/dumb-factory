package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"dumb-factory/internal/runner"
)

const meta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"client","version":"1"},"io.modelcontextprotocol/clientCapabilities":{}}`
const review = `"name":"submit_review","arguments":{"verdict":"approve","summary":"ok","comments":[]}`

func request(id, method, params string) string {
	frame := `{"jsonrpc":"2.0","method":"` + method + `"`
	if id != "" {
		frame += `,"id":` + id
	}
	if params != "" {
		frame += `,"params":` + params
	}
	return frame + "}"
}

type reply struct {
	ID     json.RawMessage `json:"id"`
	Result fields
	Error  *rpcError
}

func exchange(t *testing.T, role string, publish func(runner.Submission) error, frames ...string) []reply {
	t.Helper()
	var out bytes.Buffer
	if err := Serve(strings.NewReader(strings.Join(frames, "\n")+"\n"), &out, role, publish); err != nil {
		t.Fatal(err)
	}
	var replies []reply
	for out.Len() > 0 {
		line, err := out.ReadBytes('\n')
		var r reply
		if err != nil || json.Unmarshal(line, &r) != nil || asString(asFields(line)["jsonrpc"]) != "2.0" || (r.Error == nil) == (r.Result == nil) {
			t.Fatalf("invalid response frame %q", line)
		}
		replies = append(replies, r)
	}
	return replies
}

func expectCodes(t *testing.T, replies []reply, codes ...int) {
	t.Helper()
	if len(replies) != len(codes) {
		t.Fatalf("got %d replies, want %d", len(replies), len(codes))
	}
	for i, r := range replies {
		var got int
		if r.Error != nil {
			got = r.Error.Code
		}
		if got != codes[i] {
			t.Fatalf("reply %d got %+v, want code %d", i, r, codes[i])
		}
	}
}

func checkTool(t *testing.T, r reply, role string) {
	t.Helper()
	tool, err := runner.SubmissionToolForRole(role)
	var list []fields
	if err != nil || json.Unmarshal(r.Result["tools"], &list) != nil || len(list) != 1 || asString(list[0]["name"]) != tool.Name() || !bytes.Equal(list[0]["inputSchema"], tool.InputSchema()) {
		t.Fatalf("unexpected tool list %s", r.Result["tools"])
	}
}

func TestLegacy(t *testing.T) {
	n := 0
	list := request("2", "tools/list", "")
	init := request("1", "initialize", `{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"client","version":"1"}}`)
	call := request("3", "tools/call", `{"name":"submit_result","arguments":{"status":"success","summary":"ok","prUrl":null}}`)
	rs := exchange(t, "coder", func(s runner.Submission) error {
		n++
		if s.Coder == nil || s.Coder.Summary != "ok" || s.Review != nil {
			t.Fatalf("unexpected result %+v", s)
		}
		return nil
	},
		request("90071992547409931234", "ping", ""),
		list, init, call,
		request("", "notifications/initialized", ""),
		list, call, call, init,
	)
	expectCodes(t, rs, 0, -32600, 0, -32600, 0, 0, 0, -32600)
	if string(rs[0].ID) != "90071992547409931234" || asString(rs[2].Result["protocolVersion"]) != legacyVersion || string(rs[5].Result["isError"]) != "false" || string(rs[6].Result["isError"]) != "true" || n != 1 {
		t.Fatalf("unexpected legacy exchange %+v, published %d", rs, n)
	}
	checkTool(t, rs[4], "coder")
}

func TestModern(t *testing.T) {
	calls := 0
	params := "{" + meta + "," + review + "}"
	rs := exchange(t, "reviewer", func(s runner.Submission) error {
		if s.Review == nil || s.Review.Summary != "ok" || s.Coder != nil {
			t.Fatalf("unexpected submission %+v", s)
		}
		calls++
		if calls == 1 {
			return errors.New("private attempt path")
		}
		return nil
	},
		request("", "tools/call", params),
		request(`"attempt-1"`, "tools/call", params),
		request("42", "server/discover", "{"+meta+"}"),
		request("3", "tools/list", "{"+meta+"}"),
		request("4", "tools/call", strings.Replace(params, "approve", "invalid", 1)),
		request("5", "tools/call", params),
		request("7", "ping", "{"+meta+"}"),
		request("6", "tools/list", ""),
	)
	expectCodes(t, rs, 0, 0, 0, 0, 0, 0, -32600)
	d := rs[1].Result
	if string(d["supportedVersions"]) != `["2026-07-28","2025-11-25"]` || string(d["capabilities"]) != `{"tools":{}}` || string(d["ttlMs"]) != "0" || asString(d["cacheScope"]) != "private" {
		t.Fatalf("bad discovery %+v", d)
	}
	for _, r := range rs[:6] {
		info := asFields(asFields(r.Result["_meta"])[prefix+"serverInfo"])
		if asString(r.Result["resultType"]) != "complete" || asString(info["name"]) != "dumb-factory" || asString(info["version"]) == "" {
			t.Fatalf("missing modern result metadata %+v", r)
		}
	}
	checkTool(t, rs[2], "reviewer")
	if calls != 2 || string(rs[0].ID) != `"attempt-1"` || string(rs[0].Result["isError"]) != "true" || bytes.Contains(rs[0].Result["content"], []byte("private")) || string(rs[3].Result["isError"]) != "true" || string(rs[4].Result["isError"]) != "false" {
		t.Fatalf("unexpected modern exchange %+v, publisher called %d times", rs, calls)
	}
}

func neverPublish(t *testing.T) func(runner.Submission) error {
	t.Helper()
	return func(runner.Submission) error { t.Fatal("unexpected publication"); return nil }
}

func TestBadFrames(t *testing.T) {
	bad := []struct {
		frame string
		code  int
	}{
		{"{", -32700}, {"{} {}", -32700}, {"\xff", -32700}, {"[]", -32600}, {"{}", -32600},
		{request("1.2", "ping", ""), -32600}, {request("null", "ping", ""), -32600},
		{request("1", "unknown", ""), -32601}, {request("1", "tools/call", "null"), -32602},
		{request("1", "tools/call", "{"+meta+","+review+`,"arguments":{} }`), -32600},
		{request("1", "tools/call", "{"+strings.Replace(meta, "2026-07-28", "2099-01-01", 1)+","+review+"}"), -32022},
		{request("1", "tools/call", "{"+strings.Replace(meta, `"2026-07-28"`, "null", 1)+","+review+"}"), -32602},
		{request("1", "tools/call", "{"+strings.Replace(meta, `"io.modelcontextprotocol/clientCapabilities":{}`, `"other":{}`, 1)+","+review+"}"), -32602},
		{request("1", "tools/call", "{"+strings.Replace(meta, `"name":"client"`, `"name":0`, 1)+","+review+"}"), -32602},
		{request("1", "tools/call", "{"+meta+","+strings.Replace(review, "submit_review", "submit_result", 1)+"}"), -32602},
	}
	var frames []string
	var codes []int
	for _, tc := range bad {
		frames = append(frames, tc.frame)
		codes = append(codes, tc.code)
	}
	expectCodes(t, exchange(t, "reviewer", neverPublish(t), frames...), codes...)
}

func TestFrameBoundAndEOF(t *testing.T) {
	ping := request("1", "ping", "")
	line := ping + strings.Repeat(" ", maxFrame-len(ping))
	expectCodes(t, exchange(t, "reviewer", neverPublish(t), line), 0)
	for _, in := range []string{line + " \n" + ping + "\n", ping} {
		var out bytes.Buffer
		if err := Serve(strings.NewReader(in), &out, "reviewer", neverPublish(t)); err == nil || out.Len() != 0 {
			t.Fatalf("expected transport error and empty output, got %v, %q", err, out.String())
		}
	}
	if err := Serve(strings.NewReader(""), io.Discard, "coder", neverPublish(t)); err != nil {
		t.Fatal(err)
	}
}

func TestFlushBeforeNextRequest(t *testing.T) {
	in, send := io.Pipe()
	recv, out := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- Serve(in, out, "coder", neverPublish(t)) }()
	if _, err := io.WriteString(send, request("1", "ping", "")+"\n"); err != nil {
		t.Fatal(err)
	}
	var r reply
	if err := json.NewDecoder(recv).Decode(&r); err != nil || string(r.ID) != "1" {
		t.Fatalf("reply %+v, %v", r, err)
	}
	_ = recv.Close()
	if _, err := io.WriteString(send, request("2", "ping", "")+"\n"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("expected broken pipe, got %v", err)
	}
	_ = send.Close()
	_ = in.Close()
	_ = out.Close()
}

func TestOversizeReply(t *testing.T) {
	id := `"` + strings.Repeat("x", maxFrame-len(request(`""`, "tools/list", "{"+meta+"}"))) + `"`
	frame := request(id, "tools/list", "{"+meta+"}")
	var out bytes.Buffer
	if err := Serve(strings.NewReader(frame+"\n"), &out, "reviewer", neverPublish(t)); err == nil || out.Len() != 0 {
		t.Fatalf("oversize list reply wrote %d bytes, err %v", out.Len(), err)
	}
}

func TestInvalidContext(t *testing.T) {
	if err := Serve(nil, io.Discard, "coder", neverPublish(t)); err == nil {
		t.Fatal("expected an error for missing input")
	}
	if err := Serve(strings.NewReader(""), nil, "coder", neverPublish(t)); err == nil {
		t.Fatal("expected an error for missing output")
	}
	for _, test := range []struct {
		role    string
		publish func(runner.Submission) error
	}{
		{"archive", neverPublish(t)},
		{"coder", nil},
	} {
		var out bytes.Buffer
		if err := Serve(strings.NewReader(request("1", "ping", "")+"\n"), &out, test.role, test.publish); err == nil || out.Len() != 0 {
			t.Fatalf("invalid context wrote %q, err %v", out.String(), err)
		}
	}
}
