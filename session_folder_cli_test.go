package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

const (
	folderCLITestAuthor = "synthetic-author"
	folderCLITestFix    = "synthetic-fix"
	folderCLITestThird  = "synthetic-third"
)

func (s *sessionTest) outsideASession() {
	delete(s.vars, claudeSessionVariable)
	delete(s.vars, codexSessionVariable)
}

func (s *sessionTest) wantNoRecord(provider, id string) {
	s.t.Helper()
	if path, _ := store.SessionRecordPath(s.state, provider, id); testcmd.Exists(path) {
		s.t.Fatalf("%s session %s got a record", provider, id)
	}
}

func (s *sessionTest) compressCodexLog(name, started string) {
	s.t.Helper()
	dir := filepath.Join(s.codexHome, "sessions", "2027", "01", "01")
	plain := filepath.Join(dir, "rollout-2027-01-01T"+started+"-"+name+".jsonl")
	if err := os.WriteFile(plain+".zst", []byte{0x28, 0xb5, 0x2f, 0xfd}, 0o600); err != nil {
		s.t.Fatal(err)
	}
	if err := os.Remove(plain); err != nil {
		s.t.Fatal(err)
	}
}

func TestSessionRecordFolderCodexAuthorAndLaterFix(t *testing.T) {
	s := newSessionTest(t)
	s.outsideASession()
	base := t.TempDir()
	folder, sub, other := filepath.Join(base, "work"), filepath.Join(base, "work", "sub"), filepath.Join(base, "other")
	write := func(tokens int64) {
		s.writeCodexLog(folderCLITestAuthor, "", "09-00-00", folder, codexCLICall{folderCLITestAuthor, "r-author", 1, tokens, tokens})
		s.writeCodexLog(folderCLITestFix, "", "09-10-00", folder, codexCLICall{folderCLITestFix, "r-fix", 11, tokens / 2, tokens / 2})
		s.writeCodexLog("synthetic-sub", "", "09-20-00", sub, codexCLICall{"synthetic-sub", "r-sub", 21, 5, 5})
		s.writeCodexLog("synthetic-other", "", "09-30-00", other, codexCLICall{"synthetic-other", "r-other", 31, 7, 7})
	}
	s.writeLog(sessionTestID, sessionTestHead(t, sessionTestID, folder), sessionTestTotal(t, 100))
	write(100)

	if code := s.run("record", "--provider", "codex", "--category", "coding", "--cwd", folder); code != exitOK {
		t.Fatalf("exit = %d, stderr = %s", code, &s.stderr)
	}
	want := "recorded codex session " + folderCLITestAuthor + " as coding\n" +
		"recorded codex session " + folderCLITestFix + " as coding\n" +
		"recorded 2 of 2 Codex sessions\n"
	if s.stdout.String() != want || s.stderr.Len() != 0 {
		t.Fatalf("stdout = %q, stderr = %q; want stdout %q", &s.stdout, &s.stderr, want)
	}
	author, data := s.providerRecord(store.SessionProviderCodex, folderCLITestAuthor)
	wantSessionUsage(t, author, "coding", 100, false)
	fix, _ := s.providerRecord(store.SessionProviderCodex, folderCLITestFix)
	wantSessionUsage(t, fix, "coding", 50, false)
	if bytes.Contains(data, []byte(sessionTestSecret)) || bytes.Contains(data, []byte(folder)) {
		t.Fatal("the record holds private session content")
	}
	s.wantSessionFiles(
		"codex-"+folderCLITestAuthor+".json", "codex-"+folderCLITestAuthor+".lock",
		"codex-"+folderCLITestFix+".json", "codex-"+folderCLITestFix+".lock",
	)

	write(140)
	if code := s.run("record", "--provider", "codex", "--category", "review", "--cwd", folder); code != exitOK {
		t.Fatalf("repeat: exit = %d, stderr = %s", code, &s.stderr)
	}
	if !strings.HasSuffix(s.stdout.String(), "recorded 2 of 2 Codex sessions\n") {
		t.Fatalf("stdout = %q", &s.stdout)
	}
	author, _ = s.providerRecord(store.SessionProviderCodex, folderCLITestAuthor)
	wantSessionUsage(t, author, "review", 140, false)
	fix, _ = s.providerRecord(store.SessionProviderCodex, folderCLITestFix)
	wantSessionUsage(t, fix, "review", 70, false)
	s.wantNoRecord(store.SessionProviderClaude, sessionTestID)
}

func TestSessionRecordFolderClaudeKeepsTheRepository(t *testing.T) {
	installSessionTools(t, "https://github.com/acme/api.git")
	s := newSessionTest(t)
	s.outsideASession()
	folder := t.TempDir()
	s.writeLog(folderCLITestAuthor, sessionTestHead(t, folderCLITestAuthor, folder), sessionTestTotal(t, 100))
	s.writeLog(folderCLITestFix, sessionTestHead(t, folderCLITestFix, folder), sessionTestTotal(t, 30))
	if code := s.run("record", "--provider", "claude", "--category", "coding", "--cwd", folder); code != exitOK {
		t.Fatalf("exit = %d, stderr = %s", code, &s.stderr)
	}
	if !strings.Contains(s.stdout.String(), "repository: acme/api\n") || !strings.HasSuffix(s.stdout.String(), "recorded 2 of 2 Claude Code sessions\n") {
		t.Fatalf("stdout = %q", &s.stdout)
	}
	if err := os.RemoveAll(folder); err != nil {
		t.Fatal(err)
	}
	s.writeLog(folderCLITestFix, sessionTestHead(t, folderCLITestFix, folder), sessionTestTotal(t, 30), sessionTestTotal(t, 45))
	if code := s.run("record", "--provider", "claude", "--category", "coding", "--cwd", folder); code != exitOK {
		t.Fatalf("after removing the folder: exit = %d, stderr = %s", code, &s.stderr)
	}
	for id, input := range map[string]int64{folderCLITestAuthor: 100, folderCLITestFix: 45} {
		r, _ := s.record(id)
		wantSessionUsage(t, r, "coding", input, false)
		if r.Repository != "acme/api" {
			t.Fatalf("%s: repository = %q, want the earlier acme/api", id, r.Repository)
		}
	}
}

func TestSessionRecordFolderRequiresACategory(t *testing.T) {
	s := newSessionTest(t)
	folder := filepath.Join(t.TempDir(), "gone")
	s.writeLog(sessionTestID, sessionTestHead(t, sessionTestID, folder), sessionTestTotal(t, 100))
	if code := s.run("record", "--provider", "claude", "--category", "coding"); code != exitOK {
		t.Fatalf("exit = %d, stderr = %s", code, &s.stderr)
	}
	_, before := s.record(sessionTestID)
	s.writeLog(sessionTestID, sessionTestHead(t, sessionTestID, folder), sessionTestTotal(t, 100), sessionTestTotal(t, 150))
	if code := s.run("record", "--provider", "claude", "--cwd", folder); code != exitUsage {
		t.Fatalf("exit = %d, stderr = %s", code, &s.stderr)
	}
	if !strings.Contains(s.stderr.String(), "--cwd needs --category with one of planning, orchestration") || s.stdout.Len() != 0 {
		t.Fatalf("stdout = %q, stderr = %q", &s.stdout, &s.stderr)
	}
	if _, after := s.record(sessionTestID); !bytes.Equal(after, before) {
		t.Fatalf("record changed:\n%s\nwant\n%s", after, before)
	}
}

func TestSessionRecordFolderWithoutMatches(t *testing.T) {
	s := newSessionTest(t)
	s.outsideASession()
	base := t.TempDir()
	folder := filepath.Join(base, "work")
	s.writeLog("synthetic-sub", sessionTestHead(t, "synthetic-sub", filepath.Join(folder, "sub")), sessionTestTotal(t, 10))
	s.writeLog("synthetic-other", sessionTestHead(t, "synthetic-other", filepath.Join(base, "other")), sessionTestTotal(t, 10))
	s.writeCodexLog(codexCLITestRoot, "", "09-00-00", folder, codexCLICall{codexCLITestRoot, "r1", 1, 30, 30})
	if code := s.run("record", "--provider", "claude", "--category", "coding", "--cwd", folder); code != exitFailure {
		t.Fatalf("exit = %d, stderr = %s", code, &s.stderr)
	}
	if !strings.Contains(s.stderr.String(), "no Claude Code session started in this folder; nothing was recorded") || s.stdout.Len() != 0 {
		t.Fatalf("stdout = %q, stderr = %q", &s.stdout, &s.stderr)
	}
	s.wantNothingStored()
}

func TestSessionRecordFolderOneOfThreeRootsFails(t *testing.T) {
	for name, tc := range map[string]struct {
		prepare func(s *sessionTest, folder string) func()
		want    string
	}{
		"locked": {func(s *sessionTest, folder string) func() {
			s.writeLog(folderCLITestFix, sessionTestHead(s.t, folderCLITestFix, folder), sessionTestTotal(s.t, 50))
			lock, err := store.AcquireSessionLock(s.state, store.SessionProviderClaude, folderCLITestFix)
			if err != nil {
				s.t.Fatal(err)
			}
			return func() { _ = lock.Release() }
		}, store.ErrSessionLocked.Error()},
		"unreadable": {func(s *sessionTest, folder string) func() {
			s.writeLog(folderCLITestFix, sessionTestHead(s.t, folderCLITestFix, folder))
			return func() {}
		}, "the Claude Code logs of this session hold no readable usage"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSessionTest(t)
			s.outsideASession()
			folder := filepath.Join(t.TempDir(), "gone")
			s.writeLog(folderCLITestAuthor, sessionTestHead(t, folderCLITestAuthor, folder), sessionTestTotal(t, 100))
			s.writeLog(folderCLITestThird, sessionTestHead(t, folderCLITestThird, folder), sessionTestTotal(t, 20))
			release := tc.prepare(s, folder)
			defer release()
			if code := s.run("record", "--provider", "claude", "--category", "coding", "--cwd", folder); code != exitFailure {
				t.Fatalf("exit = %d, stderr = %s", code, &s.stderr)
			}
			if !strings.Contains(s.stderr.String(), "session "+folderCLITestFix+": "+tc.want) ||
				!strings.HasSuffix(s.stderr.String(), "dumb-factory session record: 1 of 3 sessions failed\n") ||
				strings.Contains(s.stderr.String(), sessionTestSecret) {
				t.Fatalf("stderr = %q", &s.stderr)
			}
			if !strings.HasSuffix(s.stdout.String(), "recorded 2 of 3 Claude Code sessions\n") {
				t.Fatalf("stdout = %q", &s.stdout)
			}
			author, _ := s.record(folderCLITestAuthor)
			wantSessionUsage(t, author, "coding", 100, false)
			third, _ := s.record(folderCLITestThird)
			wantSessionUsage(t, third, "coding", 20, false)
			s.wantNoRecord(store.SessionProviderClaude, folderCLITestFix)
		})
	}
}

func TestSessionRecordFolderWarnsAboutCompressedCodexLogs(t *testing.T) {
	s := newSessionTest(t)
	s.outsideASession()
	folder := filepath.Join(t.TempDir(), "gone")
	s.writeCodexLog(folderCLITestAuthor, "", "09-00-00", folder, codexCLICall{folderCLITestAuthor, "r-author", 1, 100, 100})
	s.writeCodexLog(folderCLITestFix, "", "09-10-00", folder, codexCLICall{folderCLITestFix, "r-fix", 11, 40, 40})
	s.compressCodexLog(folderCLITestFix, "09-10-00")
	if code := s.run("record", "--provider", "codex", "--category", "coding", "--cwd", folder); code != exitOK {
		t.Fatalf("exit = %d, stderr = %s", code, &s.stderr)
	}
	if !strings.Contains(s.stderr.String(), "warning: some Codex logs cannot be identified, so sessions of this folder can be missing") {
		t.Fatalf("stderr = %q", &s.stderr)
	}
	if !strings.Contains(s.stdout.String(), "usage is incomplete") || !strings.HasSuffix(s.stdout.String(), "recorded 1 of 1 Codex sessions\n") {
		t.Fatalf("stdout = %q", &s.stdout)
	}
	author, _ := s.providerRecord(store.SessionProviderCodex, folderCLITestAuthor)
	wantSessionUsage(t, author, "coding", 100, true)
	s.wantNoRecord(store.SessionProviderCodex, folderCLITestFix)
}

func TestSessionRecordFolderRefusesAFactoryFolder(t *testing.T) {
	s := newSessionTest(t)
	s.outsideASession()
	folder := filepath.Join(os.TempDir(), "dumb-factory", "worktrees", "synthetic-folder")
	s.writeLog(sessionTestID, sessionTestHead(t, sessionTestID, folder), sessionTestTotal(t, 100))
	if code := s.run("record", "--provider", "claude", "--category", "coding", "--cwd", folder); code != exitFailure {
		t.Fatalf("exit = %d, stderr = %s", code, &s.stderr)
	}
	if !strings.Contains(s.stderr.String(), "the folder is inside a factory runtime directory") || s.stdout.Len() != 0 {
		t.Fatalf("stdout = %q, stderr = %q", &s.stdout, &s.stderr)
	}
	s.wantNothingStored()
}

func TestSessionRecordDefaultStillSelectsOnlyTheCurrentRoot(t *testing.T) {
	s := newSessionTest(t)
	folder := filepath.Join(t.TempDir(), "gone")
	s.writeLog(sessionTestID, sessionTestHead(t, sessionTestID, folder), sessionTestTotal(t, 100))
	s.writeLog(folderCLITestFix, sessionTestHead(t, folderCLITestFix, folder), sessionTestTotal(t, 30))
	if code := s.run("record", "--provider", "claude", "--category", "planning"); code != exitOK {
		t.Fatalf("exit = %d, stderr = %s", code, &s.stderr)
	}
	if want := "recorded claude session " + sessionTestID + " as planning\n"; s.stdout.String() != want {
		t.Fatalf("stdout = %q, want %q", &s.stdout, want)
	}
	s.wantSessionFiles("claude-"+sessionTestID+".json", "claude-"+sessionTestID+".lock")

	if code := s.run("record", "--provider", "claude", "--category", "coding", "--cwd", folder); code != exitOK {
		t.Fatalf("folder: exit = %d, stderr = %s", code, &s.stderr)
	}
	for id, input := range map[string]int64{sessionTestID: 100, folderCLITestFix: 30} {
		r, _ := s.record(id)
		wantSessionUsage(t, r, "coding", input, false)
	}
}
