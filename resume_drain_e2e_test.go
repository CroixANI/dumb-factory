package main

import (
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/git/gittest"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

const drainE2EBranch = "work/issue-97-drain"

func TestResumeDrainDraftCLIEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("full CLI recovery runs nightly and before release")
	}
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux isolated XDG state")
	}
	f := newDrainE2E(t)
	saved := f.saveDrainRecord()

	owner := f.start("restarted-owner")
	f.waitForOwner(owner)
	f.assertNoWrites()
	owner.stop(t)
	f.assertStopped()
	if calls := f.operations("harness-calls"); len(calls) != 0 {
		t.Fatalf("a restart continued the Draft without an explicit resume: %v", calls)
	}
	var kept store.ReviewRecord
	readResumeE2EJSON(t, resumeE2ERecordPath(f.dir), &kept)
	if kept.Revision != saved.Revision || kept.Phase != store.ReviewPhaseReview || kept.Round != 1 || kept.HeadSHA != f.original {
		t.Fatalf("a restart changed the pending review record: %+v", kept)
	}

	output := f.run(exitOK, "disposition=completed")
	requireResumeE2EText(t, output, "completed through verified Ready", "pr=116", "expected_sha="+f.original)
	f.assertStopped()
	f.assertDrainReady()
	f.run(exitFailure, "disposition=refused")
	f.assertStopped()
}

func newDrainE2E(t *testing.T) *resumeE2E {
	t.Helper()
	f := newDeliveryE2E(t, resumeConfigJSON, func(f *resumeE2E, at time.Time) {
		gittest.Git(t, f.checkout, false, "switch", "-c", drainE2EBranch)
		gittest.WriteFile(t, f.checkout, "implementation.txt", "Finished while the factory was draining.\n")
		f.original = gittest.CommitAll(t, f.checkout, "Implement issue #97")
		gittest.Git(t, f.checkout, false, "push", "--set-upstream", "origin", drainE2EBranch)
		gittest.Git(t, f.checkout, false, "switch", "main")
		f.initial = resumeE2EGitHub{
			Branch: drainE2EBranch, Labels: []string{"agent:claude"}, Draft: true,
			Timeline: []e2eJSON{resumeE2EEvent("LE_attribution", "LabeledEvent", "agent:claude", at.Add(time.Second))},
		}
		writeResumeE2EJSON(t, filepath.Join(f.dir, "github.json"), f.initial)
	})
	testcmd.Install(t, filepath.Join(f.dir, "bin", "fake-developer"), "resume-peer", "developer")
	testcmd.Install(t, filepath.Join(f.dir, "bin", "fake-reviewer"), "resume-peer", "reviewer")
	return f
}

func (f *resumeE2E) saveDrainRecord() store.ReviewRecord {
	f.t.Helper()
	lock, err := store.AcquireRepoLock(f.dir, "o", "r")
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() {
		if err := lock.Release(); err != nil {
			f.t.Fatal(err)
		}
	}()
	records, err := lock.ReviewRecords()
	if err != nil {
		f.t.Fatal(err)
	}
	saved, err := records.Save(store.ReviewRecord{
		Repository: resumeE2ERepo, Issue: 97, PR: 116, Branch: drainE2EBranch, HeadSHA: f.original,
		Round: 1, MaxRounds: 3, Phase: store.ReviewPhaseReview, Coverage: store.ReviewCoverageIntentsV1, Interim: true,
		UnstartedReview: true,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return saved
}

func (f *resumeE2E) assertDrainReady() {
	f.t.Helper()
	git := func(dir string, args ...string) string { return gittest.Git(f.t, dir, false, args...) }
	if head := git(f.remote, "rev-parse", "refs/heads/"+drainE2EBranch); head != f.original ||
		git(f.remote, "rev-parse", "refs/heads/main") != f.main {
		f.t.Fatal("resume of an unreviewed Draft changed a remote branch")
	}
	if pushes := f.operations("push-attempts"); len(pushes) != 0 {
		f.t.Fatalf("resume of an unreviewed Draft pushed: %v", pushes)
	}
	if calls := f.operations("harness-calls"); !slices.Equal(calls, []string{"reviewer"}) {
		f.t.Fatalf("harness invocations = %v, want one review", calls)
	}
	var review resumeE2EHarnessCall
	readResumeE2EJSON(f.t, filepath.Join(f.dir, "reviewer.json"), &review)
	requireResumeE2EText(f.t, review.Prompt, "Review round 1/3", "GitHub Issue #97", resumeE2EURL, drainE2EBranch)
	rec := review.Record
	if review.Head != f.original || review.Branch != drainE2EBranch || rec.PR != 116 || rec.Issue != 97 ||
		rec.HeadSHA != f.original || rec.Phase != store.ReviewPhaseReview || rec.Round != 1 || rec.MaxRounds != 3 {
		f.t.Fatalf("wrong review checkout or checkpoint: %s on %s, %+v", review.Head, review.Branch, rec)
	}
	var gh resumeE2EGitHub
	readResumeE2EJSON(f.t, filepath.Join(f.dir, "github.json"), &gh)
	if gh.Draft || !slices.Equal(gh.Labels, []string{"agent:claude"}) || len(gh.Comments) != 1 ||
		len(gh.Timeline) != 2 || gh.Timeline[1]["id"] != "RE_ready" {
		f.t.Fatalf("wrong final GitHub state: %+v", gh)
	}
	body, _ := gh.Comments[0]["body"].(string)
	requireResumeE2EText(f.t, body, "## Automated review — round 1/3", "`"+f.original+"`", resumeE2EApproval, "dumb-factory")
	if ops := f.mutations(); !slices.Equal(ops, []string{"comment", "ready"}) {
		f.t.Fatalf("external writes = %v", ops)
	}
	if !slices.Contains(f.operations("gh-operations"), "ready-readback") {
		f.t.Fatal("no Ready timeline readback")
	}
	assertResumeCLIAbsent(f.t, resumeE2ERecordPath(f.dir))
	worktrees := git(f.checkout, "worktree", "list", "--porcelain")
	if strings.Count(worktrees, "worktree ") != 1 || !strings.Contains(worktrees, "branch refs/heads/main") {
		f.t.Fatalf("unexpected worktree registrations: %s", worktrees)
	}
	assertResumeCLIAbsent(f.t, review.Dir)
}
