package runner

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"dumb-factory/internal/hostcmd"
)

const tasksPath = "openspec/changes/demo/tasks.md"
const unchangedTasksPath = "openspec/changes/stable/tasks.md"

// isolateGit keeps host git commands under test away from the user's global
// and system configuration.
func isolateGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@example.com")
}

// gitT runs git in dir and fails the test on error unless allowFail.
func gitT(t *testing.T, dir string, allowFail bool, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil && !allowFail {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, errb.String())
	}
	return strings.TrimSpace(out.String())
}

func writeFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func commitAll(t *testing.T, dir, msg string) string {
	t.Helper()
	gitT(t, dir, false, "add", "-A")
	gitT(t, dir, false, "commit", "-q", "-m", msg)
	return gitT(t, dir, false, "rev-parse", "HEAD")
}

func tasks(done ...string) string {
	var sb strings.Builder
	sb.WriteString("# Tasks\n\n## 3. Safeguards\n\n")
	for _, id := range []string{"3.5", "3.6"} {
		box := " "
		for _, d := range done {
			if d == id {
				box = "x"
			}
		}
		sb.WriteString("- [" + box + "] " + id + " Task " + id + "\n")
	}
	sb.WriteString("- [ ] 3.7 Still open\n")
	return sb.String()
}

// taskFixture reproduces PRs #68 and #70: a feature branch completes task
// 3.5 while main (after another PR merged) completes the adjacent task 3.6.
type taskFixture struct {
	dir, base, head, main, checklist string
}

func newTaskFixture(t *testing.T) taskFixture {
	t.Helper()
	return newTaskFixtureAt(t, tasksPath)
}

func newTaskFixtureAt(t *testing.T, checklist string) taskFixture {
	t.Helper()
	isolateGit(t)
	dir := t.TempDir()
	gitT(t, dir, false, "init", "-q", "-b", "main")
	writeFile(t, dir, checklist, tasks())
	writeFile(t, dir, unchangedTasksPath, tasks("3.5"))
	writeFile(t, dir, "README.md", "hello\n")
	base := commitAll(t, dir, "base")

	gitT(t, dir, false, "checkout", "-q", "-b", "feat/issue-70-x")
	writeFile(t, dir, checklist, tasks("3.5"))
	writeFile(t, dir, "feature.go", "package demo\n")
	head := commitAll(t, dir, "complete 3.5")

	gitT(t, dir, false, "checkout", "-q", "main")
	writeFile(t, dir, checklist, tasks("3.6"))
	main := commitAll(t, dir, "complete 3.6 (#68)")
	gitT(t, dir, false, "update-ref", originMainRef, main)
	gitT(t, dir, false, "checkout", "-q", "feat/issue-70-x")
	return taskFixture{dir: dir, base: base, head: head, main: main, checklist: checklist}
}

// resolve merges origin/main into the branch the way a coder would and
// commits the given tasks.md content as the resolution.
func (f taskFixture) resolve(t *testing.T, resolved string) string {
	t.Helper()
	gitT(t, f.dir, true, "merge", "--no-ff", "--no-edit", f.main)
	writeFile(t, f.dir, f.checklist, resolved)
	gitT(t, f.dir, false, "add", "-A")
	gitT(t, f.dir, false, "commit", "-q", "--no-edit")
	return gitT(t, f.dir, false, "rev-parse", "HEAD")
}

func TestCheckMergeAdjacentTaskCompletionsConflict(t *testing.T) {
	f := newTaskFixture(t)
	mc, err := CheckMerge(context.Background(), f.dir, "refs/heads/feat/issue-70-x")
	if err != nil {
		t.Fatal(err)
	}
	if !mc.Conflict || mc.BaseSHA != f.main || mc.HeadSHA != f.head {
		t.Fatalf("check = %+v, want conflict of %s into %s", mc, f.head, f.main)
	}
	// The check is non-mutating: index, worktree and refs are unchanged.
	if st := gitT(t, f.dir, false, "status", "--porcelain"); st != "" {
		t.Fatalf("merge check changed the worktree: %q", st)
	}
	if h := gitT(t, f.dir, false, "rev-parse", "HEAD"); h != f.head {
		t.Fatalf("HEAD moved to %s", h)
	}
}

func TestCheckMergeCleanBehindIsNotAConflict(t *testing.T) {
	f := newTaskFixture(t)
	// Point origin/main at a commit that only touches another file.
	gitT(t, f.dir, false, "checkout", "-q", "-b", "other", f.base)
	writeFile(t, f.dir, "README.md", "hello again\n")
	behind := commitAll(t, f.dir, "docs")
	gitT(t, f.dir, false, "update-ref", originMainRef, behind)
	gitT(t, f.dir, false, "checkout", "-q", "feat/issue-70-x")

	mc, err := CheckMerge(context.Background(), f.dir, f.head)
	if err != nil {
		t.Fatal(err)
	}
	if mc.Conflict {
		t.Fatalf("clean branch behind main reported as conflict: %+v", mc)
	}
}

func TestCheckMergeFailureIsNotAConflict(t *testing.T) {
	f := newTaskFixture(t)
	_, err := CheckMerge(context.Background(), f.dir, "refs/heads/does-not-exist")
	if !errors.Is(err, ErrMergeCheck) {
		t.Fatalf("err = %v, want ErrMergeCheck", err)
	}
	gitT(t, f.dir, false, "update-ref", "-d", originMainRef)
	if _, err := CheckMerge(context.Background(), f.dir, f.head); !errors.Is(err, ErrMergeCheck) {
		t.Fatalf("missing origin/main: err = %v, want ErrMergeCheck", err)
	}
}

func TestCheckMergeCanceled(t *testing.T) {
	f := newTaskFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := CheckMerge(ctx, f.dir, f.head); !errors.Is(err, ErrMergeCheck) {
		t.Fatalf("err = %v, want ErrMergeCheck", err)
	}
}

func TestVerifyConflictResolutionPreservesBothCompletions(t *testing.T) {
	f := newTaskFixture(t)
	newHead := f.resolve(t, tasks("3.5", "3.6"))
	if err := VerifyConflictResolution(context.Background(), f.dir, f.head, f.main, newHead); err != nil {
		t.Fatalf("valid resolution rejected: %v", err)
	}
	got := gitT(t, f.dir, false, "show", newHead+":"+tasksPath)
	if !strings.Contains(got, "- [x] 3.5") || !strings.Contains(got, "- [x] 3.6") {
		t.Fatalf("resolution lost a completion:\n%s", got)
	}
}

func TestVerifyConflictResolutionRejectsLostCompletion(t *testing.T) {
	for name, content := range map[string]string{
		"reopen theirs": tasks("3.5"),
		"reopen ours":   tasks("3.6"),
		"remove theirs": strings.ReplaceAll(tasks("3.5", "3.6"), "- [x] 3.6 Task 3.6\n", ""),
		"remove ours":   strings.ReplaceAll(tasks("3.5", "3.6"), "- [x] 3.5 Task 3.5\n", ""),
	} {
		t.Run(name, func(t *testing.T) {
			f := newTaskFixture(t)
			newHead := f.resolve(t, content)
			err := VerifyConflictResolution(context.Background(), f.dir, f.head, f.main, newHead)
			if !errors.Is(err, ErrUnsafeResolution) || !strings.Contains(err.Error(), "task completions lost") {
				t.Fatalf("err = %v, want lost task completion", err)
			}
		})
	}
}

func TestVerifyConflictResolutionRejectsDeletingUnchangedChecklist(t *testing.T) {
	f := newTaskFixture(t)
	gitT(t, f.dir, true, "merge", "--no-ff", "--no-edit", f.main)
	gitT(t, f.dir, false, "rm", "--", unchangedTasksPath)
	writeFile(t, f.dir, tasksPath, tasks("3.5", "3.6"))
	newHead := commitAll(t, f.dir, "resolve and delete checklist")

	err := VerifyConflictResolution(context.Background(), f.dir, f.head, f.main, newHead)
	if !errors.Is(err, ErrUnsafeResolution) || !strings.Contains(err.Error(), unchangedTasksPath) {
		t.Fatalf("err = %v, want lost task completion in %s", err, unchangedTasksPath)
	}
}

func TestVerifyConflictResolutionArchivesChecklist(t *testing.T) {
	const destination = "openspec/changes/archive/2026-12-18-demo/tasks.md"
	const lost = "task completions lost"
	for _, tc := range []struct {
		name, source, target, content                  string
		archivedOnMain, preexisting, activeDirSurvives bool
		secondTarget, wantError                        string
	}{
		{name: "move with an unchecked task", source: tasksPath, target: destination, content: tasks("3.5", "3.6")},
		{name: "date already in name", source: "openspec/changes/2026-12-18-demo/tasks.md", target: destination, content: tasks("3.5", "3.6")},
		{name: "main archived first", source: tasksPath, target: destination, content: tasks("3.5", "3.6"), archivedOnMain: true},
		{name: "drop theirs", source: tasksPath, target: destination, content: tasks("3.5"), wantError: lost},
		{name: "drop ours", source: tasksPath, target: destination, content: tasks("3.6"), wantError: lost},
		{name: "different change", source: tasksPath, target: "openspec/changes/archive/2026-12-18-other/tasks.md", content: tasks("3.5", "3.6"), wantError: lost},
		{name: "existing archive", source: tasksPath, target: destination, content: "# Archived\n" + tasks("3.5", "3.6"), preexisting: true, wantError: lost},
		{
			name: "active directory survives", source: tasksPath, target: destination, content: tasks("3.5", "3.6"),
			activeDirSurvives: true, wantError: lost,
		},
		{
			name: "ambiguous archive", source: tasksPath, target: destination, content: tasks("3.5", "3.6"),
			secondTarget: "openspec/changes/archive/2026-12-17-demo/tasks.md", wantError: "multiple archive destinations",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTaskFixtureAt(t, tc.source)
			if tc.archivedOnMain {
				gitT(t, f.dir, false, "checkout", "-q", "main")
				gitT(t, f.dir, false, "rm", "--", tc.source)
				writeFile(t, f.dir, tc.target, tasks("3.6"))
				f.main = commitAll(t, f.dir, "archive on main")
				gitT(t, f.dir, false, "checkout", "-q", "feat/issue-70-x")
			}
			if tc.preexisting {
				writeFile(t, f.dir, tc.target, tasks("3.5", "3.6"))
				f.head = commitAll(t, f.dir, "add older archive")
			}
			if tc.activeDirSurvives {
				writeFile(t, f.dir, "openspec/changes/demo/proposal.md", "# Proposal\n")
				f.head = commitAll(t, f.dir, "add active proposal")
			}
			gitT(t, f.dir, true, "merge", "--no-ff", "--no-edit", f.main)
			gitT(t, f.dir, false, "rm", "-f", "--ignore-unmatch", "--", tc.source)
			writeFile(t, f.dir, tc.target, tc.content)
			if tc.secondTarget != "" {
				writeFile(t, f.dir, tc.secondTarget, tc.content)
			}
			newHead := commitAll(t, f.dir, "resolve into archive")

			err := VerifyConflictResolution(context.Background(), f.dir, f.head, f.main, newHead)
			if tc.wantError != "" {
				if !errors.Is(err, ErrUnsafeResolution) || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("err = %v, want unsafe resolution mentioning %q", err, tc.wantError)
				}
			} else if err != nil {
				t.Fatalf("valid archive rejected: %v", err)
			}
		})
	}
}

func TestVerifyConflictResolutionRejectsSymlinkChecklist(t *testing.T) {
	f := newTaskFixture(t)
	gitT(t, f.dir, true, "merge", "--no-ff", "--no-edit", f.main)
	writeFile(t, f.dir, tasksPath, "proposal.md")
	target := gitT(t, f.dir, false, "hash-object", "-w", "--", tasksPath)
	// Stage the link directly so the fixture works without filesystem symlinks.
	gitT(t, f.dir, false, "update-index", "--cacheinfo", "120000,"+target+","+tasksPath)
	gitT(t, f.dir, false, "commit", "-q", "--no-edit")
	newHead := gitT(t, f.dir, false, "rev-parse", "HEAD")

	err := VerifyConflictResolution(context.Background(), f.dir, f.head, f.main, newHead)
	if !errors.Is(err, ErrUnsafeResolution) || !strings.Contains(err.Error(), "expected a regular checklist file") {
		t.Fatalf("err = %v, want unsafe resolution for a non-regular checklist", err)
	}
}

func TestVerifyConflictResolutionTaskReadFailure(t *testing.T) {
	f := newTaskFixture(t)
	newHead := f.resolve(t, tasks("3.5", "3.6"))
	readErr := errors.New("unreadable Git object")
	for _, tc := range []struct {
		name, rev, command string
		err                error
	}{
		{"previous head blob", f.head, "show", readErr},
		{"base blob", f.main, "show", readErr},
		{"resolved blob", newHead, "show", readErr},
		{"tree lookup", newHead, "ls-tree", readErr},
		{"command timeout", newHead, "show", errors.Join(hostcmd.ErrTimeout, context.DeadlineExceeded)},
		{"parent cancellation", newHead, "show", context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			run := gitRunner
			t.Cleanup(func() { gitRunner = run })
			gitRunner = func(ctx context.Context, dir string, args ...string) (string, error) {
				show := tc.command == "show" && args[0] == "show" && args[1] == tc.rev+":"+tasksPath
				lookup := tc.command == "ls-tree" && args[0] == "--literal-pathspecs" && args[1] == "ls-tree" &&
					args[len(args)-3] == tc.rev && args[len(args)-1] == tasksPath
				if show || lookup {
					if errors.Is(tc.err, context.Canceled) {
						cancel()
						return "", nil
					}
					return "", tc.err
				}
				return run(ctx, dir, args...)
			}
			err := VerifyConflictResolution(ctx, f.dir, f.head, f.main, newHead)
			if !errors.Is(err, tc.err) {
				t.Fatalf("err = %v, want %v", err, tc.err)
			}
			if errors.Is(err, ErrUnsafeResolution) {
				t.Fatalf("read failure wrapped ErrUnsafeResolution: %v", err)
			}
		})
	}
}

func TestVerifyConflictResolutionRejectsMarkers(t *testing.T) {
	f := newTaskFixture(t)
	newHead := f.resolve(t, "<<<<<<< HEAD\n"+tasks("3.5")+"=======\n"+tasks("3.6")+">>>>>>> main\n")
	err := VerifyConflictResolution(context.Background(), f.dir, f.head, f.main, newHead)
	if !errors.Is(err, ErrUnsafeResolution) || !strings.Contains(err.Error(), "conflict markers") {
		t.Fatalf("err = %v, want conflict markers", err)
	}
}

func TestVerifyConflictResolutionRejectsRewrittenHistory(t *testing.T) {
	f := newTaskFixture(t)
	// A rebase-like rewrite: start from main and re-apply the change, so the
	// previous published head is not an ancestor and only a force push
	// could publish it.
	gitT(t, f.dir, false, "checkout", "-q", "-B", "feat/issue-70-x", f.main)
	writeFile(t, f.dir, tasksPath, tasks("3.5", "3.6"))
	rewritten := commitAll(t, f.dir, "rewritten")
	err := VerifyConflictResolution(context.Background(), f.dir, f.head, f.main, rewritten)
	if !errors.Is(err, ErrUnsafeResolution) || !strings.Contains(err.Error(), "previous head") {
		t.Fatalf("err = %v, want rejected rewrite", err)
	}
}

func TestVerifyConflictResolutionRejectsMissingBaseAndUnchangedHead(t *testing.T) {
	f := newTaskFixture(t)
	if err := VerifyConflictResolution(context.Background(), f.dir, f.head, f.main, f.head); !errors.Is(err, ErrUnsafeResolution) {
		t.Fatalf("unchanged head: err = %v", err)
	}
	writeFile(t, f.dir, "more.go", "package demo\n")
	onlyOurs := commitAll(t, f.dir, "more work without merging main")
	err := VerifyConflictResolution(context.Background(), f.dir, f.head, f.main, onlyOurs)
	if !errors.Is(err, ErrUnsafeResolution) || !strings.Contains(err.Error(), "origin/main") {
		t.Fatalf("err = %v, want missing origin/main", err)
	}
}

func TestConflictMarkerFiles(t *testing.T) {
	diff := "diff --git a/x.go b/x.go\n+++ b/x.go\n+\t\"<<<<<<< not at line start\"\n" +
		"diff --git a/y.md b/y.md\n+++ b/y.md\n+>>>>>>> main\n+=======\n"
	if got := conflictMarkerFiles(diff); len(got) != 1 || got[0] != "y.md" {
		t.Fatalf("files = %v, want [y.md]", got)
	}
}

func snapshotJSON(mergeable, state, mergedAt string, draft, cross bool) string {
	c := "false"
	if cross {
		c = "true"
	}
	d := "false"
	if draft {
		d = "true"
	}
	return `{"number":9,"url":"https://github.com/o/r/pull/9","state":"` + state + `","mergedAt":"` + mergedAt +
		`","isDraft":` + d + `,"isCrossRepository":` + c + `,"baseRefName":"main","headRefName":"feat/issue-7-x",` +
		`"headRefOid":"` + strings.ToUpper(testSHA) + `","headRepository":{"name":"r"},"headRepositoryOwner":{"login":"o"},` +
		`"mergeable":"` + mergeable + `","mergeStateStatus":"DIRTY","labels":[{"name":"agent:claude"}]}`
}

func TestFetchPRSnapshot(t *testing.T) {
	gh := &fakeRunner{respond: func([]string) (string, error) {
		return snapshotJSON("CONFLICTING", "OPEN", "", false, false), nil
	}}
	installFakes(t, gh, nil)
	s, err := FetchPRSnapshot(context.Background(), "o/r", "https://github.com/o/r/pull/9")
	if err != nil {
		t.Fatal(err)
	}
	if !s.Conflicting() || !s.MergeableKnown() || s.IsMerged() || s.IsClosed() || !s.SameRepo ||
		s.HeadSHA != testSHA || !s.HasLabel("AGENT:CLAUDE") || !s.URLVerified || !s.DraftKnown || s.IsDraft || !s.LabelsComplete {
		t.Fatalf("snapshot = %+v", s)
	}
	if !hasArgs(gh.calls[0], "pr", "view", "9", "--repo", "o/r") {
		t.Fatalf("args = %v", gh.calls[0])
	}
	if _, err := FetchPRSnapshot(context.Background(), "o/r", "https://github.com/x/y/pull/9"); err == nil {
		t.Fatal("foreign PR accepted")
	}
}

func TestParsePRSnapshotStates(t *testing.T) {
	cases := []struct {
		name                      string
		raw                       string
		merged, closed, known, cf bool
		same                      bool
	}{
		{"unknown", snapshotJSON("UNKNOWN", "OPEN", "", false, false), false, false, false, false, true},
		{"clean", snapshotJSON("MERGEABLE", "OPEN", "", false, false), false, false, true, false, true},
		{"merged", snapshotJSON("UNKNOWN", "MERGED", "2026-01-01T00:00:00Z", false, false), true, false, false, false, true},
		{"closed", snapshotJSON("CONFLICTING", "CLOSED", "", false, false), false, true, true, true, true},
		{"cross repository", snapshotJSON("CONFLICTING", "OPEN", "", false, true), false, false, true, true, false},
	}
	for _, c := range cases {
		s, err := parsePRSnapshot(c.raw, "o/r", "https://github.com/o/r/pull/9", 9)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if s.IsMerged() != c.merged || s.IsClosed() != c.closed || s.MergeableKnown() != c.known ||
			s.Conflicting() != c.cf || s.SameRepo != c.same {
			t.Errorf("%s: snapshot = %+v", c.name, s)
		}
	}
	if _, err := parsePRSnapshot(`{"number":8,"state":"OPEN"}`, "o/r", "u", 9); err == nil {
		t.Error("mismatched number accepted")
	}
	if _, err := parsePRSnapshot(`{"number":9}`, "o/r", "u", 9); err == nil {
		t.Error("missing state accepted")
	}
	if _, err := parsePRSnapshot(`not json`, "o/r", "u", 9); err == nil {
		t.Error("invalid JSON accepted")
	}
}

func TestParsePRSnapshotKeepsIdleAdmissionEvidence(t *testing.T) {
	const url = "https://github.com/o/r/pull/9"
	full := snapshotJSON("CONFLICTING", "OPEN", "", false, false)
	for _, tc := range []struct {
		name, raw                         string
		urlVerified, draftKnown, complete bool
		milestone                         int
	}{
		{"attached milestone", strings.TrimSuffix(full, "}") + `,"milestone":{"number":5}}`, true, true, true, 5},
		{"Draft missing", strings.Replace(full, `"isDraft":false,`, "", 1), true, false, true, 0},
		{"Draft null", strings.Replace(full, `"isDraft":false`, `"isDraft":null`, 1), true, false, true, 0},
		{"URL missing", strings.Replace(full, `"url":"`+url+`",`, "", 1), false, true, true, 0},
		{"URL mismatch", strings.Replace(full, url, "https://github.com/other/r/pull/9", 1), false, true, true, 0},
		{"labels missing", strings.Replace(full, `,"labels":[{"name":"agent:claude"}]`, "", 1), true, true, false, 0},
		{"labels null", strings.Replace(full, `[{"name":"agent:claude"}]`, "null", 1), true, true, false, 0},
		{"labels empty", strings.Replace(full, `[{"name":"agent:claude"}]`, "[]", 1), true, true, true, 0},
		{"labels at export limit", strings.Replace(full, `{"name":"agent:claude"}`,
			strings.Repeat(`{"name":"other"},`, 99)+`{"name":"agent:claude"}`, 1), true, true, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := parsePRSnapshot(tc.raw, "o/r", url, 9)
			if err != nil {
				t.Fatal(err)
			}
			if s.URL != url || s.URLVerified != tc.urlVerified || s.DraftKnown != tc.draftKnown ||
				s.LabelsComplete != tc.complete || s.MilestoneNumber != tc.milestone {
				t.Errorf("snapshot = %+v", s)
			}
		})
	}
}

func TestDraftPR(t *testing.T) {
	gh := &fakeRunner{}
	installFakes(t, gh, nil)
	if err := DraftPR(context.Background(), "o/r", "https://github.com/o/r/pull/9"); err != nil {
		t.Fatal(err)
	}
	if !hasArgs(gh.calls[0], "pr", "ready", "https://github.com/o/r/pull/9", "--repo", "o/r", "--undo") {
		t.Fatalf("args = %v", gh.calls[0])
	}
	if hasArgs(gh.calls[0], "--force") {
		t.Fatal("unexpected --force")
	}
}
