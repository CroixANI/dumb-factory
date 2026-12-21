package delivery

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/runner/acp"
	"dumb-factory/internal/store"
)

func acpFixture(t *testing.T, dir string) reviewAssignment {
	t.Helper()
	reviewGit(t, dir, "branch", "-m", "work/review")
	reviewGit(t, dir, "remote", "add", "origin", "https://github.com/o/r.git")
	head, err := git.NewChecker(nil).ResolveCommit(context.Background(), dir, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	return reviewAssignment{workDir: dir, issue: &github.Issue{Number: 266, Body: "Review sample.txt"}, prURL: "https://github.com/o/r/pull/42", branch: "work/review", head: head, round: 2, maxRounds: 3}
}

func TestACPPreparesPinnedLargeChange(t *testing.T) {
	dir := generateHeadlessFixture(t, 1280<<10)
	reviewGit(t, dir, "rm", "private.md")
	reviewGit(t, dir, "commit", "-qm", "remove obsolete file")
	a := acpFixture(t, dir)
	// Advance main independently. Its new tip has the head's tree, so
	// comparing the two tips instead of the merge base would find no change.
	base, err := hostcmd.Git(context.Background(), dir, "commit-tree", "HEAD^{tree}", "-p", reviewBaseRef, "-m", "independent base")
	if err != nil {
		t.Fatal(err)
	}
	reviewGit(t, dir, "update-ref", reviewBaseRef, base)
	const spec = "openspec/changes/example/design.md"
	a.issue.Body = "openspec/config.yaml " + spec + " " + spec + "\n" + strings.Repeat("extra context\n", 10000) + "### Acceptance Criteria\n#### Criteria group\nCheck exclusive end\n### Verification\n"
	prepared, err := a.prepare(context.Background(), runner.ProviderAntigravity, "acp")
	if err != nil {
		t.Fatal(err)
	}
	i := prepared.inventory
	for _, s := range []string{"Check exclusive end", "submit_review", "#266", "#42", "2/3", a.branch, i.base, i.mergeBase, i.head} {
		if !strings.Contains(prepared.prompt, s) {
			t.Errorf("assignment missing %q", s)
		}
	}
	if len(prepared.prompt) > maxACPAssignment || strings.Contains(prepared.prompt, baselineTail) || strings.Contains(prepared.prompt, "extra context") {
		t.Fatal("unexpected assignment content")
	}
	// Every file including the tail defect and both sides of the cross-file
	// defect has its own obligation, independent of the size of values.csv.
	for name, kind := range map[string]string{"values.csv": "A", "load.go": "A", "interval.go": "A", "window.go": "A", "sample.txt": "M", "private.md": "D"} {
		if got := i.required[acp.Read{From: i.mergeBase, To: i.head, Path: name}]; got != kind {
			t.Fatalf("%s status %q", name, got)
		}
	}
	for _, name := range []string{"AGENTS.md", "openspec/config.yaml", spec} {
		if count := strings.Count(prepared.prompt, name); count != 1 {
			t.Errorf("document %q listed %d times", name, count)
		}
		if i.required[acp.Read{To: i.head, Path: name}] != "blob" {
			t.Fatalf("missing required document %q", name)
		}
	}
	ctx := context.Background()
	rules := acp.Read{To: i.head, Path: "AGENTS.md"}
	if !i.MatchesOutput(ctx, rules, "project rules\n") || i.MatchesOutput(ctx, rules, "project rules") {
		t.Fatal("document coverage must preserve exact bytes")
	}
	deletion := acp.Read{From: i.mergeBase, To: i.head, Path: "private.md"}
	patch, err := acpGitOutput(ctx, dir, "diff", "--no-color", i.mergeBase, i.head, "--", deletion.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !i.MatchesOutput(ctx, deletion, patch) || i.MatchesOutput(ctx, deletion, strings.TrimSuffix(patch, "\n")) ||
		i.MatchesOutput(ctx, acp.Read{To: i.head, Path: deletion.Path}, patch) {
		t.Fatal("deleted lines require a complete diff of the pinned revisions")
	}
	scope := store.AttemptScope{Base: i.base, Head: i.head, Repository: "o/r", Issue: a.issue.Number, Round: a.round}
	turn := acp.Attempt{Dir: dir, Head: i.head, MergeBase: i.mergeBase}
	if reads := i.RequiredReads(); len(reads) != len(i.required) {
		t.Fatal("missing obligations")
	}
	if err := i.Verify(context.Background(), scope, turn); err != nil {
		t.Fatal(err)
	}
	reviewGit(t, dir, "update-ref", reviewBaseRef, i.head)
	if err := i.Verify(context.Background(), scope, turn); err == nil {
		t.Fatal("stale base accepted")
	}
	reviewGit(t, dir, "update-ref", reviewBaseRef, i.base)
	reviewCommit(t, dir, "new head")
	if err := i.Verify(context.Background(), scope, turn); err == nil {
		t.Fatal("stale head accepted")
	}
}

func TestACPRejectsUnverifiableAssignment(t *testing.T) {
	for _, tc := range []string{"missing document", "symlink document", "unsafe change", "dirty checkout", "stale head", "oversized requirements", "wrong PR repo"} {
		t.Run(tc, func(t *testing.T) {
			dir := t.TempDir()
			reviewFixture(t, dir)
			if tc == "unsafe change" {
				reviewGit(t, dir, "mv", "sample.txt", ".env.example")
				reviewGit(t, dir, "commit", "-qm", "unsafe change")
			}
			if tc == "symlink document" {
				// Pin a symlink already present at the merge base so only document
				// validation, not changed-file validation, encounters the link.
				reviewGit(t, dir, "config", "core.symlinks", "false")
				blob, err := hostcmd.Git(context.Background(), dir, "rev-parse", "HEAD:AGENTS.md")
				if err != nil {
					t.Fatal(err)
				}
				reviewGit(t, dir, "update-index", "--cacheinfo", "120000,"+blob+",AGENTS.md")
				reviewGit(t, dir, "commit", "-qm", "symlink rules")
				reviewGit(t, dir, "update-ref", reviewBaseRef, "HEAD")
				reviewCommit(t, dir, "next")
			}
			a := acpFixture(t, dir)
			switch tc {
			case "missing document":
				a.issue.Body = "openspec/changes/missing/design.md"
			case "dirty checkout":
				if err := os.WriteFile(filepath.Join(dir, "sample.txt"), []byte("dirty"), 0600); err != nil {
					t.Fatal(err)
				}
			case "stale head":
				reviewCommit(t, dir, "new head")
			case "oversized requirements":
				a.issue.Body = strings.Repeat("x", maxACPAssignment)
			case "wrong PR repo":
				a.prURL = "https://github.com/other/r/pull/42"
			}
			result, err := a.prepare(context.Background(), runner.ProviderAntigravity, "acp")
			if err == nil || result.inventory != nil || result.prompt != "" {
				t.Fatal("unverifiable assignment accepted")
			}
		})
	}
}

func TestACPRejectsUnsafeDocument(t *testing.T) {
	dir := t.TempDir()
	reviewFixture(t, dir)
	const name = "openspec/test.key"
	reviewGit(t, dir, "mv", "private.md", name)
	reviewGit(t, dir, "commit", "-qm", "test document")
	i := acpInventory{head: "HEAD", required: make(map[acp.Read]string)}
	if err := i.documents(context.Background(), dir, []string{"AGENTS.md", name}); err == nil || len(i.required) != 0 {
		t.Fatal("unsafe document list must be rejected before collecting any records")
	}
}

func TestACPCriteriaFencedHeadings(t *testing.T) {
	for _, marker := range []string{"````", "~~~~"} {
		body := marker + "\n### Acceptance Criteria\n" + marker + "\n### Acceptance Criteria\n"
		want := "  " + marker + "sh\n" + marker[:3] + "\n# comment\n  " + marker + "\nCheck the output."
		if got := acpCriteria(body + want + "\n### Verification"); got != want {
			t.Errorf("criteria = %q, want %q", got, want)
		}
	}
}

func TestACPRequiresDirectoryAndValidRound(t *testing.T) {
	for _, tc := range []struct {
		dir              string
		round, maxRounds int
	}{{"", 1, 1}, {".", 0, 1}, {".", 2, 1}} {
		a := reviewAssignment{workDir: tc.dir, round: tc.round, maxRounds: tc.maxRounds,
			issue: &github.Issue{Number: 266}, prURL: "https://github.com/o/r/pull/42", branch: "topic", head: strings.Repeat("a", 40)}
		if _, err := a.prepareACP(context.Background()); err == nil || err.Error() != "missing ACP review identity" {
			t.Errorf("directory %q round %d/%d: expected identity error, got %v", tc.dir, tc.round, tc.maxRounds, err)
		}
	}
}
