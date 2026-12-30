package delivery

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/testcmd"
)

const ignoredDependency = "node_modules/left-pad/index.js"

func declareRepositoryCommands(f *resumeStepFixture) string {
	f.t.Helper()
	if gitFixture(f.t, f.clone, "remote", "get-url", "origin") != resumeFixtureURL {
		useResumePushTransport(f.t, f)
	}
	log := filepath.Join(f.t.TempDir(), "setup")
	f.t.Setenv("SETUP_LOG", log)
	npm := testcmd.Install(f.t, filepath.Join(f.t.TempDir(), "npm"), "setup-command", "npm", "ignored")
	f.step.Config.Repository = &config.RepositoryConfig{
		SetupCommands: [][]string{{npm, "ci"}},
		Checks:        []config.Check{{Name: "test", Run: []string{"npm", "test"}}},
	}
	New(Options{Config: f.step.Config, Worktrees: f.wm, Logger: discardLogger()})
	return log
}

func ignoreDependencies(f *resumeStepFixture) {
	writeFixture(f.t, f.clone, ".git/info/exclude", "node_modules/\n")
}

func leaveDependency(t *testing.T, dir string) {
	t.Helper()
	writeFixture(t, dir, ignoredDependency, "module.exports = 1\n")
}

type unrelatedWork struct {
	name string
	file string
	make func(t *testing.T, dir string)
}

var unrelatedWorks = []unrelatedWork{
	{"modified", "feature.txt", func(t *testing.T, dir string) { writeFixture(t, dir, "feature.txt", "changed\n") }},
	{"staged", "feature.txt", func(t *testing.T, dir string) {
		writeFixture(t, dir, "feature.txt", "staged\n")
		gitFixture(t, dir, "add", "feature.txt")
	}},
	{"untracked", "notes.txt", func(t *testing.T, dir string) { writeFixture(t, dir, "notes.txt", "draft\n") }},
}

func (f *resumeStepFixture) leaveDuring(action ResumeAction, leave func(dir string)) {
	if action == ResumeActionFix {
		f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
			commitFix(f.t, dir, "fix.txt")
			leave(dir)
			return fixSuccess()
		})
		return
	}
	f.in.Decision = f.reviewDecision(f.head)
	f.reviewer.results = []*runner.ReviewResult{approve()}
	f.reviewer.onCall = func() { leave(f.wtPath()) }
}

func TestResumeStepAcceptsIgnoredDependenciesWithDeclaredCommands(t *testing.T) {
	for _, action := range []ResumeAction{ResumeActionFix, ResumeActionReview} {
		t.Run(string(action), func(t *testing.T) {
			f := newResumeStepFixture(t)
			declareRepositoryCommands(f)
			ignoreDependencies(f)
			f.leaveDuring(action, func(dir string) { leaveDependency(t, dir) })
			res := f.run(context.Background())
			wantOutcome(t, res, ResumeStepDone, "")
			if res.Retained != nil || len(f.cp.done) != 1 {
				t.Fatalf("retained=%v done=%d", res.Retained, len(f.cp.done))
			}
			if action == ResumeActionFix && res.FixSHA == "" {
				t.Fatal("no fix commit was reported")
			}
			f.assertGone(f.wtPath())
		})
	}
}

func TestResumeStepRetainsIgnoredDependenciesWithoutDeclaredCommands(t *testing.T) {
	for _, action := range []ResumeAction{ResumeActionFix, ResumeActionReview} {
		t.Run(string(action), func(t *testing.T) {
			f := newResumeStepFixture(t)
			ignoreDependencies(f)
			f.leaveDuring(action, func(dir string) { leaveDependency(t, dir) })
			res := f.run(context.Background())
			wantOutcome(t, res, ResumeStepFailed, ResumeStepBadResult)
			if res.Retained == nil || res.Retained.Path != f.wtPath() || len(f.cp.done) != 0 {
				t.Fatalf("retained=%v done=%d", res.Retained, len(f.cp.done))
			}
			if got := testcmd.Read(filepath.Join(f.wtPath(), ignoredDependency)); got != "module.exports = 1\n" {
				t.Fatalf("ignored file = %q", got)
			}
		})
	}
}

func TestResumeStepRetainsUnrelatedWorkNextToIgnoredDependencies(t *testing.T) {
	for _, work := range unrelatedWorks {
		for _, action := range []ResumeAction{ResumeActionFix, ResumeActionReview} {
			t.Run(work.name+"/"+string(action), func(t *testing.T) {
				f := newResumeStepFixture(t)
				declareRepositoryCommands(f)
				ignoreDependencies(f)
				f.leaveDuring(action, func(dir string) {
					leaveDependency(t, dir)
					work.make(t, dir)
				})
				res := f.run(context.Background())
				wantOutcome(t, res, ResumeStepFailed, ResumeStepBadResult)
				if res.Retained == nil || res.Retained.Path != f.wtPath() || len(f.cp.done) != 0 || res.Review != nil {
					t.Fatalf("retained=%v done=%d review=%v", res.Retained, len(f.cp.done), res.Review)
				}
				for _, rel := range []string{work.file, ignoredDependency} {
					if _, err := os.Stat(filepath.Join(f.wtPath(), rel)); err != nil {
						t.Errorf("%s lost: %v", rel, err)
					}
				}
				f.assertNothingPublished()
			})
		}
	}
}

func (f *readyRepairFixture) resolveAfter(leave func(dir string)) {
	dir := f.wm.NamedWorktreePath("repair-pr-116")
	f.snapshot.Mergeable = "CONFLICTING"
	reads := 0
	f.pending.observer.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
		reads++
		s := f.snapshot
		if reads == 2 && testcmd.Exists(dir) {
			leave(dir)
			s.Mergeable = "MERGEABLE"
		}
		return s, nil
	}
}

func (f *readyRepairFixture) repairWithQuarantine() (readypr.Outcome, []error) {
	var quarantines []error
	ctx := readypr.WithHandoff(context.Background(), &readypr.Handoff{Quarantine: func(err error) {
		quarantines = append(quarantines, err)
	}})
	f.pending.repair = f.worker.run
	return f.pending.Repair(ctx, 2, readypr.Repair{Head: f.head, Conflict: true}), quarantines
}

func TestReadyRepairReleasesIgnoredDependenciesWithDeclaredCommands(t *testing.T) {
	f := newReadyRepairFixture(t)
	declareRepositoryCommands(f.resumeStepFixture)
	ignoreDependencies(f.resumeStepFixture)
	f.resolveAfter(func(dir string) { leaveDependency(t, dir) })
	if got := f.repair(readypr.Repair{Head: f.head, Conflict: true}); got != "" {
		t.Fatalf("outcome %s", got)
	}
	f.assertGone(f.wm.NamedWorktreePath("repair-pr-116"))
	f.assertNothingPublished()
}

func TestReadyRepairRetainsIgnoredDependenciesWithoutDeclaredCommands(t *testing.T) {
	f := newReadyRepairFixture(t)
	ignoreDependencies(f.resumeStepFixture)
	f.resolveAfter(func(dir string) { leaveDependency(t, dir) })
	got, quarantines := f.repairWithQuarantine()
	if got != readypr.Escalated || len(quarantines) != 1 || !errors.Is(quarantines[0], git.ErrWorktreeRetained) {
		t.Fatalf("outcome %s, quarantine calls %v", got, quarantines)
	}
	if got := testcmd.Read(filepath.Join(f.wm.NamedWorktreePath("repair-pr-116"), ignoredDependency)); got != "module.exports = 1\n" {
		t.Fatalf("ignored file = %q", got)
	}
}

func TestReadyRepairRetainsUnrelatedWorkNextToIgnoredDependencies(t *testing.T) {
	for _, work := range unrelatedWorks {
		t.Run(work.name, func(t *testing.T) {
			f := newReadyRepairFixture(t)
			declareRepositoryCommands(f.resumeStepFixture)
			ignoreDependencies(f.resumeStepFixture)
			f.resolveAfter(func(dir string) {
				leaveDependency(t, dir)
				work.make(t, dir)
			})
			got, quarantines := f.repairWithQuarantine()
			if got != readypr.Escalated || len(quarantines) != 1 || !errors.Is(quarantines[0], git.ErrWorktreeRetained) {
				t.Fatalf("outcome %s, quarantine calls %v", got, quarantines)
			}
			dir := f.wm.NamedWorktreePath("repair-pr-116")
			for _, rel := range []string{work.file, ignoredDependency} {
				if !testcmd.Exists(filepath.Join(dir, rel)) {
					t.Errorf("%s lost", rel)
				}
			}
			f.assertNothingPublished()
		})
	}
}
