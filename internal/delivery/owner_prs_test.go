package delivery

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

type ownerPRCall struct {
	at     time.Time
	failed bool
	prs    []store.OwnerPR
}

type ownerPRLedger struct{ calls []ownerPRCall }

func (l *ownerPRLedger) RecordOwnerPRs(at time.Time, prs []store.OwnerPR) bool {
	l.calls = append(l.calls, ownerPRCall{at: at, prs: prs})
	return true
}

func (l *ownerPRLedger) RecordOwnerPRsFailure(at time.Time) bool {
	l.calls = append(l.calls, ownerPRCall{at: at, failed: true})
	return true
}

func ownerRecords(t *testing.T) (*store.ReviewRecords, string) {
	t.Helper()
	root := t.TempDir()
	lock, err := store.AcquireRepoLock(root, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Release() })
	recs, err := lock.ReviewRecords()
	if err != nil {
		t.Fatal(err)
	}
	return recs, root
}

func openPRFrom(in ResumeInput) github.OpenPR {
	return github.OpenPR{
		Number: in.Record.PR, URL: "https://github.com/o/r/pull/116", Title: "Add X", HeadRef: in.Record.Branch, HeadSHA: in.Candidate.Head,
		BaseRef: "main", Draft: in.Candidate.Evidence.Draft, ViewerAuthored: true, Labels: in.Candidate.Evidence.Labels, Issues: []int{in.Record.Issue},
	}
}

func classify(t *testing.T, rec *store.ReviewRecord, pr github.OpenPR) []store.OwnerPR {
	t.Helper()
	recs, _ := ownerRecords(t)
	if rec != nil {
		stored := *rec
		stored.Revision = 0
		if rec.PreservedFixRef != "" {
			stored.Phase, stored.FixSHA, stored.PreservedFixRef, stored.Effects = store.ReviewPhaseFix, "", "", rec.Effects[:1]
		}
		saved, err := recs.Save(stored)
		if err == nil && rec.PreservedFixRef != "" {
			next := *rec
			next.Revision = saved.Revision
			_, err = recs.Save(next)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return NewOwnerPRCollector(OwnerPROptions{Repo: "o/r", Records: recs, MaxRounds: 3}).ownerPRs([]github.OpenPR{pr})
}

func TestOwnerPRsListOnlyFactoryPRs(t *testing.T) {
	base := github.OpenPR{
		Number: 116, URL: "https://github.com/o/r/pull/116", Title: "Add X", HeadRef: "feat/issue-3-x", HeadSHA: decA, BaseRef: "main",
		Draft: true, ViewerAuthored: true, Labels: []string{"agent:claude", handoffAuto}, Issues: []int{3},
	}
	for _, tc := range []struct {
		name   string
		change func(*github.OpenPR)
		listed bool
		issue  int
		labels []string
	}{
		{name: "stopped", change: func(*github.OpenPR) {}, listed: true, issue: 3, labels: []string{handoffAuto}},
		{name: "needs human review and Ready", change: func(pr *github.OpenPR) {
			pr.Draft, pr.Labels = false, []string{"agent:codex", handoffHold}
		}, listed: true, issue: 3, labels: []string{handoffHold}},
		{name: "both labels", change: func(pr *github.OpenPR) { pr.Labels = append(pr.Labels, handoffHold) }, listed: true, issue: 3, labels: []string{handoffAuto, handoffHold}},
		{name: "archive", change: func(pr *github.OpenPR) { pr.HeadRef = github.ArchiveBranchName(4) }, listed: true, labels: []string{handoffAuto}},
		{name: "issue from the branch", change: func(pr *github.OpenPR) { pr.Issues = nil }, listed: true, issue: 3, labels: []string{handoffAuto}},
		{name: "another author", change: func(pr *github.OpenPR) { pr.ViewerAuthored = false }},
		{name: "fork", change: func(pr *github.OpenPR) { pr.CrossRepository = true }},
		{name: "another repository", change: func(pr *github.OpenPR) { pr.URL = "https://github.com/x/r/pull/116" }},
		{name: "made by a person with the same account", change: func(pr *github.OpenPR) { pr.Labels = []string{handoffAuto} }},
		{name: "Draft without a record", change: func(pr *github.OpenPR) { pr.Labels = []string{"agent:claude"} }},
		{name: "waiting for merge", change: func(pr *github.OpenPR) { pr.Draft, pr.Labels = false, []string{"agent:claude"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := base
			pr.Labels = slices.Clone(base.Labels)
			tc.change(&pr)
			got := classify(t, nil, pr)
			if !tc.listed {
				if len(got) != 0 {
					t.Fatalf("listed %+v", got)
				}
				return
			}
			want := []store.OwnerPR{{Number: 116, URL: pr.URL, Title: "Add X", IssueNumber: tc.issue, Status: store.OwnerPRHumanReview, HoldLabels: tc.labels}}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("got %+v, want %+v with an unknown reason and no resume hint", got, want)
			}
		})
	}
}

func TestOwnerPRHintAgreesWithResume(t *testing.T) {
	atLast := func(t *testing.T) ResumeInput {
		return decisionInput(t, store.ReviewPhaseVerdict, store.ReviewVerdictRequestChanges, 3)
	}
	landed := func(t *testing.T) ResumeInput {
		in := atPush(t)
		moveHead(&in, decF)
		return in
	}
	unstarted := func(t *testing.T) ResumeInput {
		in := atReview(t)
		in.Record.UnstartedReview = true
		return in
	}
	readyAbsent := func(t *testing.T) ResumeInput {
		in := atReady(t)
		in.Record.Effects[1].State = store.ReviewEffectAbsent
		return in
	}
	foreign := func(t *testing.T) ResumeInput {
		in := atFix(t)
		moveHead(&in, decB)
		return in
	}
	for _, tc := range []struct {
		name      string
		base      func(*testing.T) ResumeInput
		stop      escalationReason
		human     bool
		status    store.OwnerPRStatus
		reason    string
		resumable bool
	}{
		{name: "review not started", base: unstarted, status: store.OwnerPRResume, reason: "the review has not started", resumable: true},
		{name: "review interrupted", base: atReview, status: store.OwnerPRResume, reason: "review round 1 did not finish", resumable: true},
		{name: "fix not started", base: atVerdict, status: store.OwnerPRResume, reason: "the fix after review round 1 has not started", resumable: true},
		{name: "fix interrupted", base: atFix, status: store.OwnerPRResume, reason: "the fix after review round 1 did not finish", resumable: true},
		{name: "fix kept locally", base: atPreservedPush, status: store.OwnerPRResume, reason: "the fix after review round 1 did not finish", resumable: true},
		{name: "fix published", base: landed, status: store.OwnerPRResume, reason: "review round 2 has not started", resumable: true},
		{name: "approved", base: atApproval, status: store.OwnerPRResume, reason: "the review approved the PR, but it is still a Draft", resumable: true},
		{name: "Ready not written", base: readyAbsent, status: store.OwnerPRResume, reason: "the review approved the PR, but it is still a Draft", resumable: true},
		{name: "Ready outcome unknown", base: atReady, status: store.OwnerPRHumanReview, reason: reasonNoResume},
		{name: "push outcome unknown", base: atPush, status: store.OwnerPRHumanReview, reason: reasonNoResume},
		{name: "last round spent before the label", base: atLast, status: store.OwnerPRHumanReview, reason: reasonNoResume},
		{name: "foreign commit", base: foreign, status: store.OwnerPRHumanReview, reason: reasonNoResume},
		{name: "round limit", base: atLast, stop: roundsExhausted, status: store.OwnerPRHumanReview, reason: "review limit reached (3/3)"},
		{name: "reviewer failure", base: atReview, stop: reviewerFailed, status: store.OwnerPRHumanReview, reason: "reviewer failed", resumable: true},
		{name: "fix failure", base: atFix, stop: fixFailed, status: store.OwnerPRHumanReview, reason: string(fixFailed), resumable: true},
		{name: "conflict", base: atReview, stop: conflictAmbiguous, status: store.OwnerPRHumanReview, reason: string(conflictAmbiguous)},
		{name: "CI recovery limit", base: atReview, stop: ciExhausted, status: store.OwnerPRHumanReview, reason: string(ciExhausted)},
		{name: "CI blocked", base: atReview, stop: ciBlocked, status: store.OwnerPRHumanReview, reason: "CI is blocked: " + string(ciBlocked)},
		{name: "reviewer failure held by a person too", base: atReview, stop: reviewerFailed, human: true, status: store.OwnerPRHumanReview, reason: "reviewer failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := tc.base(t)
			if tc.stop != "" {
				holdFor(t, tc.stop)(&in)
			}
			if tc.human {
				in.Candidate.Evidence.Labels = append(in.Candidate.Evidence.Labels, handoffHold)
			}
			_, err := DecideResume(in)
			if (err == nil) != tc.resumable {
				t.Fatalf("resume = %v, the case expects resumable = %v", err, tc.resumable)
			}
			got := classify(t, &in.Record, openPRFrom(in))
			if len(got) != 1 || got[0].Status != tc.status || got[0].Reason != tc.reason || got[0].Resumable != tc.resumable || got[0].IssueNumber != 3 {
				t.Errorf("got %+v, want %s %q resumable %v", got, tc.status, tc.reason, tc.resumable)
			}
		})
	}
}

func TestOwnerPRRecordEdges(t *testing.T) {
	held := func(t *testing.T, reason escalationReason) ResumeInput {
		in := atReview(t)
		holdFor(t, reason)(&in)
		return in
	}
	t.Run("label set by a person", func(t *testing.T) {
		in := atReview(t)
		pr := openPRFrom(in)
		pr.Labels = []string{"agent:claude", handoffHold}
		if got := classify(t, &in.Record, pr); len(got) != 1 || got[0].Reason != "" || got[0].Resumable {
			t.Errorf("got %+v, want an unknown reason", got)
		}
	})
	t.Run("label removed by a person", func(t *testing.T) {
		in := held(t, reviewerFailed)
		pr := openPRFrom(in)
		pr.Labels = []string{"agent:claude"}
		if got := classify(t, &in.Record, pr); len(got) != 0 {
			t.Errorf("listed %+v after the label was removed", got)
		}
	})
	t.Run("label never written", func(t *testing.T) {
		in := held(t, reviewerFailed)
		in.Record.Effects = in.Record.Effects[:len(in.Record.Effects)-1]
		pr := openPRFrom(in)
		pr.Labels = []string{"agent:claude"}
		if got := classify(t, &in.Record, pr); len(got) != 1 || got[0].Reason != "reviewer failed" || got[0].Resumable {
			t.Errorf("got %+v, want the recorded stop", got)
		}
	})
	t.Run("record of another branch", func(t *testing.T) {
		in := held(t, reviewerFailed)
		pr := openPRFrom(in)
		pr.HeadRef = "feat/issue-3-other"
		if got := classify(t, &in.Record, pr); len(got) != 1 || got[0].Reason != "" || got[0].Resumable {
			t.Errorf("got %+v, want an unknown reason", got)
		}
	})
	t.Run("unreadable record", func(t *testing.T) {
		in := atReview(t)
		recs, root := ownerRecords(t)
		in.Record.Revision = 0
		if _, err := recs.Save(in.Record); err != nil {
			t.Fatal(err)
		}
		err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err == nil && filepath.Base(filepath.Dir(path)) == store.ReviewRecordsDirName && !d.IsDir() {
				return os.WriteFile(path, []byte("{"), 0o600)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		got := NewOwnerPRCollector(OwnerPROptions{Repo: "o/r", Records: recs, MaxRounds: 3}).ownerPRs([]github.OpenPR{openPRFrom(in)})
		if len(got) != 1 || got[0].Reason != reasonRecordUnreadable || got[0].Resumable || got[0].Status != store.OwnerPRHumanReview {
			t.Errorf("got %+v, want an unreadable record without a resume hint", got)
		}
	})
}

func TestOwnerPRCollectorReads(t *testing.T) {
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	ledger, reads := &ownerPRLedger{}, 0
	var readErr error
	detailed := true
	c := NewOwnerPRCollector(OwnerPROptions{
		Repo: "o/r", Ledger: ledger, MaxRounds: 3, Now: func() time.Time { return now }, Logger: discardLogger(),
		List: func(context.Context) (github.OpenPRList, error) {
			reads++
			if readErr != nil {
				return github.OpenPRList{}, readErr
			}
			list := github.OpenPRList{Claims: []github.OpenPRClaim{{Number: 116}}}
			if detailed {
				list.PRs = []github.OpenPR{{Number: 116, URL: "https://github.com/o/r/pull/116", HeadRef: "feat/issue-3-x", ViewerAuthored: true, Labels: []string{"agent:claude", handoffAuto}}}
			}
			return list, nil
		},
	})
	last := func(want int, failed bool) {
		t.Helper()
		if reads != want || len(ledger.calls) != want || want > 0 && (ledger.calls[want-1].failed != failed || !ledger.calls[want-1].at.Equal(now)) {
			t.Fatalf("reads = %d, records = %+v; want %d reads, last failed = %v", reads, ledger.calls, want, failed)
		}
	}
	c.Refresh(context.Background())
	last(0, false)
	if claims, err := c.Claims(context.Background()); err != nil || len(claims) != 1 {
		t.Fatalf("claims = %v, %v", claims, err)
	}
	last(1, false)
	if len(ledger.calls[0].prs) != 1 {
		t.Fatalf("recorded %+v", ledger.calls[0].prs)
	}
	now = now.Add(ownerPRsMaxAge)
	c.Refresh(context.Background())
	last(2, false)
	c.Refresh(context.Background())
	last(2, false)

	now, detailed = now.Add(ownerPRsMaxAge), false
	if claims, err := c.Claims(context.Background()); err != nil || len(claims) != 1 {
		t.Fatalf("claims without details = %v, %v", claims, err)
	}
	last(3, true)
	now, readErr = now.Add(ownerPRsMaxAge), errors.New("offline")
	c.Refresh(context.Background())
	last(4, true)
	now, readErr = now.Add(ownerPRsMaxAge), github.ErrRateLimited
	c.Refresh(context.Background())
	last(5, true)
	failedAt := now
	now = now.Add(rateLimitBackoff - time.Second)
	c.Refresh(context.Background())
	if reads != 5 {
		t.Fatalf("read again %s after a rate limit", now.Sub(failedAt))
	}
	readErr, detailed = nil, true
	c.Final()
	last(6, false)

	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	now = now.Add(time.Hour)
	c.Refresh(stopped)
	if _, err := c.Claims(stopped); err != nil || len(ledger.calls) != 6 {
		t.Errorf("a cancelled read changed the list: %v, %d records", err, len(ledger.calls))
	}
}

func TestOwnerPRCollectorWithoutTelemetryOnlyReadsClaims(t *testing.T) {
	reads := 0
	c := NewOwnerPRCollector(OwnerPROptions{Repo: "o/r", List: func(context.Context) (github.OpenPRList, error) {
		reads++
		return github.OpenPRList{Claims: []github.OpenPRClaim{{Number: 1}}, PRs: []github.OpenPR{}}, nil
	}})
	c.Refresh(context.Background())
	c.Final()
	if claims, err := c.Claims(context.Background()); err != nil || len(claims) != 1 || reads != 1 {
		t.Errorf("claims = %v, %v after %d reads", claims, err, reads)
	}
}

func TestStopsRecordTheirReasonInTheRun(t *testing.T) {
	env := startTeleEnv(t, 1, nil)
	loop := func(issue, rounds int, rev *fakeReviewer) {
		tr := env.tele.beginIssue(1, &github.Issue{Number: issue})
		if got := newTestLoop(t, rounds, rev, successCoder(), &fakeGH{}).run(withTrace(context.Background(), tr)); got != reviewEscalated {
			t.Fatalf("outcome = %v, want escalated", got)
		}
		tr.finish(store.StatusEscalated, store.StageReviewing, "")
	}
	loop(1, 2, &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), requestChanges()}})
	loop(2, 3, &fakeReviewer{results: []*runner.ReviewResult{nil}, errs: []error{errors.New("boom")}})
	gh := &fakeGH{}
	tr := env.tele.beginIssue(1, &github.Issue{Number: 3})
	escalateConflict(withTrace(context.Background(), tr), discardLogger(), "o/r", testPRURL, conflictAmbiguous, gh.comment, gh.addLabel)
	tr.finish(store.StatusEscalated, store.StageReviewing, "")
	runs := env.runs()
	for issue, want := range map[int]string{1: "review limit reached (2/2)", 2: "reviewer failed", 3: string(conflictAmbiguous)} {
		if got := runForIssue(t, runs, issue).EscalationReason; got != want {
			t.Errorf("issue %d reason = %q, want %q", issue, got, want)
		}
	}
}
