package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"dumb-factory/internal/delivery"
	"dumb-factory/internal/git/gittest"
	"dumb-factory/internal/github"
	"dumb-factory/internal/release"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

//go:embed testdata/feature-archive-config.json
var featureArchiveConfigJSON string

func TestFeatureArchiveCLIEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("full CLI Feature archive runs nightly and before release")
	}
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux isolated XDG state")
	}
	f := newFeatureArchiveE2E(t)
	f.setFeatureArchiveConfig("compare_archive_plans", true)

	published := f.runFeatureArchive("publish", "archive", "--feature", "7", "--change", featureArchiveE2EChange)
	requireResumeE2EText(t, published, "launching the Feature archive coder", "changes="+featureArchiveE2EChange,
		"Feature archive PR published; the owner merges it", "result=publish", "pr_url="+featureArchiveE2EURL)
	f.assertFeatureArchiveStopped()
	head := f.assertFeatureArchiveBranch()
	f.assertFeatureArchiveRecord(head)
	if calls := f.operations("coder-calls"); !slices.Equal(calls, []string{"feature-archive"}) {
		t.Fatalf("coder launches = %v", calls)
	}
	prompt := readResumeE2E(t, filepath.Join(f.dir, "coder-prompt.md"))
	requireResumeE2EText(t, prompt, "Archive the listed changes.", "completed Feature #7", "**Archive branch:** "+featureArchiveE2EBranch,
		"- `openspec/changes/"+featureArchiveE2EChange+"/`")
	if strings.Contains(prompt, "Add the thing") || strings.Contains(prompt, "release-work") {
		t.Fatalf("prompt carries Feature or release text:\n%s", prompt)
	}
	if pushes := f.operations("push-attempts"); !slices.Equal(pushes, []string{"push"}) {
		t.Fatalf("push attempts after publication = %v", pushes)
	}
	firstRun := len(f.operations("gh-operations"))
	runs := f.featureArchiveRuns(store.StatusSucceeded)
	if len(runs) != 1 || runs[0].PRURL != featureArchiveE2EURL || runs[0].MilestoneNumber != 0 || runs[0].CycleID == "" {
		t.Fatalf("runs after publication = %+v", runs)
	}
	if c := runs[0].ArchiveComparison; c == nil || c.FeatureNumber != featureArchiveE2EFeature || c.MilestoneNumber != 0 {
		t.Fatalf("archive comparison = %+v, want one for Feature #7", c)
	}
	assertFeatureArchiveUsage(t, runs[0])

	reused := f.runFeatureArchive("reuse", "archive", "--feature", "7")
	requireResumeE2EText(t, reused, "verified Feature archive PR already open; the owner merges it", "result=reuse", "pr_url="+featureArchiveE2EURL)
	if strings.Contains(reused, "launching the Feature archive coder") {
		t.Fatalf("reuse launched the coder:\n%s", reused)
	}
	f.assertFeatureArchiveStopped()
	if calls := f.operations("coder-calls"); len(calls) != 1 {
		t.Fatalf("coder launches after reuse = %v", calls)
	}
	if pushes := f.operations("push-attempts"); len(pushes) != 1 {
		t.Fatalf("push attempts after reuse = %v", pushes)
	}
	if got := f.assertFeatureArchiveBranch(); got != head {
		t.Fatalf("reuse moved the archive branch from %s to %s", head, got)
	}
	f.assertFeatureArchiveRecord(head)
	if second := f.operations("gh-operations")[firstRun:]; slices.ContainsFunc(second, isFeatureArchiveE2EWrite) {
		t.Fatalf("reuse wrote to GitHub: %v", second)
	}
	f.assertFeatureArchiveGitHub()
	runs = f.featureArchiveRuns(store.StatusSucceeded)
	if len(runs) != 2 || runs[1].CycleID != runs[0].CycleID || runs[1].PRURL != featureArchiveE2EURL || runs[1].ArchiveComparison != nil {
		t.Fatalf("runs after reuse = %+v, want both in one cycle", runs)
	}
	f.settleFeatureArchiveMerge(runs[0].CycleID, head)
}

func TestFeatureArchiveCLIRunsNoRepositoryCommands(t *testing.T) {
	if testing.Short() {
		t.Skip("full CLI Feature archive runs nightly and before release")
	}
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux isolated XDG state")
	}
	f := newFeatureArchiveE2E(t)
	command := testcmd.Install(t, filepath.Join(f.dir, "bin", "fake-check"), "resume-peer", "repository-command")
	f.setFeatureArchiveConfig("repository", map[string]any{
		"setup_commands": [][]string{{command, "setup"}},
		"checks":         []map[string]any{{"name": "test", "run": []string{command, "check"}}},
	})
	published := f.runFeatureArchive("publish", "archive", "--feature", "7", "--change", featureArchiveE2EChange)
	requireResumeE2EText(t, published, "Feature archive PR published; the owner merges it", "pr_url="+featureArchiveE2EURL)
	if calls := f.operations("repository-commands"); len(calls) != 0 {
		t.Fatalf("repository commands ran for a Feature archive: %v", calls)
	}
	if strings.Contains(readResumeE2E(t, filepath.Join(f.dir, "coder-prompt.md")), "Repository checks") {
		t.Fatal("the Feature archive prompt lists the checks")
	}
}

func TestFeatureArchiveCLITelemetryEdges(t *testing.T) {
	if testing.Short() {
		t.Skip("full CLI Feature archive runs nightly and before release")
	}
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux isolated XDG state")
	}
	publish := []string{"archive", "--feature", "7", "--change", featureArchiveE2EChange}
	t.Run("comparison disabled", func(t *testing.T) {
		f := newFeatureArchiveE2E(t)
		f.runFeatureArchive("publish", publish...)
		runs := f.featureArchiveRuns(store.StatusSucceeded)
		if len(runs) != 1 || runs[0].PRURL != featureArchiveE2EURL || runs[0].ArchiveComparison != nil {
			t.Fatalf("runs = %+v, want one run without a comparison", runs)
		}
	})
	t.Run("coder failure", func(t *testing.T) {
		f := newFeatureArchiveE2E(t)
		writeCLIFile(t, f.dir, featureArchiveE2EFail, "", 0o600)
		output := f.start("failure", publish...).result(t, exitFailure)
		requireResumeE2EText(t, output, "Feature archive failed")
		f.assertFeatureArchiveStopped()
		if runs := f.featureArchiveRuns(store.StatusFailed); len(runs) != 1 || runs[0].PRURL != "" {
			t.Fatalf("runs = %+v, want one failed run", runs)
		}
	})
	t.Run("cancellation", func(t *testing.T) {
		f := newFeatureArchiveE2E(t)
		writeCLIFile(t, f.dir, featureArchiveE2EBlock, "", 0o600)
		p := f.start("canceled", publish...)
		waitForResumeE2E(t, "Feature archive coder", func() bool {
			_, err := os.Stat(filepath.Join(f.dir, featureArchiveE2EStarted))
			return err == nil
		})
		p.force(t)
		requireResumeE2EText(t, p.result(t, exitFailure), "Feature archive stopped")
		f.assertFeatureArchiveStopped()
		if runs := f.featureArchiveRuns(store.StatusInterrupted); len(runs) != 1 || runs[0].PRURL != "" {
			t.Fatalf("runs = %+v, want one stopped run", runs)
		}
	})
	t.Run("history unavailable", func(t *testing.T) {
		f := newFeatureArchiveE2E(t)
		if err := os.Remove(filepath.Join(f.repoState(), store.RunsDirName)); err != nil {
			t.Fatal(err)
		}
		writeCLIFile(t, f.repoState(), store.RunsDirName, "", 0o600)
		output := f.runFeatureArchive("publish", publish...)
		requireResumeE2EText(t, output, "telemetry disabled: cannot open history", "Feature archive PR published")
		f.assertFeatureArchiveStopped()
		f.assertFeatureArchiveRecord(f.assertFeatureArchiveBranch())
	})
	t.Run("no work", func(t *testing.T) {
		f := newFeatureArchiveE2E(t)
		if err := os.RemoveAll(filepath.Join(f.checkout, "openspec", "changes", featureArchiveE2EChange)); err != nil {
			t.Fatal(err)
		}
		f.main = gittest.CommitAll(t, f.checkout, "Archive the change by hand")
		gittest.Git(t, f.remote, false, "fetch", "--quiet", f.checkout, "main:main")
		output := f.runFeatureArchive("no-work", "archive", "--feature", "7")
		requireResumeE2EText(t, output, "Feature archive has no work", "result=\"no work\"")
		f.assertFeatureArchiveStopped()
		f.assertNoFeatureArchiveRun()
	})
	t.Run("handoff", func(t *testing.T) {
		f := newFeatureArchiveE2E(t)
		gittest.Git(t, f.remote, false, "update-ref", "refs/heads/"+featureArchiveE2EBranch, f.main)
		output := f.start("handoff", publish...).result(t, exitFailure)
		requireResumeE2EText(t, output, "Feature archive needs a maintainer", "is occupied with unknown provenance")
		if unexpected := f.operations("gh-unexpected"); len(unexpected) != 0 {
			t.Fatalf("unexpected gh calls: %v\n%s", unexpected, output)
		}
		f.assertFeatureArchiveStopped()
		f.assertNoFeatureArchiveRun()
	})
	t.Run("lock contention", func(t *testing.T) {
		f := newFeatureArchiveE2E(t)
		lock, err := store.AcquireRepoLock(f.dir, "o", "r")
		if err != nil {
			t.Fatal(err)
		}
		output := f.start("contention", publish...).result(t, exitFailure)
		if err := lock.Release(); err != nil {
			t.Fatal(err)
		}
		requireResumeE2EText(t, output, "another dumb-factory process already owns this repository")
		f.assertNoFeatureArchiveRun()
	})
}

func (f *resumeE2E) assertNoFeatureArchiveRun() {
	f.t.Helper()
	if runs := f.featureArchiveRuns(""); len(runs) != 0 {
		f.t.Fatalf("runs = %+v, want none", runs)
	}
	if calls := f.operations("coder-calls"); len(calls) != 0 {
		f.t.Fatalf("coder launches = %v, want none", calls)
	}
}

func (f *resumeE2E) setFeatureArchiveConfig(key string, value any) {
	f.t.Helper()
	var cfg map[string]any
	if err := json.Unmarshal([]byte(featureArchiveConfigJSON), &cfg); err != nil {
		f.t.Fatal(err)
	}
	cfg[key] = value
	writeResumeE2EJSON(f.t, filepath.Join(f.dir, "config.json"), cfg)
}

func (f *resumeE2E) featureArchiveRuns(status store.Status) []store.RunSummary {
	f.t.Helper()
	ids, err := f.store.RunIDs()
	if err != nil {
		f.t.Fatal(err)
	}
	runs := make([]store.RunSummary, 0, len(ids))
	for _, id := range ids {
		run, err := f.store.ReadSummary(id)
		if err != nil {
			f.t.Fatal(err)
		}
		if run.Kind != store.KindArchive || run.FeatureNumber != featureArchiveE2EFeature || run.Status != status ||
			run.Branch != featureArchiveE2EBranch || !slices.Equal(run.ArchiveChanges, []string{featureArchiveE2EChange}) {
			f.t.Fatalf("run = %+v, want a %s Feature #7 archive run", run, status)
		}
		runs = append(runs, run)
	}
	slices.SortFunc(runs, func(a, b store.RunSummary) int { return a.StartedAt.Compare(b.StartedAt) })
	return runs
}

func assertFeatureArchiveUsage(t *testing.T, run store.RunSummary) {
	t.Helper()
	for _, step := range run.Steps {
		if step.InputTokens != nil && *step.InputTokens == featureArchiveE2EInputTokens &&
			step.OutputTokens != nil && *step.OutputTokens == featureArchiveE2EOutputTokens && step.CostUSD != nil {
			return
		}
	}
	t.Fatalf("steps = %+v, want the coder usage", run.Steps)
}

func (f *resumeE2E) settleFeatureArchiveMerge(cycle, head string) {
	f.t.Helper()
	rec, err := f.store.Recover(time.Now().UTC())
	if err != nil {
		f.t.Fatal(err)
	}
	w, err := store.NewWriter(f.store, rec, store.WriterOptions{Repository: resumeE2ERepo, Slots: 1})
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = w.Close(context.Background()) }()
	if waiting := w.Snapshot().Tasks.Waiting; len(waiting) != 1 || waiting[0].CycleID != cycle || waiting[0].FeatureNumber != featureArchiveE2EFeature {
		f.t.Fatalf("waiting cycles = %+v, want Feature #7 cycle %s", waiting, cycle)
	}
	var mu sync.Mutex
	var reads []string
	mergedAt := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	snapshot := func(_ context.Context, repo, url string) (github.PRSnapshot, error) {
		mu.Lock()
		defer mu.Unlock()
		reads = append(reads, repo+" "+url)
		return github.PRSnapshot{URL: url, URLVerified: true, State: "MERGED", Merged: true, MergedAt: mergedAt, HeadSHA: head}, nil
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if rep := delivery.NewOutcomeReconciler(resumeE2ERepo, w, snapshot, nil, logger).Reconcile(context.Background()); rep.Settled != 1 {
		f.t.Fatalf("reconcile report = %+v, want one settlement", rep)
	}
	waitForResumeE2E(f.t, "merged Feature archive cycle", func() bool {
		history := w.Snapshot().Tasks.History
		return len(history) == 1 && history[0].CycleID == cycle && history[0].Status == store.TaskSucceeded &&
			history[0].Reason == store.DeliveryMerged && history[0].MilestoneNumber == 0
	})
	mu.Lock()
	defer mu.Unlock()
	if want := []string{resumeE2ERepo + " " + featureArchiveE2EURL}; !slices.Equal(reads, want) {
		f.t.Fatalf("GitHub reads = %v, want %v", reads, want)
	}
	if calls := f.operations("coder-calls"); len(calls) != 1 {
		f.t.Fatalf("coder launches after merge = %v", calls)
	}
}

func newFeatureArchiveE2E(t *testing.T) *resumeE2E {
	t.Helper()
	f := newDeliveryE2E(t, featureArchiveConfigJSON, func(f *resumeE2E, _ time.Time) {
		gittest.WriteFile(t, f.checkout, "archive.md", "Archive the listed changes.\n")
		gittest.WriteFile(t, f.checkout, "openspec/changes/"+featureArchiveE2EChange+"/proposal.md", "# Add the thing\n")
		gittest.WriteFile(t, f.checkout, "openspec/changes/release-work/proposal.md", "# Release work\n")
		f.main = gittest.CommitAll(t, f.checkout, "Add OpenSpec changes")
		gittest.Git(t, f.checkout, false, "push", "origin", "main")
		writeResumeE2EJSON(t, filepath.Join(f.dir, featureArchiveE2EState), featureArchiveE2EGitHub{})
	})
	bin := filepath.Join(f.dir, "bin")
	testcmd.Install(t, filepath.Join(bin, "gh"), "resume-peer", "feature-archive-gh")
	testcmd.Install(t, filepath.Join(bin, "fake-archiver"), "resume-peer", "feature-archive-coder")
	return f
}

func (f *resumeE2E) runFeatureArchive(name string, args ...string) string {
	f.t.Helper()
	output := f.start(name, args...).result(f.t, exitOK)
	if unexpected := f.operations("gh-unexpected"); len(unexpected) != 0 {
		f.t.Fatalf("unexpected gh calls: %v\n%s", unexpected, output)
	}
	return output
}

func (f *resumeE2E) assertFeatureArchiveBranch() string {
	f.t.Helper()
	git := func(args ...string) string { return gittest.Git(f.t, f.remote, false, args...) }
	head := git("rev-parse", "refs/heads/"+featureArchiveE2EBranch)
	if git("rev-parse", "refs/heads/main") != f.main || git("rev-parse", head+"^") != f.main {
		f.t.Fatal("the archive branch must hold one commit on unchanged main")
	}
	changed := strings.Fields(git("diff", "--name-status", "--no-renames", f.main, head))
	date := featureArchiveE2EDate.FindStringSubmatch(readResumeE2E(f.t, filepath.Join(f.dir, "coder-prompt.md")))
	if date == nil {
		f.t.Fatal("the coder prompt has no archive date")
	}
	archived := "openspec/changes/archive/" + date[1] + "-" + featureArchiveE2EChange + "/proposal.md"
	if want := []string{"D", "openspec/changes/" + featureArchiveE2EChange + "/proposal.md", "A", archived}; !slices.Equal(changed, want) {
		f.t.Fatalf("archive commit changes %v, want %v", changed, want)
	}
	return head
}

func (f *resumeE2E) assertFeatureArchiveRecord(head string) {
	f.t.Helper()
	record, err := release.NewFeatureArchiveRecords(filepath.Join(f.repoState(), featureArchiveRecordsDir)).Load(featureArchiveE2EFeature)
	if err != nil || record == nil {
		f.t.Fatalf("feature archive record = %+v, %v", record, err)
	}
	if record.Repository != resumeE2ERepo || record.Branch != featureArchiveE2EBranch || record.ExpectedHead != head ||
		record.SourceCommit != f.main || record.PRNumber != featureArchiveE2EPR || record.PRURL != featureArchiveE2EURL ||
		!slices.Equal(record.Changes, []string{featureArchiveE2EChange}) {
		f.t.Fatalf("feature archive record = %+v", record)
	}
}

func (f *resumeE2E) assertFeatureArchiveGitHub() {
	f.t.Helper()
	var gh featureArchiveE2EGitHub
	readResumeE2EJSON(f.t, filepath.Join(f.dir, featureArchiveE2EState), &gh)
	if !gh.Created || !slices.Equal(gh.Labels, []string{featureArchiveE2ELabel}) {
		f.t.Fatalf("GitHub state = %+v", gh)
	}
	var writes []string
	for _, op := range f.operations("gh-operations") {
		if isFeatureArchiveE2EWrite(op) {
			writes = append(writes, op)
		}
	}
	if want := []string{"create", "create-label", "add-label"}; !slices.Equal(writes, want) {
		f.t.Fatalf("GitHub writes = %v, want %v", writes, want)
	}
}

func (f *resumeE2E) assertFeatureArchiveStopped() {
	f.t.Helper()
	lock, err := store.AcquireRepoLock(f.dir, "o", "r")
	if err != nil {
		f.t.Fatalf("the archive command kept the repository lock: %v", err)
	}
	if err := lock.Release(); err != nil {
		f.t.Fatal(err)
	}
	if entries, err := os.ReadDir(filepath.Join(f.dir, "dumb-factory", "o-r")); !errors.Is(err, os.ErrNotExist) && (err != nil || len(entries) != 0) {
		f.t.Fatalf("runtime directory retained: %v, %v", entries, err)
	}
	worktrees := gittest.Git(f.t, f.checkout, false, "worktree", "list", "--porcelain")
	if strings.Count(worktrees, "worktree ") != 1 {
		f.t.Fatalf("unexpected worktree registrations: %s", worktrees)
	}
}

func isFeatureArchiveE2EWrite(op string) bool {
	switch op {
	case "create", "add-label", "create-label":
		return true
	}
	return false
}
