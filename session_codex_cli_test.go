package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

const (
	codexCLITestRoot  = "synthetic-codex-root"
	codexCLITestChild = "synthetic-codex-child"
	codexCLITestModel = "gpt-5.5"
)

type codexCLICall struct {
	thread, response string
	minute           int
	tokens, total    int64
}

func (s *sessionTest) writeCodexLog(id, parent, started, cwd string, calls ...codexCLICall) {
	s.t.Helper()
	s.writeCodexLogAs(id, id, parent, started, cwd, calls...)
}

func (s *sessionTest) writeCodexLogAs(name, id, parent, started, cwd string, calls ...codexCLICall) {
	s.t.Helper()
	s.writeCodexLogFrom(sessionTestLogHour, name, id, parent, started, cwd, calls...)
}

func (s *sessionTest) writeCodexLogFrom(hour time.Time, name, id, parent, started, cwd string, calls ...codexCLICall) {
	s.t.Helper()
	payload := map[string]any{"id": id, "cwd": cwd, "originator": "synthetic", "source": "cli"}
	if parent != "" {
		payload["source"] = map[string]any{"subagent": map[string]any{"thread_spawn": map[string]any{"parent_thread_id": parent, "depth": 1}}}
	}
	lines := []string{
		sessionTestLine(s.t, map[string]any{"timestamp": hour.Format(time.RFC3339), "type": "session_meta", "payload": payload}),
		sessionTestLine(s.t, map[string]any{"type": "response_item", "payload": map[string]any{"text": sessionTestSecret}}),
	}
	for _, call := range calls {
		lines = append(lines, sessionTestLine(s.t, map[string]any{
			"timestamp": hour.Add(time.Duration(call.minute) * time.Minute).Format(time.RFC3339),
			"type":      "token_usage_record",
			"payload": map[string]any{
				"thread_id":          call.thread,
				"response_id":        call.response,
				"model":              codexCLITestModel,
				"usage":              map[string]int64{"input_tokens": call.tokens, "cached_input_tokens": 0, "output_tokens": 0},
				"thread_token_usage": map[string]int64{"input_tokens": call.total, "output_tokens": 0},
			},
		}))
	}
	dir := filepath.Join(s.codexHome, "sessions", hour.Format("2006"), hour.Format("01"), hour.Format("02"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		s.t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-"+hour.Format("2006-01-02")+"T"+started+"-"+name+".jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		s.t.Fatal(err)
	}
}

func (s *sessionTest) wantSessionFiles(names ...string) {
	s.t.Helper()
	if got := dirNames(s.t, filepath.Join(s.state, store.AppDirName, store.SessionsDirName)); !slices.Equal(got, names) {
		s.t.Fatalf("session directory holds %v, want %v", got, names)
	}
}

func TestSessionRecordCodexWithBothVariables(t *testing.T) {
	s := newSessionTest(t)
	cwd := filepath.Join(t.TempDir(), "gone")
	s.writeLog(sessionTestID, sessionTestHead(t, sessionTestID, cwd), sessionTestTotal(t, 100))
	s.writeCodexLog(codexCLITestRoot, "", "09-00-00", cwd, codexCLICall{codexCLITestRoot, "r1", 1, 30, 30})
	s.writeCodexLog(sessionTestID, "", "09-01-00", cwd, codexCLICall{sessionTestID, "r-other", 2, 70, 70})
	s.vars[codexSessionVariable] = codexCLITestRoot

	if code := s.run("record", "--provider", "codex", "--category", "coding"); code != exitOK {
		t.Fatalf("codex: exit = %d, stderr = %s", code, &s.stderr)
	}
	if want := "recorded codex session " + codexCLITestRoot + " as coding\n"; s.stdout.String() != want {
		t.Fatalf("stdout = %q, want %q", &s.stdout, want)
	}
	r, data := s.providerRecord(store.SessionProviderCodex, codexCLITestRoot)
	wantSessionUsage(t, r, "coding", 30, false)
	if r.Usage[0].Model != codexCLITestModel || r.Usage[0].CostUSD != nil {
		t.Fatalf("usage = %+v, want %s with unknown cost", r.Usage[0], codexCLITestModel)
	}
	if bytes.Contains(data, []byte(sessionTestSecret)) || bytes.Contains(data, []byte(cwd)) {
		t.Fatal("the record holds private session content")
	}
	s.wantSessionFiles("codex-"+codexCLITestRoot+".json", "codex-"+codexCLITestRoot+".lock")

	if code := s.run("record", "--provider", "claude", "--category", "planning"); code != exitOK {
		t.Fatalf("claude: exit = %d, stderr = %s", code, &s.stderr)
	}
	claude, _ := s.record(sessionTestID)
	wantSessionUsage(t, claude, "planning", 100, false)
	r, _ = s.providerRecord(store.SessionProviderCodex, codexCLITestRoot)
	wantSessionUsage(t, r, "coding", 30, false)
	s.wantSessionFiles("claude-"+sessionTestID+".json", "claude-"+sessionTestID+".lock", "codex-"+codexCLITestRoot+".json", "codex-"+codexCLITestRoot+".lock")
}

func TestSessionRecordCodexRefusesUnverifiedSessions(t *testing.T) {
	gone := filepath.Join(t.TempDir(), "gone")
	factory := filepath.Join(os.TempDir(), "dumb-factory", "worktrees", "synthetic-issue")
	for name, tc := range map[string]struct {
		id, logID, headID, parent, cwd, want string
	}{
		"no variable":         {"", codexCLITestRoot, codexCLITestRoot, "", gone, "CODEX_THREAD_ID is not set; run the command inside a Codex session"},
		"path in the ID":      {"../" + codexCLITestRoot, codexCLITestRoot, codexCLITestRoot, "", gone, "CODEX_THREAD_ID does not hold a valid session ID"},
		"separator in the ID": {"sessions/" + codexCLITestRoot, codexCLITestRoot, codexCLITestRoot, "", gone, "CODEX_THREAD_ID does not hold a valid session ID"},
		"no log":              {"synthetic-missing", codexCLITestRoot, codexCLITestRoot, "", gone, "session log not found"},
		"different session":   {codexCLITestRoot, codexCLITestRoot, "synthetic-other", "", gone, "session log identifies a different session"},
		"missing parent":      {codexCLITestChild, codexCLITestChild, codexCLITestChild, "synthetic-missing", gone, "parent session log not found"},
		"factory worktree":    {codexCLITestRoot, codexCLITestRoot, codexCLITestRoot, "", factory, "factory already counts its usage"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSessionTest(t)
			s.writeCodexLogAs(tc.logID, tc.headID, tc.parent, "09-00-00", tc.cwd, codexCLICall{tc.headID, "r1", 1, 100, 100})
			if tc.id != "" {
				s.vars[codexSessionVariable] = tc.id
			}
			if code := s.run("record", "--provider", "codex", "--category", "coding"); code != exitFailure {
				t.Fatalf("exit = %d, stderr = %s", code, &s.stderr)
			}
			if !strings.Contains(s.stderr.String(), tc.want) || strings.Contains(s.stderr.String(), sessionTestSecret) {
				t.Fatalf("stderr = %s, want %q", &s.stderr, tc.want)
			}
			s.wantNothingStored()
		})
	}
}

func TestSessionRecordCodexRootAndChildInEitherOrder(t *testing.T) {
	for name, order := range map[string][]string{
		"root first":  {codexCLITestRoot, codexCLITestChild},
		"child first": {codexCLITestChild, codexCLITestRoot},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSessionTest(t)
			cwd := filepath.Join(t.TempDir(), "gone")
			rootCall := codexCLICall{codexCLITestRoot, "r-root", 1, 100, 100}
			child := []codexCLICall{rootCall, {codexCLITestChild, "r-child", 3, 40, 140}}
			s.writeCodexLog(codexCLITestRoot, "", "09-00-00", cwd, rootCall)
			s.writeCodexLog(codexCLITestChild, codexCLITestRoot, "09-02-00", cwd, child...)

			s.vars[codexSessionVariable] = order[0]
			if code := s.run("record", "--provider", "codex", "--category", "coding"); code != exitOK {
				t.Fatalf("first recording from %s: exit = %d, stderr = %s", order[0], code, &s.stderr)
			}
			if want := "recorded codex session " + codexCLITestRoot + " as coding\n"; s.stdout.String() != want {
				t.Fatalf("stdout = %q, want %q", &s.stdout, want)
			}
			r, _ := s.providerRecord(store.SessionProviderCodex, codexCLITestRoot)
			wantSessionUsage(t, r, "coding", 140, false)

			s.writeCodexLog(codexCLITestRoot, "", "09-00-00", cwd, rootCall, codexCLICall{codexCLITestRoot, "r-root-2", 5, 10, 110})
			s.vars[codexSessionVariable] = order[1]
			if code := s.run("record", "--provider", "codex"); code != exitOK {
				t.Fatalf("repeat from %s: exit = %d, stderr = %s", order[1], code, &s.stderr)
			}
			r, _ = s.providerRecord(store.SessionProviderCodex, codexCLITestRoot)
			wantSessionUsage(t, r, "coding", 150, false)
			if r.SessionID != codexCLITestRoot {
				t.Fatalf("session ID = %q, want the root", r.SessionID)
			}
			s.wantSessionFiles("codex-"+codexCLITestRoot+".json", "codex-"+codexCLITestRoot+".lock")
		})
	}
}

func TestSessionRecordCodexWithoutReadableUsage(t *testing.T) {
	const want = "the Codex logs of this session hold no readable usage; nothing was recorded"
	gone := filepath.Join(t.TempDir(), "gone")
	for name, calls := range map[string][]codexCLICall{
		"no call records":   nil,
		"only copied calls": {{"synthetic-original", "r-copied", 1, 100, 100}},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSessionTest(t)
			s.vars[codexSessionVariable] = codexCLITestRoot
			s.writeCodexLog(codexCLITestRoot, "", "09-00-00", gone, calls...)
			if code := s.run("record", "--provider", "codex", "--category", "coding"); code != exitFailure {
				t.Fatalf("exit = %d, stderr = %s", code, &s.stderr)
			}
			if !strings.Contains(s.stderr.String(), want) || s.stdout.Len() != 0 {
				t.Fatalf("stdout = %s, stderr = %s", &s.stdout, &s.stderr)
			}
			if path, _ := store.SessionRecordPath(s.state, store.SessionProviderCodex, codexCLITestRoot); testcmd.Exists(path) {
				t.Fatal("a session without usage got a record")
			}
		})
	}
	t.Run("repeat", func(t *testing.T) {
		s := newSessionTest(t)
		s.vars[codexSessionVariable] = codexCLITestRoot
		s.writeCodexLog(codexCLITestRoot, "", "09-00-00", gone, codexCLICall{codexCLITestRoot, "r1", 1, 100, 100})
		if code := s.run("record", "--provider", "codex", "--category", "coding"); code != exitOK {
			t.Fatalf("exit = %d, stderr = %s", code, &s.stderr)
		}
		_, before := s.providerRecord(store.SessionProviderCodex, codexCLITestRoot)
		s.writeCodexLog(codexCLITestRoot, "", "09-00-00", gone)
		if code := s.run("record", "--provider", "codex", "--category", "review"); code != exitFailure {
			t.Fatalf("exit = %d, stderr = %s", code, &s.stderr)
		}
		if !strings.Contains(s.stderr.String(), want) {
			t.Fatalf("stderr = %s", &s.stderr)
		}
		if _, after := s.providerRecord(store.SessionProviderCodex, codexCLITestRoot); !bytes.Equal(after, before) {
			t.Fatalf("record changed:\n%s\nwant\n%s", after, before)
		}
	})
}
