package main

import (
	"bytes"
	"html"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/hub"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
	"dumb-factory/internal/testnet"
)

const (
	orchestratedFirstPR  = "https://github.com/acme/api/pull/7"
	orchestratedSecondPR = "https://github.com/acme/api/pull/9"
	orchestratorID       = "synthetic-orchestrator"
)

type orchestratedRun struct {
	*sessionTest
	hour                   time.Time
	orchestrator, checkout string
	worktrees              map[string]string
}

func newOrchestratedRun(t *testing.T, stateRoot string) *orchestratedRun {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := newSessionTest(t)
	s.outsideASession()
	s.state = stateRoot
	run := &orchestratedRun{sessionTest: s, hour: time.Now().UTC().Truncate(time.Hour).Add(-time.Hour),
		orchestrator: filepath.Join(base, "orchestrator"), checkout: filepath.Join(base, "api"), worktrees: map[string]string{}}
	folders := []string{run.orchestrator, run.checkout}
	for _, name := range []string{"author-7", "review-7", "author-9", "review-9"} {
		run.worktrees[name] = filepath.Join(base, "worktrees", name)
		folders = append(folders, run.worktrees[name])
	}
	for _, folder := range folders {
		if err := os.MkdirAll(folder, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return run
}

func (r *orchestratedRun) claude(id, folder string, totals ...int64) {
	r.t.Helper()
	lines := []string{sessionTestHeadAt(r.t, r.hour, id, folder)}
	for _, total := range totals {
		lines = append(lines, sessionTestTotal(r.t, total))
	}
	r.writeLog(id, lines...)
}

func (r *orchestratedRun) codex(id, parent, folder string, minute int, tokens ...int64) {
	r.t.Helper()
	var calls []codexCLICall
	var total int64
	for index, used := range tokens {
		total += used
		calls = append(calls, codexCLICall{id, id + "-response-" + string(rune('a'+index)), minute + index, used, total})
	}
	started := r.hour.Add(time.Duration(minute) * time.Minute).Format("15-04-05")
	r.writeCodexLogFrom(r.hour, id, id, parent, started, folder, calls...)
}

func (r *orchestratedRun) writeLogs(orchestratorTotals ...int64) {
	r.t.Helper()
	r.claude(orchestratorID, r.orchestrator, orchestratorTotals...)
	r.codex("synthetic-author-7", "", r.worktrees["author-7"], 1, 300, 200)
	r.codex("synthetic-fix-7", "", r.worktrees["author-7"], 10, 100)
	r.claude("synthetic-review-7", r.worktrees["review-7"], 100)
	r.claude("synthetic-author-9", r.worktrees["author-9"], 120, 300)
	r.codex("synthetic-review-9", "", r.worktrees["review-9"], 20, 50)
	r.codex("synthetic-review-9-child", "synthetic-review-9", r.orchestrator, 25, 20)
	r.claude("synthetic-sub-7", filepath.Join(r.worktrees["review-7"], "sub"), 70)
	r.claude("synthetic-checkout", r.checkout, 900)
	r.codex("synthetic-orchestrator-codex", "", r.orchestrator, 40, 600)
}

func (r *orchestratedRun) record(args ...string) {
	r.t.Helper()
	if code := r.run(append([]string{"record"}, args...)...); code != exitOK {
		r.t.Fatalf("%v: exit = %d, stdout = %s, stderr = %s", args, code, &r.stdout, &r.stderr)
	}
}

func (r *orchestratedRun) recordAll() {
	r.t.Helper()
	r.vars[claudeSessionVariable] = orchestratorID
	r.record("--provider", "claude", "--category", "orchestration", "--task", orchestratedFirstPR)
	r.record("--provider", "codex", "--category", "coding", "--cwd", r.worktrees["author-7"], "--task", orchestratedFirstPR)
	r.record("--provider", "claude", "--category", "review", "--cwd", r.worktrees["review-7"], "--task", orchestratedFirstPR)
	r.record("--provider", "claude", "--category", "coding", "--cwd", r.worktrees["author-9"], "--task", orchestratedSecondPR)
	r.record("--provider", "codex", "--category", "review", "--cwd", r.worktrees["review-9"], "--task", orchestratedSecondPR)
	r.writeLogs(250, 400)
	r.record("--provider", "claude", "--category", "orchestration", "--task", orchestratedSecondPR, "--task", orchestratedFirstPR)
	delete(r.vars, claudeSessionVariable)
}

func sessionsDirectory(t *testing.T, stateRoot string) map[string][]byte {
	t.Helper()
	dir := filepath.Join(stateRoot, store.AppDirName, store.SessionsDirName)
	files := map[string][]byte{}
	for _, name := range dirNames(t, dir) {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		files[name] = data
	}
	return files
}

func sessionPageRows(t *testing.T, page, table string) []string {
	t.Helper()
	_, section, found := strings.Cut(page, `<section id="sessions"`)
	section, _, closed := strings.Cut(section, "</section>")
	_, rows, named := strings.Cut(section, `data-table="`+table+`">`)
	rows, _, ended := strings.Cut(rows, "</table>")
	if !found || !closed || !named || !ended {
		t.Fatalf("the page has no %s table in its sessions section:\n%.3000s", table, page)
	}
	tags := regexp.MustCompile(`<[^>]*>`)
	var texts []string
	for _, row := range strings.Split(rows, `<tr role="row" data-row=`)[1:] {
		row, _, _ = strings.Cut(row, "</tr>")
		_, row, _ = strings.Cut(row, ">")
		texts = append(texts, strings.Join(strings.Fields(html.UnescapeString(tags.ReplaceAllString(row, " "))), " "))
	}
	return texts
}

func wantSessionRows(t *testing.T, page, table string, want ...string) {
	t.Helper()
	if got := sessionPageRows(t, page, table); !slices.Equal(got, want) {
		t.Errorf("%s rows:\n%s\nwant:\n%s", table, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestSessionsOfAnOrchestratorReachTheLocalHubPage(t *testing.T) {
	testnet.RequireLoopback(t)
	calls := installSessionTools(t, "https://github.com/acme/api.git")
	home := t.TempDir()
	root := hubStateRoot(home)
	r := newOrchestratedRun(t, root)
	r.writeLogs(250)
	r.recordAll()

	ids := []string{orchestratorID, "synthetic-review-7", "synthetic-author-9"}
	codexIDs := []string{"synthetic-author-7", "synthetic-fix-7", "synthetic-review-9"}
	var names []string
	for _, id := range ids {
		names = append(names, "claude-"+id+".json", "claude-"+id+".lock")
	}
	for _, id := range codexIDs {
		names = append(names, "codex-"+id+".json", "codex-"+id+".lock")
	}
	slices.Sort(names)
	r.wantSessionFiles(names...)
	orchestrator, _ := r.providerRecord(store.SessionProviderClaude, orchestratorID)
	if !slices.Equal(orchestrator.Tasks, []string{orchestratedFirstPR, orchestratedSecondPR}) || orchestrator.Repository != "acme/api" {
		t.Errorf("orchestrator record = %+v", orchestrator)
	}
	for _, line := range strings.Split(strings.TrimSpace(testcmd.Read(calls)), "\n") {
		if !strings.HasPrefix(line, "git -C ") || !strings.HasSuffix(line, " remote get-url --all origin") {
			t.Fatalf("recording made the external call %q, want only local Git remote lookups", line)
		}
	}
	before := sessionsDirectory(t, root)
	for name, data := range before {
		for _, private := range []string{sessionTestSecret, r.orchestrator, r.checkout, r.worktrees["author-7"]} {
			if bytes.Contains(data, []byte(private)) {
				t.Errorf("%s holds private session content %q", name, private)
			}
		}
	}

	_, base := startHubCLI(t, home)
	var page string
	waitFor(t, "the recorded sessions on the statistics page", func() bool {
		var code int
		code, page = get(t, base+hub.StatisticsPath)
		return code == http.StatusOK && strings.Contains(page, "6 sessions recorded")
	})
	wantSessionRows(t, page, "session-categories",
		"All sessions Sessions 6 Input 1.47K Output 0 Reported cost $8.00 · known for 3 of 6 sessions",
		"Orchestration Sessions 1 Input 400 Output 0 Reported cost $4.00",
		"Coding Sessions 3 Input 900 Output 0 Reported cost $3.00 · known for 1 of 3 sessions",
		"Review Sessions 2 Input 170 Output 0 Reported cost $1.00 · known for 1 of 2 sessions",
	)
	wantSessionRows(t, page, "session-models",
		"Claude Code · claude-opus-5-5 Sessions 3 Input 800 Output 0 Reported cost $8.00",
		"Codex · gpt-5.5 Sessions 3 Input 670 Output 0 Reported cost unknown · known for 0 of 3 sessions",
	)
	wantSessionRows(t, page, "session-tasks",
		orchestratedFirstPR+" Sessions 3 Input 700 Output 0 Reported cost $1.00 · known for 1 of 3 sessions",
		orchestratedSecondPR+" Sessions 2 Input 370 Output 0 Reported cost $3.00 · known for 1 of 2 sessions",
		"Shared by 2 tasks "+orchestratedFirstPR+" "+orchestratedSecondPR+" Sessions 1 Input 400 Output 0 Reported cost $4.00",
	)
	if _, unlisted := get(t, base+hub.StatisticsPath+"?repository=acme/api"); strings.Contains(unlisted, `<section id="sessions"`) {
		t.Error("a repository without a factory shows the sessions")
	}

	for _, path := range []string{hub.OverviewPath, "/api/statistics", "/"} {
		code, body := get(t, base+path)
		if code != http.StatusOK {
			t.Errorf("%s = %d", path, code)
		}
		for _, private := range []string{orchestratorID, orchestratedFirstPR, "synthetic-author-7"} {
			if strings.Contains(body, private) {
				t.Errorf("%s reports the recorded session detail %q", path, private)
			}
		}
	}
	if after := sessionsDirectory(t, root); len(after) != len(before) {
		t.Errorf("the hub changed the session records: %d files, want %d", len(after), len(before))
	} else {
		for name, data := range before {
			if !bytes.Equal(after[name], data) {
				t.Errorf("the hub changed %s", name)
			}
		}
	}
}
