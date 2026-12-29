package release

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/delivery"
	"dumb-factory/internal/git"
	"dumb-factory/internal/git/gittest"
	"dumb-factory/internal/github"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

const (
	endToEndArchiveURL   = "https://github.com/o/r/pull/50"
	endToEndArchiveExtra = "archive-notes.txt"
	endToEndChange       = "lifecycle-auto"
)

type archiveEndToEnd struct {
	t          *testing.T
	clone      string
	remote     string
	state      string
	coderDir   string
	base       string
	reconciler *Reconciler
	runs       func() []store.RunSummary
	closed     []int
}

func newArchiveEndToEnd(t *testing.T, openPR bool) *archiveEndToEnd {
	t.Helper()
	clone, remote := gittest.NewOriginClone(t)
	for path, content := range map[string]string{
		"archive-skill.md":                                    "ARCHIVE SKILL\n",
		"openspec/specs/.keep":                                "",
		"openspec/changes/archive/.keep":                      "",
		"openspec/changes/" + endToEndChange + "/proposal.md": "# Proposal\n",
		"openspec/changes/" + endToEndChange + "/tasks.md":    "# Tasks\n\n- [x] 1.1 Done\n",
	} {
		gittest.WriteFile(t, clone, path, content)
	}
	e := &archiveEndToEnd{t: t, clone: clone, remote: remote, state: t.TempDir(), coderDir: t.TempDir()}
	e.base = gittest.CommitAll(t, clone, "add an active change")
	gittest.Git(t, clone, false, "push", "-q", "origin", "main")
	if openPR {
		branch := github.ArchiveBranchName(2)
		gittest.Git(t, clone, false, "checkout", "-q", "-b", branch)
		gittest.Git(t, clone, false, "mv", "openspec/changes/"+endToEndChange, "openspec/changes/archive/2026-12-29-"+endToEndChange)
		gittest.Git(t, clone, false, "commit", "-q", "-m", "archive by hand")
		gittest.Git(t, clone, false, "push", "-q", "origin", branch)
		gittest.Git(t, clone, false, "checkout", "-q", "main")
		gittest.Git(t, clone, false, "branch", "-q", "-D", branch)
	}
	gittest.Git(t, clone, false, "remote", "set-url", "origin", "git@github.com:o/r.git")

	bin := t.TempDir()
	testcmd.Install(t, filepath.Join(bin, "gh"), "archive-e2e-gh")
	ssh := testcmd.Install(t, filepath.Join(bin, "archive-ssh"), "archive-e2e-ssh")
	coder := testcmd.Install(t, filepath.Join(e.coderDir, "claude"), "archive-e2e-coder")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GIT_SSH_COMMAND", "")
	if err := os.Unsetenv("GIT_SSH_COMMAND"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_SSH", ssh)
	t.Setenv("GIT_SSH_VARIANT", "simple")
	t.Setenv("ARCHIVE_E2E_REMOTE", remote)
	t.Setenv("ARCHIVE_E2E_STATE", e.state)
	t.Setenv("ARCHIVE_E2E_EXTRA", "")
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	wm, err := git.NewWorktreeManager(clone, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Repo: "o/r", ArchiveSkill: "archive-skill.md",
		AutoCloseMilestone: true, AutoArchiveOpenSpec: true, CompareArchivePlans: true,
		Coder: config.AgentConfig{Provider: "claude", Binary: coder},
	}
	tele, runs := startTelemetry(t)
	e.runs = runs
	d := delivery.New(delivery.Options{
		Config: cfg, Owner: "o", Repo: "r", RepoRoot: clone, LogDir: t.TempDir(), Poll: time.Millisecond,
		Worktrees: wm, Logger: discardLogger(), Telemetry: tele,
	})
	m := New(Options{
		Config: cfg, Owner: "o", Repo: "r", RepoRoot: clone, Worktrees: wm, Poll: time.Millisecond,
		Logger: discardLogger(), Delivery: d, Telemetry: tele,
	})
	ms := completeMilestone()
	m.ops.listMilestones = func(context.Context) ([]github.MilestoneInfo, error) {
		if len(e.closed) != 0 {
			return nil, nil
		}
		return []github.MilestoneInfo{ms}, nil
	}
	m.ops.getMilestone = func(context.Context, int) (github.MilestoneInfo, error) { return ms, nil }
	m.ops.listMilestoneIssues = func(context.Context, github.MilestoneInfo) ([]github.Issue, error) {
		return []github.Issue{task(100, "CLOSED", "")}, nil
	}
	m.ops.closeMilestone = func(_ context.Context, n int) error {
		e.closed = append(e.closed, n)
		return nil
	}
	m.ops.listOpenPRs = func(context.Context) ([]github.PullRequest, error) { return nil, nil }
	m.ops.findArchivePR = func(context.Context, int) (github.ArchivePR, error) {
		if !openPR || testcmd.Exists(e.merged()) {
			return github.ArchivePR{}, nil
		}
		return github.ArchivePR{
			URL: endToEndArchiveURL, Number: 50, Branch: github.ArchiveBranchName(2),
			HeadSHA: e.remoteHead(github.ArchiveBranchName(2)), MilestoneNumber: 2,
		}, nil
	}
	wait := m.ops.waitForMerge
	m.ops.waitForMerge = func(ctx context.Context, pr github.ArchivePR) delivery.PROutcome {
		gittest.Git(t, remote, false, "update-ref", "refs/heads/main", e.remoteHead(pr.Branch), e.base)
		testcmd.Write(e.merged(), "")
		return wait(ctx, pr)
	}
	e.reconciler = m
	return e
}

func (e *archiveEndToEnd) merged() string { return filepath.Join(e.state, "merged") }

func (e *archiveEndToEnd) remoteHead(branch string) string {
	return gittest.Git(e.t, e.remote, false, "rev-parse", "refs/heads/"+branch)
}

func (e *archiveEndToEnd) reconcile() IdleResult {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	return e.reconciler.Reconcile(ctx)
}

func (e *archiveEndToEnd) githubCalls(prefix string) int {
	raw, _ := os.ReadFile(filepath.Join(e.state, "gh-calls"))
	var n int
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, prefix) {
			n++
		}
	}
	return n
}

func (e *archiveEndToEnd) coderRuns() int {
	raw, _ := os.ReadFile(filepath.Join(e.coderDir, "runs"))
	return strings.Count(string(raw), "\n")
}

func (e *archiveEndToEnd) archiveRun() store.RunSummary {
	e.t.Helper()
	runs := e.runs()
	if len(runs) != 1 || runs[0].Kind != store.KindArchive {
		e.t.Fatalf("runs = %+v, want one archive run", runs)
	}
	return runs[0]
}

func TestArchiveComparisonThroughDeliveryAndMilestoneClosure(t *testing.T) {
	for _, tc := range []struct {
		name  string
		extra string
		want  store.ArchiveComparison
	}{
		{name: "match", want: store.ArchiveComparison{Outcome: store.ArchiveComparisonMatch}},
		{name: "mismatch", extra: endToEndArchiveExtra,
			want: store.ArchiveComparison{Outcome: store.ArchiveComparisonMismatch, Differences: 1, Unexpected: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newArchiveEndToEnd(t, false)
			t.Setenv("ARCHIVE_E2E_EXTRA", tc.extra)
			if got := e.reconcile(); !got.Changed || got.Failed {
				t.Fatalf("Reconcile = %+v, want the milestone closed", got)
			}
			if !reflect.DeepEqual(e.closed, []int{2}) {
				t.Fatalf("closed milestones = %v, want [2]", e.closed)
			}
			if runs, creates := e.coderRuns(), e.githubCalls("pr create "); runs != 1 || creates != 1 {
				t.Fatalf("coder runs = %d, PR creations = %d, want one of each", runs, creates)
			}
			head := e.remoteHead(github.ArchiveBranchName(2))
			if main := e.remoteHead("main"); main != head {
				t.Fatalf("origin main = %s, want the merged archive head %s", main, head)
			}
			if parents := gittest.Git(t, e.clone, false, "rev-list", "--parents", "-n", "1", head); parents != head+" "+e.base {
				t.Fatalf("archive commit parents = %q, want %s on %s", parents, head, e.base)
			}
			published := gittest.Git(t, e.clone, false, "ls-tree", "-r", "--name-only", head)
			if strings.Contains(published, endToEndArchiveExtra) != (tc.extra != "") ||
				!strings.Contains(published, "openspec/changes/archive/") || strings.Contains(published, "openspec/changes/"+endToEndChange+"/") {
				t.Fatalf("published archive tree:\n%s", published)
			}

			run := e.archiveRun()
			if run.Status != store.StatusSucceeded || run.PRURL != endToEndArchiveURL {
				t.Fatalf("archive run status %s, PR %q", run.Status, run.PRURL)
			}
			want := tc.want
			want.MilestoneNumber, want.BaseSHA, want.ArchiveSHA = 2, e.base, head
			if run.ArchiveComparison == nil || !reflect.DeepEqual(*run.ArchiveComparison, want) {
				t.Fatalf("comparison = %+v, want %+v", run.ArchiveComparison, want)
			}
		})
	}
}

func TestArchiveComparisonSkipsReusedArchivePR(t *testing.T) {
	e := newArchiveEndToEnd(t, true)
	if got := e.reconcile(); !got.Changed || got.Failed {
		t.Fatalf("Reconcile = %+v, want the milestone closed", got)
	}
	if !reflect.DeepEqual(e.closed, []int{2}) {
		t.Fatalf("closed milestones = %v, want [2]", e.closed)
	}
	if runs, creates := e.coderRuns(), e.githubCalls("pr create "); runs != 0 || creates != 0 {
		t.Fatalf("coder runs = %d, PR creations = %d, want none for a reused archive PR", runs, creates)
	}
	if run := e.archiveRun(); run.ArchiveComparison != nil {
		t.Fatalf("reused archive PR recorded comparison %+v", run.ArchiveComparison)
	}
}

func archiveEndToEndGitHub(c testcmd.Command) int {
	state := os.Getenv("ARCHIVE_E2E_STATE")
	testcmd.Append(filepath.Join(state, "gh-calls"), strings.ReplaceAll(strings.Join(c.Args, " "), "\n", " ")+"\n")
	switch c.Arg(0) + " " + c.Arg(1) {
	case "api graphql":
		fmt.Println(`{"data":{"viewer":{"login":"factory"},"repository":{"nameWithOwner":"o/r","visibility":"PRIVATE","viewerPermission":"ADMIN"}}}`)
	case "pr create":
		fmt.Println(endToEndArchiveURL)
	case "pr view":
		branch := github.ArchiveBranchName(2)
		head, err := exec.Command("git", "--git-dir", os.Getenv("ARCHIVE_E2E_REMOTE"), "rev-parse", "refs/heads/"+branch).Output()
		testcmd.Must(err)
		prState := "OPEN"
		if testcmd.Exists(filepath.Join(state, "merged")) {
			prState = "MERGED"
		}
		fmt.Println(renderResponse("archive-e2e-snapshot.json", map[string]any{
			"URL": endToEndArchiveURL, "State": prState, "Branch": branch, "Head": strings.TrimSpace(string(head)),
		}))
	case "label list":
		fmt.Println("[]")
	case "label create", "pr edit":
	default:
		return 1
	}
	return 0
}

func archiveEndToEndTransport(c testcmd.Command) int {
	for _, verb := range []string{"upload-pack", "receive-pack"} {
		if strings.HasPrefix(c.Arg(1), "git-"+verb+" ") {
			return testcmd.Run("git", verb, os.Getenv("ARCHIVE_E2E_REMOTE"))
		}
	}
	return 2
}

func archiveEndToEndCoder(c testcmd.Command) int {
	prompt := c.Input()
	testcmd.Append(c.File("runs"), "run\n")
	var date string
	var changes []string
	for _, line := range strings.Split(prompt, "\n") {
		if value, ok := strings.CutPrefix(line, "**Date:** "); ok {
			date = strings.TrimSpace(value)
		}
		if value, ok := strings.CutPrefix(line, "- `openspec/changes/"); ok {
			changes = append(changes, strings.TrimSuffix(value, "/`"))
		}
	}
	var files []string
	for _, name := range changes {
		source := "openspec/changes/" + name
		var sources []string
		testcmd.Must(filepath.WalkDir(filepath.FromSlash(source), func(path string, entry fs.DirEntry, err error) error {
			if err == nil && !entry.IsDir() {
				sources = append(sources, filepath.ToSlash(path))
			}
			return err
		}))
		for _, path := range sources {
			target := "openspec/changes/archive/" + date + "-" + name + strings.TrimPrefix(path, source)
			data, err := os.ReadFile(filepath.FromSlash(path))
			testcmd.Must(err)
			testcmd.Must(os.MkdirAll(filepath.Dir(filepath.FromSlash(target)), 0o750))
			testcmd.Write(filepath.FromSlash(target), string(data))
			testcmd.Must(os.Remove(filepath.FromSlash(path)))
			files = append(files, path, target)
		}
	}
	if extra := os.Getenv("ARCHIVE_E2E_EXTRA"); extra != "" {
		testcmd.Write(extra, "unplanned\n")
		files = append(files, extra)
	}
	out, err := json.Marshal(map[string]any{
		"type": "result", "subtype": "success",
		"structured_output": map[string]any{
			"status": "success", "prUrl": nil, "branch": github.ArchiveBranchName(2), "summary": "archived", "files": files,
		},
	})
	testcmd.Must(err)
	fmt.Println(string(out))
	return 0
}
