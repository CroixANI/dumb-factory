package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/github"
)

func readyResumeSnapshot(p *PreparedResume, head string) github.PRSnapshot {
	return github.PRSnapshot{
		Number: p.auth.target.PR, URL: p.PRURL, URLVerified: true, State: "OPEN",
		HeadRefName: p.auth.binding().branch, HeadSHA: head, BaseRefName: "main", SameRepo: true,
		Mergeable: github.MergeableConflicting, DraftKnown: true, LabelsComplete: true, Labels: []string{"agent:claude"},
	}
}

func reserveResumeFixture(t *testing.T, e *authEnv) *PreparedResume {
	t.Helper()
	d := New(Options{Config: e.cfg, Owner: "o", Repo: "r", ReviewRecords: e.recs, Logger: discardLogger()})
	p, err := d.prepareResume(context.Background(), github.NewClient(e.admissionClient), e.auth.target)
	if err != nil || !p.Reserve() {
		t.Fatalf("prepare and reserve = %v", err)
	}
	t.Cleanup(p.Release)
	return p
}

func TestResumedConflictClaimCheckWaitsForVerifiedTerminalState(t *testing.T) {
	for _, tc := range []struct {
		name, terminal string
		want           monitorOutcome
		reads, waits   int
	}{
		{"missing from open listing after merge", "MERGED", monitorMerged, 2, 1},
		{"missing from open listing after close", "CLOSED", monitorClosed, 2, 1},
		{"transient read failure", "MERGED", monitorMerged, 2, 1},
		{"canceled during claim", "", monitorCanceled, 1, 0},
		{"exclusive claim lost", "OPEN", monitorEscalated, 2, 0},
		{"issue closed after open PR listing", "MERGED", monitorMerged, 3, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newAuthEnv(t, atReview(t))
			p := reserveResumeFixture(t, e)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			reads, waits, claims := 0, 0, 0
			e.gh.fail = func(kind string, _ int) error {
				if kind == "claim-issue" && tc.name == "issue closed after open PR listing" {
					e.gh.issueState = "CLOSED"
				}
				if kind != "claim" {
					return nil
				}
				claims++
				switch tc.name {
				case "canceled during claim":
					cancel()
					return ctx.Err()
				case "transient read failure":
					return errors.New("temporary upstream failure")
				case "exclusive claim lost":
					e.gh.contenders = []int{118}
				case "issue closed after open PR listing":
					// The first query still sees the open PR.
				default:
					e.gh.state = tc.terminal
				}
				return nil
			}
			p.d.repair.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
				reads++
				snap := readyResumeSnapshot(p, e.auth.target.Head)
				if reads > 1 {
					snap.State = tc.terminal
				}
				return snap, nil
			}
			p.d.repair.prepare = func(context.Context, int, string) (string, string, func(), error) {
				t.Fatal("repair started without a verified issue claim")
				return "", "", nil, nil
			}
			writes := prWrites{comment: func(context.Context, string, string, string) error {
				t.Fatal("posted an escalation without a verified issue claim")
				return nil
			}}
			m := p.mergeMonitor(ResumeResult{Target: e.auth.target}, discardLogger(), writes)
			m.sleep = func(context.Context, time.Duration) error {
				waits++
				if waits > 1 {
					t.Fatal("repeated the query after the verified terminal snapshot")
				}
				return nil
			}
			if got := m.run(ctx); got != tc.want {
				t.Fatalf("monitor = %s, want %s", got, tc.want)
			}
			if waits != tc.waits || reads != tc.reads || claims != 1 {
				t.Fatalf("reads = %d, claim checks = %d, waits = %d", reads, claims, waits)
			}
		})
	}
}

func TestResumedConflictEscalationRequiresFreshPinnedEvidence(t *testing.T) {
	for _, tc := range []struct {
		name        string
		change      func(*github.PRSnapshot)
		changeClaim bool
		want        string
	}{
		{name: "verified external head", want: "comment,label"},
		{name: "ownership changed", changeClaim: true},
		{name: "branch mismatch", change: func(s *github.PRSnapshot) { s.HeadRefName = "someone-else" }},
		{name: "foreign repository", change: func(s *github.PRSnapshot) { s.SameRepo = false }},
		{name: "unverified PR URL", change: func(s *github.PRSnapshot) { s.URL = "https://github.com/o/r/pull/42" }},
		{name: "human hold added", change: func(s *github.PRSnapshot) { s.Labels = append(s.Labels, needsHumanReviewLabel) }, want: "comment"},
		{name: "head moved again", change: func(s *github.PRSnapshot) { s.HeadSHA = strings.Repeat("3", 40) }, want: "comment"},
		{name: "conflict resolved", change: func(s *github.PRSnapshot) { s.Mergeable = github.MergeableClean }, want: "comment"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newAuthEnv(t, atReview(t))
			p := reserveResumeFixture(t, e)
			head := strings.Repeat("b", 40)
			e.gh.head = head
			if tc.changeClaim {
				e.gh.contenders = []int{118}
			}
			var events []string
			p.d.repair.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
				snap := readyResumeSnapshot(p, head)
				if tc.change != nil && (len(events) > 0 || tc.want == "") {
					tc.change(&snap)
				}
				return snap, nil
			}
			writes := prWrites{
				comment: func(_ context.Context, repo, url, body string) error {
					if repo != "o/r" || url != p.PRURL || !strings.Contains(body, string(conflictUnsafe)) {
						t.Fatalf("unsafe escalation target or reason: %s %s %s", repo, url, body)
					}
					events = append(events, "comment")
					return nil
				},
				addLabel: func(ctx context.Context, repo, url, label string, guard func(context.Context) error) error {
					if repo != "o/r" || url != p.PRURL || label != automationStoppedLabel {
						return fmt.Errorf("unexpected label operation: %s %s %s", repo, url, label)
					}
					if err := guard(ctx); err != nil {
						return err
					}
					events = append(events, "label")
					return nil
				},
			}
			m := p.mergeMonitor(ResumeResult{Target: e.auth.target}, discardLogger(), writes)
			if got := m.run(context.Background()); got != monitorEscalated {
				t.Fatalf("monitor = %s", got)
			}
			if got := strings.Join(events, ","); got != tc.want {
				t.Fatalf("writes = %q, want %q", got, tc.want)
			}
		})
	}
}
