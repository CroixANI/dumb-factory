package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/git"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

const (
	sessionTestID     = "synthetic-root"
	sessionTestModel  = "claude-opus-5-5"
	sessionTestSecret = "sk-synthetic-private-prompt"
)

var (
	sessionTestTime    = time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	sessionTestLogHour = time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)
)

type sessionTest struct {
	t              *testing.T
	home, state    string
	codexHome      string
	vars           map[string]string
	stdout, stderr bytes.Buffer
}

func newSessionTest(t *testing.T) *sessionTest {
	t.Helper()
	home, codexHome := t.TempDir(), t.TempDir()
	return &sessionTest{t: t, home: home, codexHome: codexHome, state: t.TempDir(), vars: map[string]string{
		"CLAUDE_CONFIG_DIR":   home,
		"CODEX_HOME":          codexHome,
		claudeSessionVariable: sessionTestID,
	}}
}

func (s *sessionTest) run(args ...string) int {
	s.stdout.Reset()
	s.stderr.Reset()
	return runSession(context.Background(), args, s.env())
}

func (s *sessionTest) env() sessionEnv {
	return sessionEnv{
		getenv:        func(name string) string { return s.vars[name] },
		userHome:      func() (string, error) { return "", errors.New("no user home in tests") },
		stateRoot:     func() (string, error) { return s.state, nil },
		now:           func() time.Time { return sessionTestTime },
		resolveFolder: git.ResolveWorkFolder,
		stdout:        &s.stdout,
		stderr:        &s.stderr,
	}
}

func (s *sessionTest) writeLog(id string, lines ...string) {
	s.t.Helper()
	path := filepath.Join(s.home, "projects", "-synthetic-work", id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		s.t.Fatal(err)
	}
}

func (s *sessionTest) record(id string) (store.SessionRecord, []byte) {
	s.t.Helper()
	return s.providerRecord(store.SessionProviderClaude, id)
}

func (s *sessionTest) providerRecord(provider, id string) (store.SessionRecord, []byte) {
	s.t.Helper()
	path, err := store.SessionRecordPath(s.state, provider, id)
	if err != nil {
		s.t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		s.t.Fatalf("read record: %v", err)
	}
	r, err := store.DecodeSessionRecord(data)
	if err != nil {
		s.t.Fatal(err)
	}
	return r, data
}

func (s *sessionTest) wantNothingStored() {
	s.t.Helper()
	if entries := dirNames(s.t, s.state); len(entries) != 0 {
		s.t.Fatalf("state directory holds %v, want nothing", entries)
	}
}

func sessionTestLine(t *testing.T, entry map[string]any) string {
	t.Helper()
	data, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func sessionTestHead(t *testing.T, id, cwd string) string {
	t.Helper()
	return sessionTestHeadAt(t, sessionTestLogHour, id, cwd)
}

func sessionTestHeadAt(t *testing.T, at time.Time, id, cwd string) string {
	t.Helper()
	return sessionTestLine(t, map[string]any{"type": "user", "timestamp": at.Format(time.RFC3339), "sessionId": id, "cwd": cwd,
		"message": map[string]any{"role": "user", "content": sessionTestSecret}})
}

func sessionTestTotal(t *testing.T, input int64) string {
	t.Helper()
	return sessionTestLine(t, map[string]any{"type": "cost-state", "modelUsage": map[string]any{sessionTestModel: map[string]any{
		"inputTokens": input, "outputTokens": 0, "cacheReadInputTokens": 0, "cacheCreationInputTokens": 0, "costUSD": float64(input) / 100}}})
}

func wantSessionUsage(t *testing.T, r store.SessionRecord, category string, input int64, partial bool) {
	t.Helper()
	if r.Category != category || r.Partial != partial || len(r.Usage) != 1 || *r.Usage[0].InputTokens != input {
		t.Fatalf("record = %+v, want category %s, input %d and partial %t", r, category, input, partial)
	}
}

func installSessionTools(t *testing.T, remote string) string {
	t.Helper()
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")
	testcmd.Install(t, filepath.Join(bin, "git"), "session-git", calls, remote)
	for _, name := range []string{"gh", "claude", "codex", "curl"} {
		testcmd.Install(t, filepath.Join(bin, name), "record", calls, name)
	}
	t.Setenv("PATH", bin)
	return calls
}

func TestSessionRecordOutsideASession(t *testing.T) {
	for name, codexThread := range map[string]string{"no variable": "", "only the Codex variable": sessionTestID} {
		t.Run(name, func(t *testing.T) {
			s := newSessionTest(t)
			s.writeLog(sessionTestID, sessionTestHead(t, sessionTestID, filepath.Join(t.TempDir(), "gone")), sessionTestTotal(t, 100))
			delete(s.vars, claudeSessionVariable)
			if codexThread != "" {
				s.vars["CODEX_THREAD_ID"] = codexThread
			}
			if code := s.run("record", "--provider", "claude", "--category", "coding"); code != exitFailure {
				t.Fatalf("exit = %d, stderr = %s", code, &s.stderr)
			}
			if !strings.Contains(s.stderr.String(), "CLAUDE_CODE_SESSION_ID is not set; run the command inside a Claude Code session") {
				t.Fatalf("stderr = %s", &s.stderr)
			}
			s.wantNothingStored()
		})
	}
}

func TestSessionRecordRejectsInvalidArguments(t *testing.T) {
	for name, args := range map[string][]string{
		"no command":                {},
		"unknown command":           {"list"},
		"no provider":               {"record", "--category", "coding"},
		"empty provider":            {"record", "--provider=", "--category", "coding"},
		"unknown provider":          {"record", "--provider", "gemini", "--category", "coding"},
		"codex category":            {"record", "--provider", "codex", "--category", "design"},
		"unknown category":          {"record", "--provider", "claude", "--category", "design"},
		"empty category":            {"record", "--provider", "claude", "--category", ""},
		"positional":                {"record", "--provider", "claude", "--category", "coding", "extra"},
		"folder without a category": {"record", "--provider", "claude", "--cwd", "."},
		"empty folder":              {"record", "--provider", "claude", "--category", "coding", "--cwd", ""},
		"blank folder":              {"record", "--provider", "codex", "--category", "coding", "--cwd", " "},
		"empty label before others": {"record", "--provider", "claude", "--category", "coding", "--task", "", "--task", "x"},
		"empty label after others":  {"record", "--provider", "claude", "--category", "coding", "--task", "x", "--task="},
		"two empty labels":          {"record", "--provider", "claude", "--category", "coding", "--task", "", "--task", ""},
		"invalid label":             {"record", "--provider", "claude", "--category", "coding", "--task", "bad\xff"},
		"task without a value":      {"record", "--provider", "claude", "--category", "coding", "--task"},
		"session ID flag":           {"record", "--provider", "claude", "--category", "coding", "--session", sessionTestID},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSessionTest(t)
			s.writeLog(sessionTestID, sessionTestHead(t, sessionTestID, filepath.Join(t.TempDir(), "gone")), sessionTestTotal(t, 100))
			if code := s.run(args...); code != exitUsage {
				t.Fatalf("exit = %d, stderr = %s", code, &s.stderr)
			}
			if !strings.Contains(s.stderr.String(), "Usage: dumb-factory "+sessionUsage) || s.stdout.Len() != 0 {
				t.Fatalf("stdout = %s, stderr = %s", &s.stdout, &s.stderr)
			}
			s.wantNothingStored()
		})
	}
}

func TestSessionRecordFirstAndRepeatedRecordings(t *testing.T) {
	calls := installSessionTools(t, "https://github.com/acme/api.git")
	s := newSessionTest(t)
	cwd := t.TempDir()
	head := sessionTestHead(t, sessionTestID, cwd)
	s.writeLog(sessionTestID, head, sessionTestTotal(t, 100))

	if code := s.run("record", "--provider", "claude"); code != exitUsage {
		t.Fatalf("first recording without a category: exit = %d, stderr = %s", code, &s.stderr)
	}
	if !strings.Contains(s.stderr.String(), "a category is required for the first recording") {
		t.Fatalf("stderr = %s", &s.stderr)
	}
	if path, _ := store.SessionRecordPath(s.state, store.SessionProviderClaude, sessionTestID); testcmd.Exists(path) {
		t.Fatal("a recording without a category stored a record")
	}

	if code := s.run("record", "--provider", "claude", "--category", "coding"); code != exitOK {
		t.Fatalf("first recording: exit = %d, stderr = %s", code, &s.stderr)
	}
	if want := "recorded claude session " + sessionTestID + " as coding\nrepository: acme/api\n"; s.stdout.String() != want {
		t.Fatalf("stdout = %q, want %q", &s.stdout, want)
	}
	r, data := s.record(sessionTestID)
	wantSessionUsage(t, r, "coding", 100, false)
	if r.Repository != "acme/api" || len(r.Tasks) != 0 || !r.RecordedAt.Equal(sessionTestTime) || r.Usage[0].CostUSD == nil || *r.Usage[0].CostUSD != 1 {
		t.Fatalf("record = %+v", r)
	}
	for _, private := range []string{sessionTestSecret, cwd} {
		if bytes.Contains(data, []byte(private)) || strings.Contains(s.stdout.String()+s.stderr.String(), private) {
			t.Fatalf("record or output contains %q", private)
		}
	}

	s.writeLog(sessionTestID, head, sessionTestTotal(t, 100), sessionTestTotal(t, 150))
	if code := s.run("record", "--provider", "claude"); code != exitOK {
		t.Fatalf("repeat without a category: exit = %d, stderr = %s", code, &s.stderr)
	}
	r, _ = s.record(sessionTestID)
	wantSessionUsage(t, r, "coding", 150, false)

	if code := s.run("record", "--provider", "claude", "--category", "review"); code != exitOK {
		t.Fatalf("repeat with a new category: exit = %d, stderr = %s", code, &s.stderr)
	}
	r, _ = s.record(sessionTestID)
	wantSessionUsage(t, r, "review", 150, false)

	s.writeLog(sessionTestID, head, sessionTestTotal(t, 80))
	if code := s.run("record", "--provider", "claude", "--category", "planning"); code != exitOK {
		t.Fatalf("smaller reading: exit = %d, stderr = %s", code, &s.stderr)
	}
	if !strings.Contains(s.stderr.String(), "warning: the logs show less usage than the earlier record") ||
		!strings.Contains(s.stdout.String(), "the record is marked partial") {
		t.Fatalf("stdout = %s, stderr = %s", &s.stdout, &s.stderr)
	}
	r, _ = s.record(sessionTestID)
	wantSessionUsage(t, r, "planning", 150, true)

	lines := strings.Split(strings.TrimSpace(testcmd.Read(calls)), "\n")
	if len(lines) != 5 {
		t.Fatalf("external calls = %q, want one Git call per recording", lines)
	}
	for _, line := range lines {
		if !strings.HasPrefix(line, "git -C ") || !strings.HasSuffix(line, " remote get-url --all origin") {
			t.Fatalf("external calls = %q, want only local Git remote lookups", lines)
		}
	}
	if names := dirNames(t, filepath.Join(s.state, store.AppDirName, store.SessionsDirName)); !slices.Equal(names, []string{"claude-" + sessionTestID + ".json", "claude-" + sessionTestID + ".lock"}) {
		t.Fatalf("session directory holds %v", names)
	}
}

func TestSessionRecordUsesOnlyTheClaudeVariable(t *testing.T) {
	s := newSessionTest(t)
	cwd := filepath.Join(t.TempDir(), "removed-worktree")
	s.writeLog(sessionTestID, sessionTestHead(t, sessionTestID, cwd), sessionTestTotal(t, 100))
	s.writeLog("synthetic-other", sessionTestHead(t, "synthetic-other", cwd), sessionTestTotal(t, 40))
	s.vars["CODEX_THREAD_ID"] = "synthetic-other"
	if code := s.run("record", "--provider", "claude", "--category", "planning"); code != exitOK {
		t.Fatalf("exit = %d, stderr = %s", code, &s.stderr)
	}
	r, _ := s.record(sessionTestID)
	wantSessionUsage(t, r, "planning", 100, false)
	if r.Repository != "" {
		t.Fatalf("repository of a removed folder = %q", r.Repository)
	}
	if names := dirNames(t, filepath.Join(s.state, store.AppDirName, store.SessionsDirName)); !slices.Equal(names, []string{"claude-" + sessionTestID + ".json", "claude-" + sessionTestID + ".lock"}) {
		t.Fatalf("session directory holds %v", names)
	}
}

func TestSessionRecordRefusesUnverifiedSessions(t *testing.T) {
	gone := filepath.Join(t.TempDir(), "gone")
	for name, tc := range map[string]struct {
		id, logID, headID, cwd, want string
	}{
		"path in the ID":    {"../" + sessionTestID, sessionTestID, sessionTestID, gone, "does not hold a valid session ID"},
		"no log":            {"synthetic-missing", sessionTestID, sessionTestID, gone, "session log not found"},
		"different session": {sessionTestID, sessionTestID, "synthetic-other", gone, "session log identifies a different session"},
		"factory worktree":  {sessionTestID, sessionTestID, sessionTestID, filepath.Join(os.TempDir(), "dumb-factory", "worktrees", "synthetic-issue"), "factory already counts its usage"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSessionTest(t)
			s.writeLog(tc.logID, sessionTestHead(t, tc.headID, tc.cwd), sessionTestTotal(t, 100))
			s.vars[claudeSessionVariable] = tc.id
			if code := s.run("record", "--provider", "claude", "--category", "coding"); code != exitFailure {
				t.Fatalf("exit = %d, stderr = %s", code, &s.stderr)
			}
			if !strings.Contains(s.stderr.String(), tc.want) || strings.Contains(s.stderr.String(), sessionTestSecret) {
				t.Fatalf("stderr = %s, want %q", &s.stderr, tc.want)
			}
			s.wantNothingStored()
		})
	}
}

func TestSessionRecordFailsWhileAnotherCommandRecords(t *testing.T) {
	s := newSessionTest(t)
	s.writeLog(sessionTestID, sessionTestHead(t, sessionTestID, filepath.Join(t.TempDir(), "gone")), sessionTestTotal(t, 100))
	lock, err := store.AcquireSessionLock(s.state, store.SessionProviderClaude, sessionTestID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Release() }()
	if code := s.run("record", "--provider", "claude", "--category", "coding"); code != exitFailure {
		t.Fatalf("exit = %d, stderr = %s", code, &s.stderr)
	}
	if !strings.Contains(s.stderr.String(), store.ErrSessionLocked.Error()) {
		t.Fatalf("stderr = %s", &s.stderr)
	}
	if path, _ := store.SessionRecordPath(s.state, store.SessionProviderClaude, sessionTestID); testcmd.Exists(path) {
		t.Fatal("a locked session got a record")
	}
}

func TestSessionRecordFailedWrites(t *testing.T) {
	t.Run("state directory is a file", func(t *testing.T) {
		s := newSessionTest(t)
		s.writeLog(sessionTestID, sessionTestHead(t, sessionTestID, filepath.Join(t.TempDir(), "gone")), sessionTestTotal(t, 100))
		s.state = filepath.Join(t.TempDir(), "state")
		if err := os.WriteFile(s.state, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if code := s.run("record", "--provider", "claude", "--category", "coding"); code != exitFailure {
			t.Fatalf("exit = %d, stderr = %s", code, &s.stderr)
		}
		dir := filepath.Join(s.state, store.AppDirName, store.SessionsDirName)
		if !strings.Contains(s.stderr.String(), "cannot write session records in "+dir) {
			t.Fatalf("stderr = %s, want the directory %s", &s.stderr, dir)
		}
	})
	t.Run("no readable usage on a repeat", func(t *testing.T) {
		s := newSessionTest(t)
		head := sessionTestHead(t, sessionTestID, filepath.Join(t.TempDir(), "gone"))
		s.writeLog(sessionTestID, head, sessionTestTotal(t, 100))
		if code := s.run("record", "--provider", "claude", "--category", "coding"); code != exitOK {
			t.Fatalf("exit = %d, stderr = %s", code, &s.stderr)
		}
		_, before := s.record(sessionTestID)
		s.writeLog(sessionTestID, head)
		if code := s.run("record", "--provider", "claude", "--category", "review"); code != exitFailure {
			t.Fatalf("exit = %d, stderr = %s", code, &s.stderr)
		}
		if !strings.Contains(s.stderr.String(), "hold no readable usage; nothing was recorded") {
			t.Fatalf("stderr = %s", &s.stderr)
		}
		if _, after := s.record(sessionTestID); !bytes.Equal(after, before) {
			t.Fatalf("record changed:\n%s\nwant\n%s", after, before)
		}
	})
}

func TestSessionCLIOutsideASession(t *testing.T) {
	for name, tc := range map[string]struct {
		args []string
		code int
		want string
	}{
		"normal terminal": {[]string{"session", "record", "--provider", "claude", "--category", "coding"}, exitFailure, "CLAUDE_CODE_SESSION_ID is not set"},
		"folder":          {[]string{"session", "record", "--provider", "claude", "--category", "coding", "--cwd", "gone"}, exitFailure, "no Claude Code session started in this folder"},
		"factory flag":    {[]string{"--once", "session", "record", "--provider", "claude"}, exitUsage, "session cannot follow --once"},
		"config flag":     {[]string{"--config=x.json", "session", "record", "--provider", "claude"}, exitUsage, "session cannot follow --config"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			cmd := hubCLICommand(t, dir, tc.args...)
			out, _ := cmd.CombinedOutput()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != tc.code || !strings.Contains(string(out), tc.want) {
				t.Fatalf("exit = %v, output = %s", cmd.ProcessState, out)
			}
			if entries := dirNames(t, dir); len(entries) != 0 {
				t.Fatalf("the command wrote %v", entries)
			}
		})
	}
}

func TestSessionRecordCanceledDuringFolderLookup(t *testing.T) {
	s := newSessionTest(t)
	s.writeLog(sessionTestID, sessionTestHead(t, sessionTestID, filepath.Join(t.TempDir(), "gone")), sessionTestTotal(t, 100))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env := s.env()
	env.resolveFolder = func(context.Context, string) (git.WorkFolder, error) {
		cancel()
		return git.WorkFolder{}, nil
	}
	if code := runSession(ctx, []string{"record", "--provider", "claude", "--category", "coding"}, env); code != exitFailure {
		t.Fatalf("exit = %d, stdout = %s", code, &s.stdout)
	}
	s.wantNothingStored()
}

func TestSessionRecordFromChildUsesRootOnce(t *testing.T) {
	s := newSessionTest(t)
	cwd := filepath.Join(t.TempDir(), "gone")
	s.writeLog(sessionTestID, sessionTestHead(t, sessionTestID, cwd), sessionTestTotal(t, 100))
	dir := filepath.Join(s.home, "projects", "-synthetic-work", sessionTestID, "subagents")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	const child = "agent-synthetic"
	log := sessionTestHead(t, sessionTestID, cwd) + "\n" + sessionTestTotal(t, 30) + "\n"
	if err := os.WriteFile(filepath.Join(dir, child+".jsonl"), []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}
	s.vars[claudeSessionVariable] = child
	if code := s.run("record", "--provider", "claude", "--category", "review"); code != exitOK {
		t.Fatalf("record from child: exit = %d, stderr = %s", code, &s.stderr)
	}
	r, _ := s.record(sessionTestID)
	wantSessionUsage(t, r, "review", 100, false)
	s.vars[claudeSessionVariable] = sessionTestID
	if code := s.run("record", "--provider", "claude"); code != exitOK {
		t.Fatalf("record from root: exit = %d, stderr = %s", code, &s.stderr)
	}
	r, _ = s.record(sessionTestID)
	wantSessionUsage(t, r, "review", 100, false)
	if path, _ := store.SessionRecordPath(s.state, store.SessionProviderClaude, child); testcmd.Exists(path) {
		t.Fatal("the child received its own record")
	}
}

func TestUsageNamesSessionRecordAndReload(t *testing.T) {
	out, err := hubCLICommand(t, t.TempDir(), "--help").CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	requireCLIText(t, string(out), "session record --provider <claude|codex> [--category <name>] [--cwd <folder>] [--task <text>]...", "reload [--repo <owner/repo>]")
}
