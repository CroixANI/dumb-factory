package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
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
		t.Run("max_open_issue_prs "+strconv.Itoa(limit), func(t *testing.T) {
			dir := t.TempDir()
			writeOnceFixtures(t, dir, 1)
			setOpenIssuePRLimit(t, dir, limit)
			testcmd.Install(t, filepath.Join(dir, "gh"), "owner-prs-gh")
			response := filepath.Join(dir, "events.prs")
			run := func() (store.FactoryState, string) {
				t.Helper()
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				cmd := onceCLICommand(ctx, dir, "empty", "--once")
				if out, err := cmd.CombinedOutput(); cmd.ProcessState == nil {
					t.Fatalf("factory did not run: %v\n%s", err, out)
				}
				st, err := store.Open(dir, "o", "r")
				if err != nil {
					t.Fatal(err)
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
			state, page := run()
			if o := state.OwnerPRs; o == nil || o.FailedAt != nil || len(o.PRs) != 1 || o.PRs[0].Number != 20 || o.PRs[0].IssueNumber != 9 {
				t.Fatalf("state.json = %+v, want PR 20", o)
			}
			if !strings.Contains(page, `data-owner-pr="20"`) || !strings.Contains(page, "1 PR needs you") {
				t.Error("the offline report does not show the PR")
			}
			if err := os.Remove(response); err != nil {
				t.Fatal(err)
			}
			state, page = run()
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
			state, page = run()
			if o := state.OwnerPRs; o == nil || o.FailedAt != nil || len(o.PRs) != 0 || strings.Contains(page, "data-owner-pr=") {
				t.Errorf("state.json after the PR was closed = %+v, want an empty list", o)
			}
		})
	}
}
