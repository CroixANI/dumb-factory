package acp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"dumb-factory/internal/testcmd"
)

func runCoderPeer(cmd testcmd.Command) int {
	if !slices.Equal(cmd.Args, []string{"acp", "--sandbox", "--include-default-customizations=false"}) {
		return 1
	}
	in, out := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	read := func(method string) frame {
		var f frame
		testcmd.Must(in.Decode(&f))
		if f.Method != method {
			panic("unexpected method " + f.Method)
		}
		return f
	}
	send := func(msg object) {
		msg["jsonrpc"] = "2.0"
		testcmd.Must(out.Encode(msg))
	}
	reply := func(f frame, result object) { send(object{"id": f.ID, "result": result}) }
	reply(read("initialize"), object{"protocolVersion": 1})
	newSession := read("session/new")
	var params struct {
		Cwd        string
		MCPServers []MCPServer
	}
	testcmd.Must(json.Unmarshal(newSession.Params, &params))
	opts := []object{{"id": "mode", "currentValue": "plan"}, {"id": "model", "currentValue": "test"}, {"id": "thought_level", "currentValue": "high"}}
	reply(newSession, object{"sessionId": "coder", "configOptions": opts})
	set := read("session/set_config_option")
	var setting struct{ SessionID, ConfigID, Value string }
	testcmd.Must(json.Unmarshal(set.Params, &setting))
	if setting.SessionID != "coder" || setting.ConfigID != "mode" || setting.Value != "accept-edits" {
		return 2
	}
	scenario := cmd.Data[0]
	if scenario != "unconfirmed" {
		opts[0]["currentValue"] = setting.Value
	}
	reply(set, object{"configOptions": opts})
	if scenario != "unconfirmed" {
		prompt := read("session/prompt")
		testcmd.Write(cmd.File("prompt"), "received")
		request := func(id, session string) {
			send(object{"id": id, "method": "session/request_permission", "params": object{
				"sessionId": session, "toolCall": object{"toolCallId": id, "kind": "edit", "rawInput": object{"tool": "write_file", "path": "new.go", "cwd": params.Cwd}},
				"options": []object{{"optionId": "yes", "kind": "allow_once"}, {"optionId": "all", "kind": "allow_always"}, {"optionId": "no", "kind": "reject_once"}},
			}})
		}
		decision := func(id, want string) {
			f := read("")
			var got struct {
				Outcome struct{ Outcome, OptionID string }
			}
			testcmd.Must(json.Unmarshal(f.Result, &got))
			var actualID string
			testcmd.Must(json.Unmarshal(f.ID, &actualID))
			if actualID != id || got.Outcome.Outcome != "selected" || got.Outcome.OptionID != want {
				panic("unexpected permission decision")
			}
		}
		switch scenario {
		case "mismatch":
			request("foreign", "review")
			request("late", "coder")
			decision("foreign", "no")
			read("session/cancel")
			decision("late", "no")
		case "mode", "model", "effort":
			update := object{"sessionUpdate": "current_mode_update", "currentModeId": "plan"}
			if scenario != "mode" {
				i := 1
				if scenario == "effort" {
					i = 2
				}
				opts[i]["currentValue"] = "changed"
				update = object{"sessionUpdate": "config_option_update", "configOptions": opts}
			}
			send(object{"method": "session/update", "params": object{"sessionId": "coder", "update": update}})
			read("session/cancel")
		default:
			request("edit", "coder")
			decision("edit", "yes")
			if cmd.Mode == "edit-turn" {
				return runEditTurn(cmd, params.MCPServers[0], prompt, send, read, decision)
			}
			reply(prompt, object{"stopReason": "end_turn"})
		}
	} else {
		read("session/cancel")
	}
	testcmd.Write(cmd.File("verified"), "ok")
	return 0
}

func TestCoderSession(t *testing.T) {
	for _, scenario := range []string{"allowed", "unconfirmed", "mismatch", "mode", "model", "effort"} {
		t.Run(scenario, func(t *testing.T) {
			a := fixture(t.TempDir())
			a.Binary = testcmd.Install(t, filepath.Join(a.Dir, "agy"), "coder", scenario)
			a.Model, a.Effort = "", ""
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			var setup Report
			s, err := openSession(ctx, a, coderPolicy, NativeCommand, &setup)
			if scenario == "unconfirmed" {
				if s != nil || err == nil || testcmd.Exists(filepath.Join(a.Dir, "prompt")) {
					t.Fatalf("unconfirmed mode allowed a prompt: %v", err)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if setup.Model != "test" || setup.Attempt.Effort != "high" {
					t.Fatalf("unexpected negotiated defaults: %+v", setup)
				}
				var report Report
				err = s.prompt(ctx, "Edit new.go", nil, &report)
				closeErr := s.close()
				switch scenario {
				case "allowed":
					if err != nil || closeErr != nil || report.Attempt.Allowed != 1 {
						t.Fatalf("edit: %v, close: %v, report: %+v", err, closeErr, report)
					}
				case "mismatch":
					if !errors.Is(err, errDenied) || report.Attempt.Allowed != 0 || report.Attempt.Denied != 2 {
						t.Fatalf("failed turn: %v, report: %+v", err, report)
					}
				default:
					if err == nil || errors.Is(err, io.EOF) {
						t.Fatalf("settings drift: %v", err)
					}
				}
			}
			if !testcmd.Exists(filepath.Join(a.Dir, "verified")) {
				t.Fatal("peer did not verify protocol")
			}
		})
	}
}

func TestCoderRequiredSettings(t *testing.T) {
	var advertised settings
	if err := json.Unmarshal([]byte(antigravitySettingsJSON), &advertised); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, model, effort string
		change              func(*settings)
		ok                  bool
	}{
		{name: "family and level", model: "gemini-4-neon-high", ok: true},
		{name: "unsupported effort", effort: "low"},
		{name: "missing model", change: func(s *settings) { s.ConfigOptions = slices.Delete(s.ConfigOptions, 1, 2) }},
		{name: "missing mode", change: func(s *settings) { s.ConfigOptions = s.ConfigOptions[1:] }},
		{name: "missing effort", change: func(s *settings) { s.ConfigOptions = s.ConfigOptions[:2] }},
		{name: "ambiguous effort", change: func(s *settings) { s.ConfigOptions = append(s.ConfigOptions, configOption{ID: "effort"}) }},
		{name: "edit unsupported", change: func(s *settings) { s.ConfigOptions[0].Options = []struct{ Value string }{{"plan"}} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := settings{ConfigOptions: slices.Clone(advertised.ConfigOptions)}
			if tc.change != nil {
				tc.change(&s)
			}
			targets, err := s.targets(coderPolicy, tc.model, tc.effort)
			if (err == nil) != tc.ok {
				t.Fatalf("targets %v, error %v", targets, err)
			}
			if tc.ok && (targets[0].CurrentValue != "accept-edits" || targets[1].CurrentValue != "gemini-4-neon" || targets[2].CurrentValue != "high") {
				t.Fatal(targets)
			}
		})
	}
}
