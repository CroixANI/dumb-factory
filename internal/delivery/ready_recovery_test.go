package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
	"dumb-factory/internal/store"
)

func TestRecoverReadyVerifiesOwnershipBeforeWatching(t *testing.T) {
	for _, scenario := range []string{
		"eligible", "draft", "manual", "other author", "ambiguous attribution", "human hold", "stopped",
		"archive", "contended", "closed issue", "mismatched issue", "incomplete", "canceled",
	} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			e := newAuthEnv(t, atReview(t))
			g := e.gh
			g.draft, g.labels = false, []string{"agent:codex"}
			listed := github.OpenPRClaim{
				Repo: "O/R", Number: g.pr, URL: fmt.Sprintf("https://github.com/o/r/pull/%d", g.pr), Issues: []int{g.issue},
			}
			wantError, wantHeld := false, false
			switch scenario {
			case "draft":
				g.draft, wantHeld = true, true
			case "manual":
				g.labels = nil
			case "other author":
				g.author.Login = "someone-else"
			case "ambiguous attribution":
				g.labels = append(g.labels, "agent:claude")
			case "human hold":
				g.labels, wantHeld = append(g.labels, needsHumanReviewLabel), true
			case "stopped":
				g.labels, wantHeld = append(g.labels, automationStoppedLabel), true
			case "archive":
				g.branch = github.ArchiveBranchName(3)
			case "contended":
				g.contenders = []int{g.pr + 1}
			case "closed issue":
				g.issueState = "CLOSED"
			case "mismatched issue":
				listed.Issues[0]++
				wantError = true
			case "incomplete":
				g.fail = func(kind string, _ int) error {
					if kind == "claim" {
						return github.ErrIncomplete
					}
					return nil
				}
				wantError = true
			case "canceled":
				wantError = true
			}
			gh := github.NewClient(func(ctx context.Context, args ...string) (string, error) {
				for _, arg := range args {
					if strings.Contains(arg, "query LaunchVisibility") {
						if scenario == "canceled" {
							cancel()
						}
						return `{"data":{"repository":{"nameWithOwner":"o/r","visibility":"PUBLIC"}}}`, nil
					}
				}
				return e.admissionClient(ctx, args...)
			})
			d := New(Options{Config: e.cfg, Owner: "o", Repo: "r", RepairReady: func(context.Context, int, *PendingReadyPR, readypr.Repair) readypr.Outcome {
				t.Fatal("startup attempted a repair")
				return ""
			}})
			recovered, err := d.recoverReady(ctx, gh, listed)
			if (wantError || wantHeld) != (err != nil) || wantHeld != errors.Is(err, readypr.ErrHeld) {
				t.Fatalf("recovery error = %v", err)
			}
			if scenario != "eligible" {
				if recovered != nil || d.ResumeWatched(e.auth.target) {
					t.Fatal("ineligible or unverified PR acquired registry ownership")
				}
				return
			}
			if recovered == nil || recovered.Issue.Number != g.issue || recovered.Issue.ReopenCount != 2 || !recovered.Issue.PublicApprovalRequired {
				t.Fatalf("recovered = %+v", recovered)
			}
			if !d.ResumeWatched(e.auth.target) || d.registry.acquire(listed.URL) != nil {
				t.Fatal("resume or idle repair could acquire a recovered PR")
			}
			again, err := d.recoverReady(ctx, gh, listed)
			if !errors.Is(err, readypr.ErrHeld) || again != nil {
				t.Fatalf("duplicate recovery = %+v, %v", again, err)
			}
			pending := recovered.Monitor.(*PendingReadyPR)
			snap := github.PRSnapshot{
				URLVerified: true, Number: g.pr, URL: listed.URL, State: "OPEN", SameRepo: true,
				HeadRefName: g.branch, HeadSHA: g.head, BaseRefName: "main", DraftKnown: true, LabelsComplete: true,
			}
			if err := pending.observer.pr.admit(snap, pending.observer.state.expectedHead); err == nil {
				t.Fatal("recovered PR lost the attribution check")
			}
			recovered.Monitor.Finish(readypr.Canceled)
			if d.ResumeWatched(e.auth.target) {
				t.Fatal("shutdown retained recovered registry ownership")
			}
		})
	}
}

func TestRecoveredTraceStartsInWaitingWithFreshUsage(t *testing.T) {
	env := startTeleEnv(t, 1, nil)
	claim := github.PRIssueClaim{IssueNumber: 7, PRURL: testPRURL, HeadRef: "feat/issue-7"}
	tr := env.tele.beginRecovered(claim)
	waitFor(t, "recovered run waiting", func() bool {
		s := env.w.Snapshot()
		return len(s.Active) == 0 && len(s.Waiting) == 1 && s.Waiting[0].PRURL == claim.PRURL
	})
	tr.assignRepairSlot(1)
	tr.finishIssue(ResultMerged)
	r := runForIssue(t, env.runs(), 7)
	if r.Status != store.StatusSucceeded || len(r.Steps) != 1 || r.Steps[0].Slot != 0 ||
		r.Steps[0].StageID != stageIDMergeWait || !r.WaitingSince().IsZero() {
		t.Fatalf("completed recovered run = %+v", r)
	}
}
