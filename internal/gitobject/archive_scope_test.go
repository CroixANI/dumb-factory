package gitobject

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func checkScope(t *testing.T, r repository, base, commit string, changes ...string) ArchiveScope {
	t.Helper()
	scope, err := CheckArchiveScope(context.Background(), r.dir, ArchiveScopeRequest{Base: base, Commit: commit, Date: archiveDate, Changes: changes})
	if err != nil {
		t.Fatal(err)
	}
	return scope
}

func TestCheckArchiveScopeAllowsTheArchiveMoveAndAffectedSpecs(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			r := newRepository(t, format)
			base := writeArchiveFixture(t, r)
			commit := r.archiveCommit(base, archivePlan(t, r, base, "demo"), nil)
			if scope := checkScope(t, r, base, commit, "demo"); !scope.Allowed() {
				t.Fatalf("scope %+v, want allowed", scope)
			}
		})
	}
}

func TestCheckArchiveScopeAllowsANewCapabilitySpec(t *testing.T) {
	r := newRepository(t, "sha1")
	base := writeArchiveFixture(t, r)
	commit := r.archiveCommit(base, archivePlan(t, r, base, "demo"), func(r repository) {
		r.stage("openspec/specs/demo/spec.md", "# demo Specification\n")
	})
	if scope := checkScope(t, r, base, commit, "demo"); !scope.Allowed() {
		t.Fatalf("scope %+v, want allowed", scope)
	}
}

func TestCheckArchiveScopeReportsOutOfScopeEdits(t *testing.T) {
	r := newRepository(t, "sha1")
	base := writeArchiveFixture(t, r)
	plan := archivePlan(t, r, base, "demo")
	for _, tc := range []struct {
		name   string
		mutate func(repository)
		want   []string
	}{
		{name: "unrelated file", mutate: func(r repository) { r.stage("README.md", "changed\n") }, want: []string{"README.md"}},
		{name: "another change", mutate: func(r repository) { r.stage("openspec/changes/other/proposal.md", "# Edited\n") },
			want: []string{"openspec/changes/other/proposal.md"}},
		{name: "unrelated main spec", mutate: func(r repository) { r.stage("openspec/specs/other/spec.md", "# Edited\n") },
			want: []string{"openspec/specs/other/spec.md"}},
		{name: "deleted affected spec", mutate: func(r repository) { r.unstage("openspec/specs/demo/spec.md") },
			want: []string{"openspec/specs/demo/spec.md"}},
		{name: "extra archived file", mutate: func(r repository) { r.stage("openspec/changes/archive/2026-12-29-demo/notes.md", "notes\n") },
			want: []string{"openspec/changes/archive/2026-12-29-demo/notes.md"}},
		{name: "older archive", mutate: func(r repository) { r.unstage("openspec/changes/archive/2026-01-01-old") },
			want: []string{"openspec/changes/archive/2026-01-01-old/proposal.md"}},
		{name: "wrong dated archive path", mutate: func(r repository) {
			r.git(nil, "mv", "openspec/changes/archive/2026-12-29-demo", "openspec/changes/archive/2026-12-30-demo")
		}, want: []string{
			"openspec/changes/archive/2026-12-30-demo/proposal.md",
			"openspec/changes/archive/2026-12-30-demo/specs/demo/spec.md",
			"openspec/changes/archive/2026-12-30-demo/tasks.md",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			commit := r.archiveCommit(base, plan, tc.mutate)
			scope := checkScope(t, r, base, commit, "demo")
			if scope.Allowed() || !reflect.DeepEqual(scope.Unexpected, tc.want) {
				t.Fatalf("unexpected = %v, want %v", scope.Unexpected, tc.want)
			}
		})
	}
}

func TestCheckArchiveScopeDoesNotAllowUnselectedChanges(t *testing.T) {
	r := newRepository(t, "sha1")
	base := writeArchiveFixture(t, r)
	commit := r.archiveCommit(base, archivePlan(t, r, base, "demo", "other"), nil)
	scope := checkScope(t, r, base, commit, "demo")
	want := []string{"openspec/changes/archive/2026-12-29-other/proposal.md", "openspec/changes/other/proposal.md"}
	if !reflect.DeepEqual(scope.Unexpected, want) {
		t.Fatalf("unexpected = %v, want %v", scope.Unexpected, want)
	}
}

func TestCheckArchiveScopeRejectsUnboundInput(t *testing.T) {
	r := newRepository(t, "sha1")
	base := writeArchiveFixture(t, r)
	commit := r.archiveCommit(base, archivePlan(t, r, base, "demo"), nil)
	grandchild := r.archiveCommit(commit, archivePlan(t, r, base), func(r repository) { r.stage("README.md", "next\n") })
	for _, tc := range []struct {
		name    string
		request ArchiveScopeRequest
		want    error
	}{
		{"absent change", ArchiveScopeRequest{Base: base, Commit: commit, Date: archiveDate, Changes: []string{"missing"}}, ErrScopeInput},
		{"no changes", ArchiveScopeRequest{Base: base, Commit: commit, Date: archiveDate}, ErrScopeInput},
		{"invalid change name", ArchiveScopeRequest{Base: base, Commit: commit, Date: archiveDate, Changes: []string{"archive"}}, ErrScopeInput},
		{"invalid date", ArchiveScopeRequest{Base: base, Commit: commit, Date: "2026-12-32", Changes: []string{"demo"}}, ErrScopeInput},
		{"abbreviated commit", ArchiveScopeRequest{Base: base, Commit: commit[:12], Date: archiveDate, Changes: []string{"demo"}}, ErrReadFailed},
		{"indirect commit", ArchiveScopeRequest{Base: base, Commit: grandchild, Date: archiveDate, Changes: []string{"demo"}}, ErrParentMismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := CheckArchiveScope(context.Background(), r.dir, tc.request); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}
