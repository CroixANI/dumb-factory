package main

import (
	_ "embed"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/git/gittest"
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
