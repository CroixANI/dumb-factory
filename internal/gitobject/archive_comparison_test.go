package gitobject

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"dumb-factory/internal/git/gittest"
	"dumb-factory/internal/openspec"
)

const archivedTasksPath = "openspec/changes/archive/2026-12-29-demo/tasks.md"

func archivePlan(t *testing.T, r repository, base string, changes ...string) openspec.Plan {
	t.Helper()
	result := openspec.PlanArchive(collect(t, r, base, changes...))
	plan, planned := result.Plan()
	if !planned {
		t.Fatalf("outcome %q, diagnostics %v", result.Outcome(), result.Diagnostics())
	}
	return plan
}

func (r repository) stage(path, content string) {
	r.t.Helper()
	gittest.WriteFile(r.t, r.dir, path, content)
	r.git(nil, "add", "--", path)
}

func (r repository) unstage(path string) {
	r.t.Helper()
	r.git(nil, "rm", "-q", "-r", "-f", "--", path)
}

func (r repository) archiveCommit(base string, plan openspec.Plan, mutate func(repository)) string {
	r.t.Helper()
	r.git(nil, "checkout", "-q", "-f", "--detach", base)
	for _, edit := range plan.Edits() {
		if edit.After == nil {
			if err := os.Remove(filepath.Join(r.dir, filepath.FromSlash(edit.Path))); err != nil {
				r.t.Fatal(err)
			}
			continue
		}
		gittest.WriteFile(r.t, r.dir, edit.Path, string(edit.After.Bytes))
	}
	r.git(nil, "add", "-A")
	if mutate != nil {
		mutate(r)
	}
	r.git(nil, "commit", "-q", "--allow-empty", "-m", "archive")
	return r.git(nil, "rev-parse", "HEAD")
}

func compare(t *testing.T, r repository, base, commit string, plan openspec.Plan) ArchiveComparison {
	t.Helper()
	comparison, err := CompareArchivePlan(context.Background(), r.dir, ArchiveComparisonRequest{Base: base, Commit: commit, Plan: plan})
	if err != nil {
		t.Fatal(err)
	}
	return comparison
}

func TestCompareArchivePlanMatchesTheAppliedPlan(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			r := newRepository(t, format)
			base := writeArchiveFixture(t, r)
			plan := archivePlan(t, r, base, "demo")
			if len(plan.Edits()) == 0 {
				t.Fatal("fixture plan has no edits")
			}
			commit := r.archiveCommit(base, plan, nil)
			if got := compare(t, r, base, commit, plan); got != (ArchiveComparison{}) || !got.Match() {
				t.Fatalf("comparison %+v, want an exact match", got)
			}
		})
	}
}

func TestCompareArchivePlanTreatsNoWorkAsAnEmptyEditList(t *testing.T) {
	r := newRepository(t, "sha1")
	base := writeArchiveFixture(t, r)
	result := openspec.PlanArchive(collect(t, r, base))
	plan, planned := result.Plan()
	if result.Outcome() != openspec.OutcomeNoWork || !planned {
		t.Fatalf("outcome %q, diagnostics %v", result.Outcome(), result.Diagnostics())
	}
	empty := r.archiveCommit(base, plan, nil)
	if got := compare(t, r, base, empty, plan); !got.Match() {
		t.Fatalf("empty commit comparison %+v", got)
	}
	edited := r.archiveCommit(base, plan, func(r repository) { r.stage("README.md", "changed\n") })
	if got, want := compare(t, r, base, edited, plan), (ArchiveComparison{Differences: 1, Unexpected: 1}); got != want || got.Match() {
		t.Fatalf("edited commit comparison %+v, want %+v", got, want)
	}
}

func TestCompareArchivePlanClassifiesDifferences(t *testing.T) {
	r := newRepository(t, "sha1")
	base := writeArchiveFixture(t, r)
	plan := archivePlan(t, r, base, "demo")
	archivedTasks := "# Tasks\n\n- [x] 1.1 Done\n"
	for _, tc := range []struct {
		name   string
		mutate func(repository)
		want   ArchiveComparison
	}{
		{
			name:   "missing archived copy",
			mutate: func(r repository) { r.unstage(archivedTasksPath) },
			want:   ArchiveComparison{Differences: 1, Missing: 1},
		},
		{
			name:   "kept source",
			mutate: func(r repository) { r.stage("openspec/changes/demo/tasks.md", archivedTasks) },
			want:   ArchiveComparison{Differences: 1, Missing: 1},
		},
		{
			name:   "deleted main spec",
			mutate: func(r repository) { r.unstage("openspec/specs/demo/spec.md") },
			want:   ArchiveComparison{Differences: 1, Missing: 1},
		},
		{
			name:   "additional archive file",
			mutate: func(r repository) { r.stage("openspec/changes/archive/2026-12-29-demo/notes.md", "notes\n") },
			want:   ArchiveComparison{Differences: 1, Unexpected: 1},
		},
		{
			name:   "rewritten source",
			mutate: func(r repository) { r.stage("openspec/changes/demo/tasks.md", "# Rewritten\n") },
			want:   ArchiveComparison{Differences: 1, Unexpected: 1},
		},
		{
			name:   "content",
			mutate: func(r repository) { r.stage(archivedTasksPath, "# Tasks\n\n- [ ] 1.1 Changed\n") },
			want:   ArchiveComparison{Differences: 1, Content: 1},
		},
		{
			name:   "mode",
			mutate: func(r repository) { r.git(nil, "update-index", "--chmod=+x", "--", archivedTasksPath) },
			want:   ArchiveComparison{Differences: 1, Mode: 1},
		},
		{
			name: "content and mode",
			mutate: func(r repository) {
				r.stage(archivedTasksPath, "# Tasks\n")
				r.git(nil, "update-index", "--chmod=+x", "--", archivedTasksPath)
			},
			want: ArchiveComparison{Differences: 1, Content: 1, Mode: 1},
		},
		{
			name: "symlink with the same bytes",
			mutate: func(r repository) {
				r.git(nil, "update-index", "--cacheinfo", "120000,"+r.blob(archivedTasks)+","+archivedTasksPath)
			},
			want: ArchiveComparison{Differences: 1, Mode: 1},
		},
		{
			name: "gitlink",
			mutate: func(r repository) {
				r.git(nil, "update-index", "--cacheinfo", "160000,"+base+","+archivedTasksPath)
			},
			want: ArchiveComparison{Differences: 1, Content: 1, Mode: 1},
		},
		{
			name: "edits outside OpenSpec",
			mutate: func(r repository) {
				r.stage("README.md", "changed\n")
				r.stage("docs/guide/new.md", "new\n")
			},
			want: ArchiveComparison{Differences: 2, Unexpected: 2},
		},
		{
			name: "file replaced by a directory",
			mutate: func(r repository) {
				r.unstage("openspec/specs/demo/spec.md")
				r.stage("openspec/specs/demo/spec.md/nested.md", "nested\n")
			},
			want: ArchiveComparison{Differences: 2, Missing: 1, Unexpected: 1},
		},
		{
			name: "directory replaced by a file",
			mutate: func(r repository) {
				r.unstage("openspec/changes/archive/2026-12-29-demo")
				r.stage("openspec/changes/archive/2026-12-29-demo", "flat\n")
			},
			want: ArchiveComparison{Differences: 4, Missing: 3, Unexpected: 1},
		},
		{
			name: "several kinds",
			mutate: func(r repository) {
				r.unstage(archivedTasksPath)
				r.stage("openspec/specs/demo/spec.md", "# Spec\n")
				r.stage("LICENSE", "license\n")
			},
			want: ArchiveComparison{Differences: 3, Missing: 1, Unexpected: 1, Content: 1},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := repository{t: t, dir: r.dir}
			commit := r.archiveCommit(base, plan, tc.mutate)
			if got := compare(t, r, base, commit, plan); got != tc.want || got.Match() {
				t.Fatalf("comparison %+v, want %+v", got, tc.want)
			}
			expectGitDiff(t, r, base, commit)
		})
	}
}

func expectGitDiff(t *testing.T, r repository, base, commit string) {
	t.Helper()
	comparer := &archiveComparer{maxChanges: openspec.PlannerWorkLimits().SnapshotRecords}
	err := Read(context.Background(), r.dir, readerLimits(openspec.PlannerWorkLimits()), func(objects *Objects) error {
		comparer.objects = objects
		return comparer.diffCommit(base, commit)
	})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, change := range comparer.changes {
		got = append(got, change.path)
	}
	slices.Sort(got)
	want := strings.Split(strings.TrimSuffix(r.git(nil, "diff-tree", "-r", "-z", "--no-renames", "--name-only", base, commit), "\x00"), "\x00")
	slices.Sort(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("changed paths %q, git diff-tree %q", got, want)
	}
}

func TestCompareArchivePlanCountsUnsafeNamesAsUnexpected(t *testing.T) {
	r := newRepository(t, "sha1")
	file := rawEntry{"100644", "a.md", r.blob("a\n")}
	base := r.commit(r.tree(file))
	plan := openspec.NewPlan(base, archiveDate, nil, nil)
	for _, name := range []string{"x/y", ".", ".."} {
		t.Run(name, func(t *testing.T) {
			commit := r.commit(r.tree(file, rawEntry{"100644", name, r.blob("b\n")}), base)
			if got, want := compare(t, r, base, commit, plan), (ArchiveComparison{Differences: 1, Unexpected: 1}); got != want {
				t.Fatalf("comparison %+v, want %+v", got, want)
			}
		})
	}
}

func TestCompareArchivePlanRequiresTheVerifiedParent(t *testing.T) {
	r := newRepository(t, "sha1")
	base := writeArchiveFixture(t, r)
	plan := archivePlan(t, r, base, "demo")
	commit := r.archiveCommit(base, plan, nil)
	tree := r.git(nil, "rev-parse", commit+"^{tree}")
	other := r.commit(tree)
	for _, tc := range []struct {
		name   string
		commit string
	}{
		{"root commit", r.commit(tree)},
		{"other parent", r.commit(tree, other)},
		{"merge with the base first", r.commit(tree, base, other)},
		{"merge with the base second", r.commit(tree, other, base)},
		{"grandchild", r.commit(tree, commit)},
		{"the base itself", base},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := CompareArchivePlan(context.Background(), r.dir, ArchiveComparisonRequest{Base: base, Commit: tc.commit, Plan: plan})
			if !errors.Is(err, ErrParentMismatch) {
				t.Fatalf("error %v, want %v", err, ErrParentMismatch)
			}
		})
	}
}

func TestCompareArchivePlanRejectsUnboundInput(t *testing.T) {
	r := newRepository(t, "sha1")
	base := writeArchiveFixture(t, r)
	plan := archivePlan(t, r, base, "demo")
	commit := r.archiveCommit(base, plan, nil)
	edit := plan.Edits()[0]
	for _, tc := range []struct {
		name         string
		base, commit string
		plan         openspec.Plan
		want         error
	}{
		{"plan from another revision", commit, r.commit(r.git(nil, "rev-parse", commit+"^{tree}"), commit), plan, ErrPlanIdentity},
		{"duplicate planned path", base, commit, openspec.NewPlan(base, archiveDate, []openspec.Edit{edit, edit}, nil), ErrPlanIdentity},
		{"abbreviated base", base[:12], commit, openspec.NewPlan(base[:12], archiveDate, nil, nil), ErrReadFailed},
		{"branch name", base, "HEAD", plan, ErrReadFailed},
		{"missing commit", base, r.missingID(), plan, ErrUnavailable},
		{"blob as commit", base, r.blob("not a commit\n"), plan, ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := CompareArchivePlan(context.Background(), r.dir, ArchiveComparisonRequest{Base: tc.base, Commit: tc.commit, Plan: tc.plan})
			if !errors.Is(err, tc.want) {
				t.Fatalf("error %v, want %v", err, tc.want)
			}
		})
	}
}

func TestCompareArchivePlanReportsUnreadableTrees(t *testing.T) {
	r := newRepository(t, "sha1")
	file := rawEntry{"100644", "a.md", r.blob("a\n")}
	base := r.commit(r.tree(file))
	plan := openspec.NewPlan(base, archiveDate, nil, nil)
	for name, head := range map[string]string{
		"missing subtree":   r.tree(file, rawEntry{"40000", "sub", r.missingID()}),
		"duplicate entries": r.tree(file, file),
	} {
		t.Run(name, func(t *testing.T) {
			commit := r.commit(head, base)
			_, err := CompareArchivePlan(context.Background(), r.dir, ArchiveComparisonRequest{Base: base, Commit: commit, Plan: plan})
			if !errors.Is(err, ErrUnavailable) {
				t.Fatalf("error %v, want %v", err, ErrUnavailable)
			}
		})
	}
}

func TestCompareArchivePlanBoundsWork(t *testing.T) {
	r := newRepository(t, "sha1")
	base := r.commit(r.tree(rawEntry{"100644", "a.md", r.blob("aaaa")}))
	commit := r.commit(r.tree(rawEntry{"100644", "a.md", r.blob("bbbb")}, rawEntry{"100644", "b.md", r.blob("cccc")}), base)
	plan := openspec.NewPlan(base, archiveDate, []openspec.Edit{
		{Path: "a.md", Before: &openspec.Content{Mode: openspec.ModeRegular, Bytes: []byte("aaaa")}, After: &openspec.Content{Mode: openspec.ModeRegular, Bytes: []byte("bbbb")}},
		{Path: "b.md", After: &openspec.Content{Mode: openspec.ModeRegular, Bytes: []byte("cccc")}},
	}, nil)
	request := ArchiveComparisonRequest{Base: base, Commit: commit, Plan: plan}
	exact := openspec.WorkLimits{EditPaths: 2, SnapshotRecords: 2, DirectoryEntries: 2, FileBytes: 4, SnapshotBytes: 8}
	if got, err := compareArchivePlan(context.Background(), r.dir, request, exact); err != nil || !got.Match() {
		t.Fatalf("comparison at the limits %+v: %v", got, err)
	}
	for _, tc := range []struct {
		name   string
		mutate func(*openspec.WorkLimits)
	}{
		{"planned edits", func(limits *openspec.WorkLimits) { limits.EditPaths-- }},
		{"changed paths", func(limits *openspec.WorkLimits) { limits.SnapshotRecords-- }},
		{"tree entries", func(limits *openspec.WorkLimits) { limits.DirectoryEntries-- }},
		{"blob bytes", func(limits *openspec.WorkLimits) { limits.FileBytes-- }},
		{"total blob bytes", func(limits *openspec.WorkLimits) { limits.SnapshotBytes-- }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			limits := exact
			tc.mutate(&limits)
			if _, err := compareArchivePlan(context.Background(), r.dir, request, limits); !errors.Is(err, ErrLimit) {
				t.Fatalf("error %v, want %v", err, ErrLimit)
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := CompareArchivePlan(ctx, r.dir, request); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled comparison: %v", err)
	}
}
