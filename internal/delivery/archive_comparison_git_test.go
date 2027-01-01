package delivery

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git/gittest"
	"dumb-factory/internal/github"
	"dumb-factory/internal/gitobject"
	"dumb-factory/internal/openspec"
	"dumb-factory/internal/store"
)

func writeComparisonFixture(t *testing.T) (string, string) {
	t.Helper()
	requireProcessTier(t)
	gittest.Isolate(t)
	dir := filepath.Join(t.TempDir(), "repo")
	gittest.Git(t, "", false, "init", "-q", "-b", "main", dir)
	for path, content := range map[string]string{
		"README.md":                         "readme\n",
		"openspec/specs/.keep":              "",
		"openspec/changes/demo/proposal.md": "# Proposal\n",
		"openspec/changes/demo/tasks.md":    "# Tasks\n\n- [x] 1.1 Done\n",
		"openspec/changes/archive/.keep":    "",
	} {
		gittest.WriteFile(t, dir, path, content)
	}
	return dir, gittest.CommitAll(t, dir, "fixture")
}

func planFixture(t *testing.T, dir, base string) openspec.Plan {
	t.Helper()
	snapshot, err := gitobject.CollectArchiveSnapshot(context.Background(), dir,
		gitobject.ArchiveSnapshotRequest{Commit: base, Date: comparisonDate, Changes: []string{"demo"}})
	if err != nil {
		t.Fatal(err)
	}
	result := openspec.PlanArchive(snapshot)
	plan, ok := result.Plan()
	if !ok || len(plan.Edits()) == 0 {
		t.Fatalf("fixture outcome %q, diagnostics %v", result.Outcome(), result.Diagnostics())
	}
	return plan
}

func commitPlan(t *testing.T, dir string, plan openspec.Plan, extra string) string {
	t.Helper()
	for _, edit := range plan.Edits() {
		if edit.After == nil {
			if err := os.Remove(filepath.Join(dir, filepath.FromSlash(edit.Path))); err != nil {
				t.Fatal(err)
			}
			continue
		}
		gittest.WriteFile(t, dir, edit.Path, string(edit.After.Bytes))
	}
	if extra != "" {
		gittest.WriteFile(t, dir, extra, "extra\n")
	}
	return gittest.CommitAll(t, dir, "archive")
}

func TestArchiveComparisonAgainstGitCommits(t *testing.T) {
	for _, tc := range []struct {
		name  string
		extra string
		want  store.ArchiveComparison
	}{
		{name: "exact match", want: store.ArchiveComparison{Outcome: store.ArchiveComparisonMatch}},
		{name: "extra path", extra: "notes/private.txt",
			want: store.ArchiveComparison{Outcome: store.ArchiveComparisonMismatch, Differences: 1, Unexpected: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, base := writeComparisonFixture(t)
			commit := commitPlan(t, dir, planFixture(t, dir, base), tc.extra)
			attempt := archiveAttempt{
				assignment: archiveAssignment{date: comparisonDate, changes: []string{"demo"}},
				baseSHA:    base, committedSHA: commit,
			}
			env := startTeleEnv(t, 1, nil)
			tr := env.tele.BeginArchive(completeMilestone(), []string{"demo"})
			a := &archiveRunner{cfg: &config.Config{Repo: "o/r", AutoArchiveOpenSpec: true, CompareArchivePlans: true}, repoRoot: dir}
			a.observeArchivePlan(tr.Context(context.Background()), discardLogger(), comparisonTarget{milestone: 2}, attempt, commit)
			tr.Finish(PRMerged, nil)

			runs := env.runs()
			if len(runs) != 1 || runs[0].ArchiveComparison == nil {
				t.Fatalf("runs = %+v, want one comparison", runs)
			}
			want := tc.want
			want.MilestoneNumber, want.BaseSHA, want.ArchiveSHA = 2, base, commit
			if got := *runs[0].ArchiveComparison; !reflect.DeepEqual(got, want) {
				t.Fatalf("comparison = %+v, want %+v", got, want)
			}
		})
	}
}

func TestArchivePublicationIgnoresComparisonOutcome(t *testing.T) {
	for _, cell := range []matrixCell{{archive: true}, {archive: true, supplied: true, conflict: true}} {
		for _, variant := range []string{"disabled", "git", "panic"} {
			t.Run(cell.name()+"/"+variant, func(t *testing.T) {
				e := newMatrixEnv(t, cell, "resolve", false)
				e.cfg.AutoArchiveOpenSpec, e.cfg.CompareArchivePlans = true, variant != "disabled"
				original := e.headLocal()
				attempt := archiveAttempt{
					assignment: archiveAssignment{date: comparisonDate, changes: []string{"demo"}},
					baseSHA:    gitFixture(t, e.dir, "rev-parse", "HEAD^"), committedSHA: original,
				}
				var comparer *archivePlanComparer
				if variant == "panic" {
					comparer = &archivePlanComparer{
						collect: func(context.Context, string, gitobject.ArchiveSnapshotRequest) (openspec.Snapshot, error) {
							panic("comparison failure")
						},
					}
				}
				env := startTeleEnv(t, 1, nil)
				tr := env.tele.BeginArchive(github.MilestoneInfo{Number: matrixMilestone, Title: "release/1.0.0"}, []string{"demo"})
				pr, watched, err := e.publishArchiveWith(tr.Context(context.Background()), comparer, attempt)
				tr.Finish(PRMerged, err)
				if err != nil {
					t.Fatalf("publishArchive: %v", err)
				}
				if pr.URL != testPRURL || pr.Number != 9 || pr.MilestoneNumber != matrixMilestone ||
					pr.PublishedByHost != !cell.supplied || watched != testPRURL {
					t.Fatalf("archive PR = %+v watched %q", pr, watched)
				}
				if pr.HeadSHA != e.headLocal() || e.headRemote() != pr.HeadSHA || cell.conflict == (pr.HeadSHA == original) {
					t.Fatalf("published head %s, local %s, remote %s, original %s", pr.HeadSHA, e.headLocal(), e.headRemote(), original)
				}
				if got := len(strings.Fields(e.read(e.pushes))); got != 1 {
					t.Fatalf("pushes = %q, want one", e.read(e.pushes))
				}

				runs := env.runs()
				if len(runs) != 1 {
					t.Fatalf("recorded %d runs, want 1", len(runs))
				}
				got := runs[0].ArchiveComparison
				switch variant {
				case "disabled":
					if got != nil {
						t.Fatalf("disabled comparison recorded %+v", got)
					}
				case "panic":
					if got == nil || got.Outcome != store.ArchiveComparisonUnavailable || !reflect.DeepEqual(got.Reasons, []string{comparisonPanic}) {
						t.Fatalf("comparison = %+v, want unavailable after a panic", got)
					}
				case "git":
					if got == nil || got.BaseSHA != attempt.baseSHA || got.ArchiveSHA != original || got.MilestoneNumber != matrixMilestone {
						t.Fatalf("comparison = %+v, want one bound to the verified commit", got)
					}
				}
			})
		}
	}
}
