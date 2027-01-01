package delivery

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/git/gittest"
	"dumb-factory/internal/github"
	"dumb-factory/internal/prompts"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/testcmd"
)

func newRetryWorktree(t *testing.T) (*git.WorktreeManager, string, string, string) {
	t.Helper()
	requireProcessTier(t)
	clone, remote := gittest.NewOriginClone(t)
	parent := gittest.Git(t, clone, false, "rev-parse", "HEAD")
	gittest.WriteFile(t, clone, "base.txt", "another commit on main")
	head := gittest.CommitAll(t, clone, "advance main")
	gittest.Git(t, clone, false, "push", remote, "main")
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	wm, err := git.NewWorktreeManager(clone, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := wm.PrepareNamed(context.Background(), "quota-retry")
	if err != nil {
		t.Fatal(err)
	}
	gittest.Git(t, dir, false, "remote", "set-url", "origin", "https://github.com/o/r.git")
	return wm, dir, head, parent
}

func TestReviewFixQuotaSnapshotUsesPublishedHead(t *testing.T) {
	requireProcessTier(t)
	const branch = "feat/issue-7-x"
	for _, name := range []string{"second pause", "published head moved", "checkout head moved", "published head moved before escalation", "drain during retry preparation"} {
		t.Run(name, func(t *testing.T) {
			drain := shutdown.New(context.Background())
			ctx := drain.Execution()
			wm, dir, head, parent := newRetryWorktree(t)
			gittest.Git(t, dir, false, "switch", "-c", branch)
			gittest.Git(t, dir, false, "update-ref", "refs/remotes/origin/main", parent)
			binDir := t.TempDir()
			bin := testcmd.Install(t, filepath.Join(binDir, "claude"), "retained-edit-quota", branch)
			cfg := &config.Config{
				Repo: "o/r", Coder: config.AgentConfig{Provider: "claude", Binary: bin},
				Reviewer: &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: "codex"}, MaxRounds: 2},
			}
			w := &issueWorker{cfg: cfg, wm: wm, gate: implementationTestGate(nil)}
			l := w.newReviewLoop(&github.Issue{Number: 7}, testTask("workflow"), dir, branch, testPRURL, discardLogger())
			gh := &fakeGH{}
			l.comment, l.addLabel = gh.comment, gh.addLabelIf
			var rechecks int
			l.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
				rechecks++
				switch name {
				case "published head moved":
					return draftSnapshot(parent), nil
				case "checkout head moved", "published head moved before escalation":
					if rechecks == 1 {
						gittest.Git(t, dir, false, "commit", "--allow-empty", "-m", "advance local branch")
					} else if name == "published head moved before escalation" {
						return draftSnapshot(parent), nil
					}
				case "drain during retry preparation":
					drain.Stop()
				}
				return draftSnapshot(head), nil
			}

			const initial = "Fix the findings.\n"
			resp, outcome, ok := l.runFix(ctx, discardLogger(), 2, initial, &reviewFixEvidence{round: 1, head: head})
			if first := testcmd.Read(filepath.Join(binDir, "prompt-1")); first != prompts.HostCommit(branch, initial, false) {
				t.Fatalf("first fix prompt = %q", first)
			}
			if name != "second pause" {
				wantOutcome, wantReason := reviewEscalated, fixFailed
				switch name {
				case "published head moved":
					wantReason = pauseHeadMoved
				case "drain during retry preparation":
					wantOutcome, wantReason = reviewCanceled, ""
				}
				if ok || outcome != wantOutcome || l.escalation != wantReason || testcmd.Exists(filepath.Join(binDir, "prompt-2")) {
					t.Fatalf("fix = %+v, %v, %t after %d rechecks", resp, outcome, ok, rechecks)
				}
				switch name {
				case "checkout head moved":
					wantComment := escalationNote(1, 2, fixFailed)
					if rechecks != 3 || !slices.Equal(gh.comments, []string{wantComment}) || !slices.Equal(gh.labels, []string{automationStoppedLabel}) {
						t.Errorf("rechecks = %d, comments = %q, labels = %q", rechecks, gh.comments, gh.labels)
					}
				case "published head moved before escalation", "drain during retry preparation":
					if len(gh.comments) != 0 || len(gh.labels) != 0 {
						t.Errorf("unexpected escalation writes: comments = %q, labels = %q", gh.comments, gh.labels)
					}
				}
				assertUnstagedRetryEdit(t, dir)
				return
			}
			if !ok || resp == nil || resp.Status != "success" || rechecks != 2 || testcmd.Exists(filepath.Join(binDir, "prompt-4")) {
				t.Fatalf("fix = %+v, %v, %t after %d rechecks", resp, outcome, ok, rechecks)
			}
			assertRetrySnapshots(t, binDir, head, "Commits ahead of published PR head = 0", "Commits ahead of published PR head = 0")
		})
	}
}

func TestHeadlessResumeFixRefreshesQuotaSnapshot(t *testing.T) {
	requireProcessTier(t)
	for _, name := range []string{"staged edit false", "staged edit true", "drain during retry preparation"} {
		t.Run(name, func(t *testing.T) {
			drain := shutdown.New(context.Background())
			f := newResumeStepFixture(t)
			useResumePushTransport(t, f)
			binDir := t.TempDir()
			f.step.Config.Coder.Binary = testcmd.Install(t, filepath.Join(binDir, "claude"), "retained-edit-quota", rsBranch)
			w := &issueWorker{cfg: f.step.Config, wm: f.wm, repoRoot: f.clone, logDir: t.TempDir(), slots: 2, gate: implementationTestGate(nil)}
			f.step = w.resumeStep(discardLogger())
			f.authorize = func(n int) (ResumeDecision, error) {
				if n == 3 {
					switch name {
					case "staged edit true":
						gittest.Git(t, f.wtPath(), false, "add", "README.md")
					case "drain during retry preparation":
						drain.Stop()
					}
				}
				return f.in.Decision, nil
			}

			res := f.run(drain.Execution())
			f.assertNothingPublished()
			if first := testcmd.Read(filepath.Join(binDir, "prompt-1")); strings.Contains(first, "Resuming after a provider quota pause") {
				t.Errorf("first fix prompt includes retry instructions: %q", first)
			}
			switch name {
			case "staged edit true":
				wantOutcome(t, res, ResumeStepRefused, ResumeStepCheckout)
				if res.Calls != 1 || res.Waits != 1 || res.Retained == nil || testcmd.Exists(filepath.Join(binDir, "prompt-2")) {
					t.Fatalf("unexpected result with staged edit: %+v", res)
				}
				if got := testcmd.Read(filepath.Join(f.wtPath(), "README.md")); got != "retained edit" {
					t.Errorf("staged edit = %q, want retained edit", got)
				}
				return
			case "drain during retry preparation":
				wantOutcome(t, res, ResumeStepCanceled, ResumeStepStopRequested)
				if f.auths != 3 || res.Calls != 1 || res.Waits != 1 || res.Retained == nil ||
					!shutdown.IsStopped(res.Err) || testcmd.Exists(filepath.Join(binDir, "prompt-2")) {
					t.Fatalf("resume fix = %+v after %d authorizations", res, f.auths)
				}
				assertUnstagedRetryEdit(t, f.wtPath())
				if got := gittest.Git(t, f.wtPath(), false, "diff", "--name-only", "--", "README.md"); got != "README.md" {
					t.Errorf("unstaged README.md diff lists %q", got)
				}
				return
			}
			wantOutcome(t, res, ResumeStepDone, "")
			if res.Calls != 3 || res.Waits != 2 || f.auths != 5 || testcmd.Exists(filepath.Join(binDir, "prompt-4")) {
				t.Fatalf("resume fix = %+v after %d authorizations", res, f.auths)
			}
			assertRetrySnapshots(t, binDir, f.head, "Commits ahead of published PR head = 0", "Commits ahead of published PR head = 0")
		})
	}
}

func TestArchiveRunnerCollectsQuotaSnapshot(t *testing.T) {
	requireProcessTier(t)
	const skill = "archive-skill.md"
	clone, remote := gittest.NewOriginClone(t)
	useLocalGitTransport(t, remote)
	gittest.Git(t, clone, false, "remote", "set-url", "origin", resumeFixtureURL)
	gittest.WriteFile(t, clone, skill, "ARCHIVE SKILL")
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	wm, err := git.NewWorktreeManager(clone, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	ms := completeMilestone()
	pr := testArchivePR(testPRURL, ms.Number)
	binDir := t.TempDir()
	bin := testcmd.Install(t, filepath.Join(binDir, "claude"), "retained-edit-quota", pr.Branch)
	a := archiveRunner{
		cfg:      &config.Config{Repo: "o/r", ArchiveSkill: skill, Coder: config.AgentConfig{Provider: "claude", Binary: bin}},
		repoRoot: clone, logDir: t.TempDir(), wm: wm, logger: discardLogger(), gate: implementationTestGate(nil),
		now: func() time.Time { return time.Date(2026, time.December, 29, 12, 0, 0, 0, time.Local) },
	}
	dir := wm.NamedWorktreePath(archiveWorktreeName(ms.Number))
	var rechecks int
	got, err := a.run(context.Background(), ms, []string{"early"}, func(context.Context) (ArchiveResumePlan, error) {
		rechecks++
		assertUnstagedRetryEdit(t, dir)
		switch rechecks {
		case 1:
			return ArchiveResumePlan{Changes: []string{"late"}}, nil
		case 2:
			return ArchiveResumePlan{OpenPR: pr}, nil
		default:
			return ArchiveResumePlan{}, errors.New("unexpected archive recheck")
		}
	})
	if err != nil || got != pr || rechecks != 2 || testcmd.Exists(filepath.Join(binDir, "prompt-3")) {
		t.Fatalf("archive runner = %+v, %v after %d rechecks", got, err, rechecks)
	}
	retry := testcmd.Read(filepath.Join(binDir, "prompt-2"))
	head := gittest.Git(t, clone, false, "rev-parse", "origin/main")
	for _, required := range []string{fmt.Sprintf("Branch %q", pr.Branch), fmt.Sprintf("Current HEAD %q", head), `" M" "README.md"`, "openspec/changes/late/", "**Date:** 2026-12-29"} {
		if !strings.Contains(retry, required) {
			t.Errorf("archive retry lacks %q: %q", required, retry)
		}
	}
}

func TestArchiveQuotaSnapshotFollowsRefreshedChanges(t *testing.T) {
	wm, dir, head, parent := newRetryWorktree(t)
	branch := github.ArchiveBranchName(2)
	binDir := t.TempDir()
	bin := testcmd.Install(t, filepath.Join(binDir, "claude"), "retained-edit-quota", branch)
	coder := &runner.SubprocessCoder{Provider: "claude", Binary: bin, SuppressStderr: true, Logger: discardLogger()}
	edits := configureEdits(coder, &config.Config{Repo: "o/r"}, wm, branch)
	var rechecks int
	loop := archiveLoop(implementationTestGate(nil), coder, dir, func(context.Context) (ArchiveResumePlan, error) {
		rechecks++
		assertUnstagedRetryEdit(t, dir)
		switch rechecks {
		case 1:
			gittest.Git(t, dir, false, "update-ref", "refs/remotes/origin/main", parent)
			return ArchiveResumePlan{Changes: []string{"a", "late"}}, nil
		case 2:
			gittest.Git(t, dir, false, "update-ref", "-d", "refs/remotes/origin/main")
			return ArchiveResumePlan{Changes: []string{"late"}}, nil
		default:
			t.Fatal("extra archive recheck")
			return ArchiveResumePlan{}, nil
		}
	})
	loop.collect = edits.ImplementationSnapshot
	loop.evidence = edits
	res, err := loop.run(context.Background(), []string{"a"})
	if err != nil || res.resp == nil || res.resp.Status != "success" || rechecks != 2 || testcmd.Exists(filepath.Join(binDir, "prompt-4")) {
		t.Fatalf("archive = %+v, %v after %d rechecks", res, err, rechecks)
	}
	committed := gittest.Git(t, dir, false, "rev-parse", "HEAD")
	if parents := gittest.Git(t, dir, false, "rev-list", "--parents", "-n", "1", committed); parents != committed+" "+head {
		t.Fatalf("host commit parents = %q, want %s on %s", parents, committed, head)
	}
	if a := res.attempt; a.baseSHA != head || a.committedSHA != committed || !a.resumed || !a.hasCommit() ||
		!slices.Equal(a.assignment.changes, []string{"late"}) {
		t.Errorf("attempt = %+v, want base %s, committed %s and the final resumed assignment", a, head, committed)
	}
	if first := testcmd.Read(filepath.Join(binDir, "prompt-1")); first != prompts.HostCommit(branch, "archive a", false) {
		t.Fatalf("first archive prompt = %q", first)
	}
	assertRetrySnapshots(t, binDir, head, "Commits ahead of local origin/main = 1", "Local origin/main was unavailable during snapshot collection.")
	second := testcmd.Read(filepath.Join(binDir, "prompt-2"))
	third := testcmd.Read(filepath.Join(binDir, "prompt-3"))
	if !strings.Contains(second, "archive a,late") || !strings.Contains(third, "archive late") || res.prompt != "archive late" {
		t.Fatalf("archive list did not refresh: %q, %q, %q", second, third, res.prompt)
	}
	for _, prompt := range []string{second, third} {
		if !strings.Contains(prompt, fmt.Sprintf("    Branch %q", branch)) {
			t.Fatalf("snapshot lacks the assigned archive branch: %q", prompt)
		}
	}
}

func assertUnstagedRetryEdit(t *testing.T, dir string) {
	t.Helper()
	if got := testcmd.Read(filepath.Join(dir, "README.md")); got != "retained edit" {
		t.Errorf("tracked edit = %q, want retained edit", got)
	}
	if staged := gittest.Git(t, dir, false, "diff", "--cached", "--name-only"); staged != "" {
		t.Errorf("staged paths = %q", staged)
	}
}

func assertRetrySnapshots(t *testing.T, binDir, head, secondFact, thirdFact string) {
	t.Helper()
	second := testcmd.Read(filepath.Join(binDir, "prompt-2"))
	third := testcmd.Read(filepath.Join(binDir, "prompt-3"))
	for i, prompt := range []string{second, third} {
		for _, required := range []string{fmt.Sprintf("Current HEAD %q", head), `" M" "README.md"`, "run the full required test suite once", "leave edits unstaged"} {
			if !strings.Contains(prompt, required) {
				t.Errorf("retry %d is missing %q in %q", i+1, required, prompt)
			}
		}
		for _, discovery := range []string{"git status", "git branch --show-current"} {
			if strings.Contains(prompt, discovery) {
				t.Errorf("retry %d repeats %q", i+1, discovery)
			}
		}
	}
	if !strings.Contains(second, secondFact) || !strings.Contains(third, thirdFact) ||
		strings.Contains(second, `"late.md"`) || !strings.Contains(third, `"??" "late.md"`) {
		t.Fatalf("snapshot did not refresh\nsecond %s\nthird %s", second, third)
	}
}

func runRetainedEditQuotaHarness(c testcmd.Command) int {
	prompt := c.Input()
	for attempt := 1; ; attempt++ {
		path := c.File(fmt.Sprintf("prompt-%d", attempt))
		if testcmd.Exists(path) {
			continue
		}
		testcmd.Write(path, prompt)
		switch attempt {
		case 1:
			testcmd.Write("README.md", "retained edit")
		case 2:
			testcmd.Write("late.md", "edit after the first pause")
		default:
			fmt.Printf(`{"type":"result","subtype":"success","structured_output":{"status":"success","prUrl":null,"branch":%q,"summary":"done","files":["README.md","late.md"]}}`+"\n", c.Data[0])
			return 0
		}
		fmt.Println(limitEnvelope)
		return 1
	}
}
