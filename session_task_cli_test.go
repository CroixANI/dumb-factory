package main

import (
	"bytes"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

const (
	taskCLITestFirstPR  = "https://github.com/example/project/pull/7"
	taskCLITestSecondPR = "https://github.com/example/project/pull/9"
	taskCLITestRelease  = "release 0.0.13"
)

func (s *sessionTest) wantTasks(provider, id string, want ...string) []byte {
	s.t.Helper()
	r, data := s.providerRecord(provider, id)
	if want == nil {
		want = []string{}
	}
	if !slices.Equal(r.Tasks, want) || r.Tasks == nil {
		s.t.Fatalf("%s session %s: tasks = %#v, want %#v", provider, id, r.Tasks, want)
	}
	return data
}

func (s *sessionTest) mustRun(args ...string) {
	s.t.Helper()
	if code := s.run(args...); code != exitOK {
		s.t.Fatalf("%q: exit = %d, stderr = %s", args, code, &s.stderr)
	}
}

func TestSessionRecordTaskLabels(t *testing.T) {
	calls := installSessionTools(t, "https://github.com/acme/api.git")
	s := newSessionTest(t)
	head := sessionTestHead(t, sessionTestID, t.TempDir())
	s.writeLog(sessionTestID, head, sessionTestTotal(t, 100))
	record := []string{"record", "--provider", "claude", "--category", "orchestration"}

	s.mustRun(append(record, "--task", taskCLITestSecondPR, "--task", taskCLITestFirstPR, "--task", taskCLITestSecondPR)...)
	wantOut := "recorded claude session " + sessionTestID + " as orchestration\nrepository: acme/api\n" +
		"task: \"" + taskCLITestFirstPR + "\"\ntask: \"" + taskCLITestSecondPR + "\"\n"
	if s.stdout.String() != wantOut || s.stderr.Len() != 0 {
		t.Fatalf("stdout = %q, stderr = %q; want stdout %q", &s.stdout, &s.stderr, wantOut)
	}
	first := s.wantTasks(store.SessionProviderClaude, sessionTestID, taskCLITestFirstPR, taskCLITestSecondPR)

	s.mustRun(append(record, "--task", taskCLITestFirstPR, "--task", taskCLITestSecondPR)...)
	if again := s.wantTasks(store.SessionProviderClaude, sessionTestID, taskCLITestFirstPR, taskCLITestSecondPR); !bytes.Equal(again, first) {
		t.Fatalf("another flag order changed the record:\n%s\nwant\n%s", again, first)
	}

	s.writeLog(sessionTestID, head, sessionTestTotal(t, 100), sessionTestTotal(t, 160))
	s.mustRun("record", "--provider", "claude")
	s.wantTasks(store.SessionProviderClaude, sessionTestID, taskCLITestFirstPR, taskCLITestSecondPR)
	r, _ := s.record(sessionTestID)
	wantSessionUsage(t, r, "orchestration", 160, false)

	s.mustRun("record", "--provider", "claude", "--task", taskCLITestRelease)
	s.wantTasks(store.SessionProviderClaude, sessionTestID, taskCLITestRelease)

	before := s.wantTasks(store.SessionProviderClaude, sessionTestID, taskCLITestRelease)
	for _, mixed := range [][]string{{"--task", "", "--task", taskCLITestFirstPR}, {"--task", taskCLITestFirstPR, "--task", ""}} {
		if code := s.run(append(record, mixed...)...); code != exitUsage {
			t.Fatalf("%q: exit = %d, stderr = %s", mixed, code, &s.stderr)
		}
		if !strings.Contains(s.stderr.String(), "an empty --task removes all labels and cannot be combined with other labels") || s.stdout.Len() != 0 {
			t.Fatalf("%q: stdout = %q, stderr = %q", mixed, &s.stdout, &s.stderr)
		}
		if _, after := s.record(sessionTestID); !bytes.Equal(after, before) {
			t.Fatalf("%q changed the record:\n%s\nwant\n%s", mixed, after, before)
		}
	}

	s.mustRun(append(record, "--task", "")...)
	if strings.Contains(s.stdout.String(), "task:") {
		t.Fatalf("stdout after clearing = %q", &s.stdout)
	}
	cleared := s.wantTasks(store.SessionProviderClaude, sessionTestID)
	if !bytes.Contains(cleared, []byte(`"tasks": []`)) {
		t.Fatalf("cleared record:\n%s", cleared)
	}
	s.mustRun("record", "--provider", "claude")
	s.wantTasks(store.SessionProviderClaude, sessionTestID)

	lines := strings.Split(strings.TrimSpace(testcmd.Read(calls)), "\n")
	if len(lines) != 6 {
		t.Fatalf("external calls = %q, want one Git call per stored recording", lines)
	}
	for _, line := range lines {
		if !strings.HasPrefix(line, "git -C ") || !strings.HasSuffix(line, " remote get-url --all origin") {
			t.Fatalf("external calls = %q, want only local Git remote lookups", lines)
		}
	}
}

func TestSessionRecordStoresTaskLabelsAsGiven(t *testing.T) {
	long := strings.Repeat("a long label ", 800)
	for name, label := range map[string]string{
		"non-URL":     "fix the flaky hub test, not a link",
		"line breaks": "first line\nsecond line\r\nthird line",
		"long text":   long,
		"spaces":      "  padded label  ",
		"HTML":        `<a href="javascript:alert(1)">x</a>`,
		"Unicode":     "задача № 7",
	} {
		t.Run(name, func(t *testing.T) {
			s := newSessionTest(t)
			s.writeLog(sessionTestID, sessionTestHead(t, sessionTestID, filepath.Join(t.TempDir(), "gone")), sessionTestTotal(t, 100))
			s.mustRun("record", "--provider", "claude", "--category", "coding", "--task", label)
			s.wantTasks(store.SessionProviderClaude, sessionTestID, label)
			escaped := strings.NewReplacer(`"`, `\"`, "\r", `\r`, "\n", `\n`).Replace(label)
			if lines := strings.Split(s.stdout.String(), "\n"); len(lines) != 3 || lines[1] != `task: "`+escaped+`"` || lines[2] != "" {
				t.Fatalf("stdout has %d lines, want the label quoted on one line", len(lines))
			}
		})
	}
}

func TestSessionRecordFolderTaskLabelsPerRoot(t *testing.T) {
	s := newSessionTest(t)
	s.outsideASession()
	folder := filepath.Join(t.TempDir(), "gone")
	s.writeCodexLog(folderCLITestAuthor, "", "09-00-00", folder, codexCLICall{folderCLITestAuthor, "r-author", 1, 100, 100})
	s.writeCodexLog(folderCLITestFix, "", "09-10-00", folder, codexCLICall{folderCLITestFix, "r-fix", 11, 40, 40})
	folderRecord := func(category string, tasks ...string) {
		t.Helper()
		args := []string{"record", "--provider", "codex", "--category", category, "--cwd", folder}
		for _, task := range tasks {
			args = append(args, "--task", task)
		}
		s.mustRun(args...)
		if !strings.HasSuffix(s.stdout.String(), "recorded 2 of 2 Codex sessions\n") {
			t.Fatalf("stdout = %q", &s.stdout)
		}
	}

	folderRecord("coding", taskCLITestSecondPR, taskCLITestFirstPR)
	for _, id := range []string{folderCLITestAuthor, folderCLITestFix} {
		s.wantTasks(store.SessionProviderCodex, id, taskCLITestFirstPR, taskCLITestSecondPR)
	}

	s.vars[codexSessionVariable] = folderCLITestFix
	s.mustRun("record", "--provider", "codex", "--task", taskCLITestSecondPR)
	s.outsideASession()
	s.wantTasks(store.SessionProviderCodex, folderCLITestAuthor, taskCLITestFirstPR, taskCLITestSecondPR)
	s.wantTasks(store.SessionProviderCodex, folderCLITestFix, taskCLITestSecondPR)

	folderRecord("review")
	s.wantTasks(store.SessionProviderCodex, folderCLITestAuthor, taskCLITestFirstPR, taskCLITestSecondPR)
	s.wantTasks(store.SessionProviderCodex, folderCLITestFix, taskCLITestSecondPR)
	for _, id := range []string{folderCLITestAuthor, folderCLITestFix} {
		if r, _ := s.providerRecord(store.SessionProviderCodex, id); r.Category != "review" {
			t.Fatalf("%s: category = %q, want review", id, r.Category)
		}
	}

	folderRecord("review", "")
	for _, id := range []string{folderCLITestAuthor, folderCLITestFix} {
		s.wantTasks(store.SessionProviderCodex, id)
	}

	folderRecord("coding", taskCLITestRelease)
	for _, id := range []string{folderCLITestAuthor, folderCLITestFix} {
		s.wantTasks(store.SessionProviderCodex, id, taskCLITestRelease)
	}
}
