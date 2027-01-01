package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"dumb-factory/internal/dashboard"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

func ownerPRsGitHub(c testcmd.Command) int {
	if !strings.Contains(strings.Join(c.Args, " "), "pullRequests(states: OPEN") {
		return onceGitHub(c)
	}
	path := os.Getenv("EVENTS") + ".prs"
	if testcmd.Exists(path + "-blocked") {
		testcmd.Append(path+"-waiting", "read\n")
		time.Sleep(time.Minute)
		return 1
	}
	if !testcmd.Exists(path) {
		return 1
	}
	fmt.Println(testcmd.Read(path))
	return 0
}

func TestCLIShowsPRsThatNeedTheOwner(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux XDG paths")
	}
	listed, err := os.ReadFile(filepath.Join("internal", "github", "testdata", "open-prs-detailed.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, limit := range []int{0, 2} {
		limit := limit
		t.Run("max_open_issue_prs "+strconv.Itoa(limit), func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeOnceFixtures(t, dir, 1)
			setOpenIssuePRLimit(t, dir, limit)
			testcmd.Install(t, filepath.Join(dir, "gh"), "owner-prs-gh")
			response := filepath.Join(dir, "events.prs")
			st, err := store.Open(dir, "o", "r")
			if err != nil {
				t.Fatal(err)
			}
			run := func(listed int, failed bool) (store.FactoryState, string) {
				t.Helper()
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				if limit == 0 {
					cmd := onceCLICommand(ctx, dir, "empty", "--once")
					if out, err := cmd.CombinedOutput(); cmd.ProcessState == nil {
						t.Fatalf("factory did not run: %v\n%s", err, out)
					}
				} else {
					cmd, output := startOwnerPRsCLI(ctx, t, dir)
					waitForResumeE2E(t, "the live list", func() bool {
						state, err := st.ReadState()
						return err == nil && state.PID == cmd.Process.Pid && state.Status == store.ProcessRunning && state.OwnerPRs != nil &&
							state.OwnerPRs.ObservedAt != nil && state.OwnerPRs.ObservedAt.After(state.StartedAt) != failed &&
							len(state.OwnerPRs.PRs) == listed && (state.OwnerPRs.FailedAt != nil) == failed
					})
					if err := cmd.Process.Signal(os.Interrupt); err != nil {
						t.Fatal(err)
					}
					if err := cmd.Wait(); err != nil {
						t.Fatalf("exit: %v\n%s", err, output.text())
					}
				}
				state, err := st.ReadState()
				if err != nil {
					t.Fatal(err)
				}
				page, err := os.ReadFile(dashboard.Path(st.Dir()))
				if err != nil {
					t.Fatal(err)
				}
				return state, string(page)
			}
			if err := os.WriteFile(response, listed, 0o600); err != nil {
				t.Fatal(err)
			}
			state, page := run(1, false)
			if o := state.OwnerPRs; o == nil || o.FailedAt != nil || len(o.PRs) != 1 || o.PRs[0].Number != 20 || o.PRs[0].IssueNumber != 9 {
				t.Fatalf("state.json = %+v, want PR 20", o)
			}
			if !strings.Contains(page, `data-owner-pr="20"`) || !strings.Contains(page, "1 PR needs you") {
				t.Error("the offline report does not show the PR")
			}
			if err := os.Remove(response); err != nil {
				t.Fatal(err)
			}
			state, page = run(1, true)
			if o := state.OwnerPRs; o == nil || o.FailedAt == nil || len(o.PRs) != 1 {
				t.Fatalf("state.json after a restart without GitHub = %+v, want the old list with the failure", o)
			}
			if !strings.Contains(page, `data-owner-pr="20"`) || !strings.Contains(page, "the list can be out of date") {
				t.Error("the offline report does not mark the old list")
			}
			closed := `{"data":{"repository":{"pullRequests":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}`
			if err := os.WriteFile(response, []byte(closed), 0o600); err != nil {
				t.Fatal(err)
			}
			state, page = run(0, false)
			if o := state.OwnerPRs; o == nil || o.FailedAt != nil || len(o.PRs) != 0 || strings.Contains(page, "data-owner-pr=") {
				t.Errorf("state.json after the PR was closed = %+v, want an empty list", o)
			}
		})
	}
}

func TestCLIKeepsADraftWithoutAReviewer(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux XDG paths")
	}
	listed, err := os.ReadFile(filepath.Join("internal", "github", "testdata", "open-prs-detailed.json"))
	if err != nil {
		t.Fatal(err)
	}
	dir, head := t.TempDir(), strings.Repeat("a", 40)
	writeOnceFixtures(t, dir, 1)
	testcmd.Install(t, filepath.Join(dir, "gh"), "owner-prs-gh")
	draft := strings.NewReplacer(`,{"name":"automation-stopped"}`, "", `"headRefOid":"abc"`, `"headRefOid":"`+head+`"`).Replace(string(listed))
	if err := os.WriteFile(filepath.Join(dir, "events.prs"), []byte(draft), 0o600); err != nil {
		t.Fatal(err)
	}
	lock, err := store.AcquireRepoLock(dir, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	records, err := lock.ReviewRecords()
	if err == nil {
		_, err = records.Save(store.ReviewRecord{
			Repository: "o/r", Issue: 9, PR: 20, Branch: "feat/issue-9-x", HeadSHA: head, Round: 1, MaxRounds: 3,
			Phase: store.ReviewPhaseReview, Coverage: store.ReviewCoverageIntentsV1, Interim: true, UnstartedReview: true,
		})
	}
	if err := errors.Join(err, lock.Release()); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(dir, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	for _, start := range []string{"first start", "restart"} {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		out, err := onceCLICommand(ctx, dir, "empty", "--once").CombinedOutput()
		cancel()
		if err != nil {
			t.Fatalf("%s: %v\n%s", start, err, out)
		}
		state, err := st.ReadState()
		if err != nil {
			t.Fatal(err)
		}
		if o := state.OwnerPRs; o == nil || o.FailedAt != nil || len(o.PRs) != 1 || o.PRs[0].Number != 20 || o.PRs[0].IssueNumber != 9 ||
			o.PRs[0].Status != store.OwnerPRHumanReview || o.PRs[0].Resumable || !strings.Contains(o.PRs[0].Reason, "a resume does not apply") {
			t.Fatalf("%s: state.json = %+v, want Draft 20 without a command\n%s", start, o, out)
		}
		page, err := os.ReadFile(dashboard.Path(st.Dir()))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(page), `data-owner-pr="20"`) || strings.Contains(string(page), "resume --pr") {
			t.Errorf("%s: the offline report does not show the Draft without a command", start)
		}
	}
}

func startOwnerPRsCLI(ctx context.Context, t *testing.T, dir string, args ...string) (*exec.Cmd, *syncBuffer) {
	t.Helper()
	cmd, output := onceCLICommand(ctx, dir, "empty", args...), &syncBuffer{}
	cmd.Stdout, cmd.Stderr, cmd.WaitDelay = output, output, 2*time.Second
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	return cmd, output
}

func TestSecondSignalStopsTheFinalPRRead(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux XDG paths")
	}
	for _, args := range [][]string{{"--once"}, nil} {
		t.Run(strings.Join(append([]string{"factory"}, args...), " "), func(t *testing.T) {
			dir := t.TempDir()
			writeOnceFixtures(t, dir, 1)
			testcmd.Install(t, filepath.Join(dir, "gh"), "owner-prs-gh")
			testcmd.Write(filepath.Join(dir, "events.prs-blocked"), "")
			waitForRead := func(what, want string) {
				t.Helper()
				path := filepath.Join(dir, "events.prs-waiting")
				waitForResumeE2E(t, what, func() bool { return testcmd.Exists(path) && testcmd.Read(path) == want })
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			cmd, output := startOwnerPRsCLI(ctx, t, dir, args...)
			waitForRead("the blocked discovery", "read\n")
			if err := cmd.Process.Signal(os.Interrupt); err != nil {
				t.Fatal(err)
			}
			waitForRead("the blocked final read", "read\nread\n")
			lock, err := store.AcquireRepoLock(dir, "o", "r")
			if lock != nil {
				_ = lock.Release()
			}
			if !errors.Is(err, store.ErrRepoLocked) {
				t.Fatalf("the factory released its lock before the final read ended: %v", err)
			}
			forced := time.Now()
			if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			_ = cmd.Wait()
			if took := time.Since(forced); took > 5*time.Second || cmd.ProcessState.ExitCode() != exitFailure {
				t.Fatalf("exit %d after %s, want %d at once\n%s", cmd.ProcessState.ExitCode(), took, exitFailure, output.text())
			}
			requireCLIText(t, output.text(), shutdownForcedMessage)
			if args != nil {
				requireCLIText(t, finalCLILine(t, output.text()), "shutdown=forced", "exit_code=1", "level=ERROR")
			}
			if lock, err = store.AcquireRepoLock(dir, "o", "r"); err != nil {
				t.Fatalf("the stopped factory keeps its lock: %v", err)
			}
			if err := lock.Release(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
