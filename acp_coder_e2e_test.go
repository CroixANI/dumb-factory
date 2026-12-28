package main

import (
	_ "embed"
	"fmt"
	"os"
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

//go:embed testdata/acp-coder-config.json
var acpCoderConfigJSON string

func TestACPCoderCLI(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux isolated XDG state and interrupt delivery")
	}
	t.Run("same session", func(t *testing.T) {
		f := newACPCoderE2E(t)
		owner := f.start("issue", "--once")
		waitForResumeE2E(t, "merge monitoring after approval", func() bool {
			s, err := f.store.ReadState()
			return err == nil && len(s.SlotActivity) == 1 && s.SlotActivity[0].Stage == store.StageWaitingMerge && len(f.operations("acp-closed")) == 1
		})
		owner.stop(t)
		f.assertStopped()
		assertACPE2EPublication(t, f, false)
	})

	t.Run("restart during fix", func(t *testing.T) {
		f := newACPCoderE2E(t)
		writeCLIFile(t, f.dir, "hold-fix", "", 0600)
		owner := f.start("issue", "--once")
		waitForResumeE2E(t, "ACP fix prompt", func() bool { return testcmd.Exists(filepath.Join(f.dir, "fix-started")) })
		owner.force(t)
		owner.result(t, exitFailure)
		f.assertStopped()
		var checkpoint store.ReviewRecord
		readResumeE2EJSON(t, resumeE2ERecordPath(f.dir), &checkpoint)
		head := gittest.Git(t, f.remote, false, "rev-parse", "refs/heads/"+checkpoint.Branch)
		if checkpoint.Phase != store.ReviewPhaseFix || checkpoint.HeadSHA != head || checkpoint.Round != 1 || checkpoint.MaxRounds != 3 ||
			!slices.Equal(f.mutations(), []string{"create", "add-label", "comment"}) || !slices.Equal(f.operations("push-attempts"), []string{"push"}) {
			t.Fatalf("interrupted checkpoint %+v, writes %v", checkpoint, f.mutations())
		}
		session := readResumeE2E(t, filepath.Join(f.dir, "fix-started"))
		if !slices.Equal(f.operations("acp-closed"), []string{session}) || !slices.Contains(f.operations("acp-cancels"), session) {
			t.Fatal("canceled coder did not shut down before worktree release")
		}
		if err := os.Remove(filepath.Join(f.dir, "hold-fix")); err != nil {
			t.Fatal(err)
		}
		f.run(exitOK, "disposition=completed")
		f.run(exitFailure, "disposition=refused")
		f.assertStopped()
		assertACPE2EPublication(t, f, true)
	})

	t.Run("incomplete turn after submission", func(t *testing.T) {
		f := newACPCoderE2E(t)
		writeCLIFile(t, f.dir, "incomplete", "", 0600)
		output := f.start("issue", "--once").result(t, exitFailure)
		requireResumeE2EText(t, output, "incomplete ACP turn", "retained coder edits for manual recovery", "dispatched=1 succeeded=0 failed=1")
		f.assertNoWrites()
		edits, err := filepath.Glob(filepath.Join(f.dir, "dumb-factory", "o-r", "*", "worktrees", "issue-97", "edit.txt"))
		if err != nil || len(edits) != 1 || readResumeE2E(t, edits[0]) != "first line\n" ||
			gittest.Git(t, filepath.Dir(edits[0]), false, "rev-parse", "HEAD") != f.main || len(f.operations("harness-calls")) != 0 {
			t.Fatalf("unexpected retained work or review after failed turn: %v, %v", edits, err)
		}
	})
}

func newACPCoderE2E(t *testing.T) *resumeE2E {
	t.Helper()
	f := newDeliveryE2E(t, acpCoderConfigJSON, func(f *resumeE2E, _ time.Time) {
		writeResumeE2EJSON(t, filepath.Join(f.dir, "github.json"), resumeE2EGitHub{})
	})
	bin := filepath.Join(f.dir, "bin")
	testcmd.Install(t, filepath.Join(bin, "fake-acp"), "resume-peer", "acp")
	testcmd.Install(t, filepath.Join(bin, "fake-reviewer"), "resume-peer", "issue-reviewer")
	return f
}

func assertACPE2EPublication(t *testing.T, f *resumeE2E, restarted bool) {
	t.Helper()
	var gh resumeE2EGitHub
	readResumeE2EJSON(t, filepath.Join(f.dir, "github.json"), &gh)
	ref := "refs/heads/" + gh.Branch
	head := gittest.Git(t, f.remote, false, "rev-parse", ref)
	initial := gittest.Git(t, f.remote, false, "rev-parse", head+"^")
	if gittest.Git(t, f.remote, false, "rev-parse", initial+"^") != f.main || gittest.Git(t, f.remote, false, "show", head+":edit.txt") != "first line\nsecond line" {
		t.Fatalf("unexpected commit ancestry or content at %s", head)
	}
	updates := []string{fmt.Sprintf("%s %s %s", strings.Repeat("0", len(head)), initial, ref), fmt.Sprintf("%s %s %s", initial, head, ref)}
	if !slices.Equal(f.operations("pushed-refs"), updates) || !slices.Equal(f.operations("push-attempts"), []string{"push", "push"}) ||
		!slices.Equal(f.operations("reviewed-heads"), []string{initial, head}) {
		t.Fatalf("pushes %v, ref updates %v, reviewed heads %v", f.operations("push-attempts"), f.operations("pushed-refs"), f.operations("reviewed-heads"))
	}
	if gh.Draft || !slices.Equal(f.mutations(), []string{"create", "add-label", "comment", "comment", "ready"}) || len(gh.Comments) != 2 {
		t.Fatalf("wrong publication: draft=%t, writes=%v, comments=%v", gh.Draft, f.mutations(), gh.Comments)
	}
	requireResumeE2EText(t, fmt.Sprint(gh.Comments[0]["body"]), initial, acpE2EFinding)
	requireResumeE2EText(t, fmt.Sprint(gh.Comments[1]["body"]), head, "Both lines are present.")
	sessions, turns := f.operations("acp-sessions"), f.operations("acp-turns")
	wantSessions := 1
	if restarted {
		wantSessions = 2
	}
	if len(sessions) != wantSessions || len(turns) != wantSessions+1 || !slices.Equal(sessions, f.operations("acp-closed")) {
		t.Fatalf("sessions %v, turns %v, closed %v", sessions, turns, f.operations("acp-closed"))
	}
	wantTurns := []string{sessions[0], sessions[0]}
	if restarted {
		if sessions[0] == sessions[1] {
			t.Fatalf("reused session after restart: %v", sessions)
		}
		wantTurns = append(wantTurns, sessions[1])
	}
	seen := map[string]bool{}
	for i, turn := range turns {
		session, id, ok := strings.Cut(turn, " ")
		if !ok || seen[id] || session != wantTurns[i] {
			t.Fatalf("unexpected turn %q in %v", turn, turns)
		}
		seen[id] = true
	}
}
