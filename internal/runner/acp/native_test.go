package acp

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAntigravitySettings(t *testing.T) {
	const native = `{"configOptions":[{"id":"mode","currentValue":"plan"},{"id":"model","currentValue":"gemini-4-neon","options":[{"value":"gemini-4-neon"}]},{"id":"thought_level","currentValue":"high","options":[{"value":"high"}]}]}`
	var s settings
	if err := json.Unmarshal([]byte(native), &s); err != nil {
		t.Fatal(err)
	}
	for _, model := range []string{"gemini-4-neon", "gemini-4-neon-high"} {
		want, err := s.targets(model, "high")
		if err != nil || !s.matches(want) {
			t.Fatalf("targets %v: %v", want, err)
		}
		c := client{expected: want, session: "test"}
		for _, tc := range []struct {
			update string
			ok     bool
		}{
			{`{"sessionUpdate":"config_option_update",` + native[1:], true},
			{`{"sessionUpdate":"config_option_update",` + strings.Replace(native[1:], "high", "low", 1), false},
			{`{"sessionUpdate":"current_mode_update","currentModeId":"plan"}`, true},
			{`{"sessionUpdate":"current_mode_update","currentModeId":"auto"}`, false},
			{`{"sessionUpdate":"available_commands_update"}`, true},
			{`{"sessionUpdate":"session_info_update"}`, true},
		} {
			err := c.validateUpdate(frame{Params: json.RawMessage(`{"sessionId":"test","update":` + tc.update + `}`)})
			if (err == nil) != tc.ok {
				t.Errorf("%s: %v", tc.update, err)
			}
		}
	}
	if _, err := s.targets("gemini-4-neon-high", "medium"); err == nil {
		t.Error("accepted conflicting effort")
	}
	if _, err := s.targets("other-high", "high"); err == nil {
		t.Error("accepted unknown family")
	}
	s.ConfigOptions = append(s.ConfigOptions, configOption{ID: "effort"})
	if _, err := s.targets("", ""); err == nil {
		t.Error("ambiguous reasoning level")
	}
}

func TestAntigravityPermissions(t *testing.T) {
	a := fixture(t.TempDir())
	c := client{Attempt: a}
	cmd := strings.Join(diffArgs(a), " ")
	check := func(name string, args object, ok bool) {
		t.Helper()
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		call := toolCall{Name: name, Kind: "execute", ToolCallID: "x", RawInput: raw, Args: raw}
		if c.permitted(c.normalize(call)) != ok {
			t.Errorf("%s %s", name, raw)
		}
		call.Args = json.RawMessage(`{}`)
		if c.permitted(c.normalize(call)) {
			t.Error("accepted inconsistent arguments")
		}
	}
	check("run_command", object{"CommandLine": cmd, "WaitMsBeforeAsync": 5000, "toolSummary": "read"}, true)
	check("run_command", object{"CommandLine": ListChangesCommand(a.MergeBase, a.Head)}, true)
	check("run_command", object{"CommandLine": ListChangesCommand(a.MergeBase, "HEAD")}, false)
	for _, suffix := range []string{" && echo other", "\ntrue", " > file", ";true", " | cat", " $(other)"} {
		check("run_command", object{"CommandLine": cmd + suffix}, false)
	}
	check("run_command", object{"CommandLine": cmd, "Cwd": a.Dir + "/elsewhere"}, false)
	check("run_command", object{"CommandLine": cmd, "extra": true}, false)
	check("unknown", object{"CommandLine": cmd}, false)
	for _, server := range []string{a.Server.Name, "other"} {
		check("call_mcp_tool", object{"ServerName": server, "ToolName": "submit_review", "Arguments": peerReview("ok")}, server == a.Server.Name)
	}
}

func TestNativeInspectionOutput(t *testing.T) {
	const text = "Command exited with code 0.\n\nCommand output:\nfirst\r\nlast\r\n"
	for _, tc := range []struct {
		code   any
		output string
		ok     bool
	}{{0, text, true}, {1, text, false}, {nil, text, false}, {0, text + "more", false}} {
		raw, err := json.Marshal(object{"output": tc.output, "exit_code": tc.code})
		if err != nil {
			t.Fatal(err)
		}
		u := toolUpdate{Name: "run_command", RawOutput: raw}
		got, ok := u.inspectionOutput(text)
		if ok != tc.ok || (ok && got != "first\nlast\n") {
			t.Fatalf("inspection %q, %t", got, ok)
		}
	}
}
