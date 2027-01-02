package delivery

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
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
	if n := len(l.calls); n > 0 && !l.calls[n-1].failed && l.calls[n-1].at.Equal(at) {
		l.calls = l.calls[:n-1]
	}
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

func saveOwnerRecord(t *testing.T, recs *store.ReviewRecords, rec store.ReviewRecord) {
	t.Helper()
	stored := rec
	stored.Revision = 0
	if rec.PreservedFixRef != "" {
		stored.Phase, stored.FixSHA, stored.PreservedFixRef, stored.Effects = store.ReviewPhaseFix, "", "", rec.Effects[:1]
	}
	if rec.ResumedApproval {
		stored.ResumedApproval, stored.Effects = false, slices.Clone(rec.Effects)
		stored.Effects[0].State, stored.Effects[0].CommentID = store.ReviewEffectAbsent, ""
	}
	saved, err := recs.Save(stored)
	if err == nil && rec.ResumedApproval {
		saved, err = recs.DispatchReviewComment(context.Background(), saved, rec.Effects[0].Key, func() error { return nil }, func() {})
	}
	if err == nil && (rec.PreservedFixRef != "" || rec.ResumedApproval) {
		rec.Revision, rec.UpdatedAt = saved.Revision, saved.UpdatedAt
		_, err = recs.Save(rec)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func collectOwnerPRs(opts OwnerPROptions, pr github.OpenPR) []store.OwnerPR {
	ledger := &ownerPRLedger{}
	opts.Repo, opts.Ledger, opts.Logger = "o/r", ledger, discardLogger()
	opts.List = func(context.Context) (github.OpenPRList, error) {
		return github.OpenPRList{PRs: []github.OpenPR{pr}}, nil
	}
	NewOwnerPRCollector(opts).Final(context.Background())
	return ledger.calls[len(ledger.calls)-1].prs
}

func classify(t *testing.T, rec *store.ReviewRecord, pr github.OpenPR) []store.OwnerPR {
	t.Helper()
	recs, _ := ownerRecords(t)
	if rec != nil {
		saveOwnerRecord(t, recs, *rec)
	}
	return collectOwnerPRs(OwnerPROptions{
		Records: recs, MaxRounds: 3,
		History: func(context.Context, string, int, string) (github.PRHistory, error) {
			return github.PRHistory{Viewer: "bot"}, nil
		},
		Resume: func(context.Context, ResumeTarget) error { return resumeRefuse(ResumeRefusedHandoff, "not proven") },
	}, pr)
}

type ownerEnv struct {
	*authEnv
	d *Delivery
}

func newOwnerEnv(t *testing.T, in ResumeInput, maxRounds int) ownerEnv {
	t.Helper()
	rec := in.Record
	in.Record.Revision = 0
	e := newAuthEnv(t, in)
	if rec.Revision > 0 {
		saveOwnerRecord(t, e.recs, rec)
	}
	return newOwnerEnvFrom(e, maxRounds)
}

func newOwnerEnvFrom(e *authEnv, maxRounds int) ownerEnv {
	if e.cfg.Reviewer.MaxRounds = maxRounds; maxRounds <= 0 {
		e.cfg.Reviewer = nil
	}
	return ownerEnv{authEnv: e, d: New(Options{Config: e.cfg, Owner: "o", Repo: "r", ReviewRecords: e.recs, Logger: discardLogger()})}
}

func (e ownerEnv) resume(ctx context.Context, target ResumeTarget) error {
	_, err := e.d.prepareResume(ctx, github.NewClient(e.admissionClient), target)
	return err
}

func (e ownerEnv) listed() github.OpenPR {
	g := e.gh
	return github.OpenPR{
		Number: g.pr, URL: "https://github.com/o/r/pull/116", Title: "Add X", HeadRef: g.branch, HeadSHA: g.head, BaseRef: "main", BaseSHA: g.base,
		Draft: g.draft, ViewerAuthored: true, Labels: slices.Clone(g.labels), Issues: slices.Clone(g.refs), Mergeable: g.mergeable,
	}
}

func (e ownerEnv) options() OwnerPROptions {
	maxRounds := 0
	if e.cfg.Reviewer.Enabled() {
		maxRounds = e.cfg.Reviewer.EffectiveMaxRounds()
	}
	return OwnerPROptions{Records: e.recs, MaxRounds: maxRounds, History: github.NewClient(e.admissionClient).FetchPRHistory, Resume: e.resume}
}

func (e ownerEnv) collect(t *testing.T) store.OwnerPR {
	t.Helper()
	pr := e.listed()
	resumeErr := e.resume(context.Background(), ResumeTarget{Repo: "o/r", PR: pr.Number, Head: pr.HeadSHA})
	got := collectOwnerPRs(e.options(), pr)
	if len(got) != 1 {
		t.Fatalf("listed %+v, want one PR", got)
	}
	if got[0].Resumable != (resumeErr == nil) {
		t.Errorf("the hint says resumable = %v, but resume answers %v", got[0].Resumable, resumeErr)
	}
	return got[0]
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
			if len(got) == 1 {
				want[0].Evidence, want[0].CheckedAt = got[0].Evidence, got[0].CheckedAt
			}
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
	resumedApproval := func(t *testing.T) ResumeInput {
		in := atApproval(t)
		in.Record.ResumedApproval = true
		return in
	}
	provenApproval := func(t *testing.T) ResumeInput {
		in := atApproval(t)
		in.Record.Verdict.BaseSHA, in.Candidate.Evidence.BaseSHA = decG, decG
		return in
	}
	repairedApproval := func(t *testing.T) ResumeInput {
		in := provenApproval(t)
		in.Record.Coverage, in.Record.Effects = store.ReviewCoverageNone, nil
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
		{name: "approved by a resumed review", base: resumedApproval, status: store.OwnerPRResume, reason: "the review approved the PR, but it is still a Draft", resumable: true},
		{name: "approved without a resume", base: atApproval, status: store.OwnerPRHumanReview, reason: reasonNoResume},
		{name: "approved on the recorded base", base: provenApproval, status: store.OwnerPRHumanReview, reason: "the review approved the PR, but it is still a Draft"},
		{name: "approved after a repair", base: repairedApproval, status: store.OwnerPRHumanReview, reason: reasonNoResume},
		{name: "Ready not written", base: readyAbsent, status: store.OwnerPRHumanReview, reason: reasonNoResume},
		{name: "Ready outcome unknown", base: atReady, status: store.OwnerPRHumanReview, reason: reasonNoResume},
		{name: "push outcome unknown", base: atPush, status: store.OwnerPRHumanReview, reason: reasonNoResume},
		{name: "last round spent before the label", base: atLast, status: store.OwnerPRHumanReview, reason: reasonNoResume},
		{name: "foreign commit", base: foreign, status: store.OwnerPRHumanReview, reason: reasonNoResume},
		{name: "round limit", base: atLast, stop: roundsExhausted, status: store.OwnerPRHumanReview, reason: "review limit reached (3/3)"},
		{name: "reviewer failure", base: atReview, stop: reviewerFailed, status: store.OwnerPRHumanReview, reason: "reviewer failed", resumable: true},
		{name: "rejected reviewer answer", base: atReview, stop: reviewerRejected, status: store.OwnerPRHumanReview, reason: "reviewer answer rejected", resumable: true},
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
			got := newOwnerEnv(t, in, 3).collect(t)
			if got.Status != tc.status || got.Reason != tc.reason || got.Resumable != tc.resumable || got.IssueNumber != 3 {
				t.Errorf("got %+v, want %s %q resumable %v", got, tc.status, tc.reason, tc.resumable)
			}
		})
	}
}

func TestOwnerPRNamesAnApprovalOnlyWhileItStands(t *testing.T) {
	for _, tc := range []struct {
		name     string
		change   func(in *ResumeInput, pr *github.OpenPR)
		approved bool
	}{
		{"unchanged", func(*ResumeInput, *github.OpenPR) {}, true},
		{"reviewed base moved", func(_ *ResumeInput, pr *github.OpenPR) { pr.BaseSHA = decB }, false},
		{"retargeted at the same base commit", func(_ *ResumeInput, pr *github.OpenPR) { pr.BaseRef = "release" }, false},
		{"no recorded base", func(in *ResumeInput, _ *github.OpenPR) { in.Record.Verdict.BaseSHA = "" }, false},
		{"no base anywhere", func(in *ResumeInput, pr *github.OpenPR) { in.Record.Verdict.BaseSHA, pr.BaseSHA = "", "" }, false},
		{"head moved", func(_ *ResumeInput, pr *github.OpenPR) { pr.HeadSHA = decB }, false},
		{"conflicting", func(_ *ResumeInput, pr *github.OpenPR) { pr.Mergeable = github.MergeableConflicting }, false},
		{"held", func(_ *ResumeInput, pr *github.OpenPR) { pr.Labels = append(pr.Labels, handoffHold) }, false},
		{"comment unproven", func(in *ResumeInput, _ *github.OpenPR) {
			in.Record.Effects[0].State, in.Record.Effects[0].CommentID = store.ReviewEffectPending, ""
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := atApproval(t)
			pr := openPRFrom(in)
			in.Record.Verdict.BaseSHA, pr.BaseSHA = decG, decG
			tc.change(&in, &pr)
			got := classify(t, &in.Record, pr)
			if len(got) != 1 || got[0].Approved != tc.approved || got[0].Resumable || got[0].Status != store.OwnerPRHumanReview {
				t.Fatalf("got %+v, want approved %v without a resume", got, tc.approved)
			}
			if (got[0].Reason == "the review approved the PR, but it is still a Draft") != tc.approved {
				t.Errorf("reason = %q", got[0].Reason)
			}
		})
	}
}

func TestOwnerPRHintCoversEveryResumeCheckpoint(t *testing.T) {
	heldPush := func(head string) func(*testing.T) ResumeInput {
		return func(t *testing.T) ResumeInput {
			in := atPush(t)
			holdFor(t, pushFailed)(&in)
			moveHead(&in, head)
			return in
		}
	}
	at := func(build func(*testing.T, string) ResumeInput) func(*testing.T) ResumeInput {
		return func(t *testing.T) ResumeInput { return build(t, decA) }
	}
	commentPending := func(t *testing.T) ResumeInput {
		in := atVerdict(t)
		in.Record.Effects[0].State, in.Record.Effects[0].CommentID = store.ReviewEffectPending, ""
		in.History.Comments = nil
		return in
	}
	commentAbsent := func(t *testing.T) ResumeInput {
		in := commentPending(t)
		in.Record.Effects[0].State = store.ReviewEffectAbsent
		return in
	}
	approvedLate := func(t *testing.T) ResumeInput {
		in := decisionInput(t, store.ReviewPhaseVerdict, store.ReviewVerdictApprove, 2)
		in.Record.Effects[0].State, in.Record.Effects[0].CommentID = store.ReviewEffectAbsent, ""
		in.History.Comments = nil
		return in
	}
	movedBase := func(t *testing.T) ResumeInput {
		in := atVerdict(t)
		reviewedBy(t, &in, runner.ProviderAntigravity, decG)
		in.Candidate.Evidence.BaseSHA = decB
		return in
	}
	for _, tc := range []struct {
		name      string
		base      func(*testing.T) ResumeInput
		stop      escalationReason
		change    func(*authGH)
		maxRounds int
		reason    string
		resumable bool
	}{
		{name: "a push that landed although it was reported as failed", base: heldPush(decF), maxRounds: 3, reason: string(pushFailed), resumable: true},
		{name: "a foreign commit after a failed push", base: heldPush(decB), maxRounds: 3, reason: string(pushFailed)},
		{name: "a push that did not land", base: heldPush(decA), maxRounds: 3, reason: string(pushFailed)},
		{name: "a reviewer verdict saved without its comment", base: at(verdictSavedWithoutIntent(store.ReviewVerdictApprove)), maxRounds: 3, reason: "reviewer failed", resumable: true},
		{name: "a reviewer stop in a later round", base: at(reviewerStopAt(2)), maxRounds: 3, reason: "reviewer failed", resumable: true},
		{name: "a reviewer stop beyond a reduced limit", base: at(reviewerStopAt(2)), maxRounds: 1, reason: "reviewer failed"},
		{name: "no reviewer", base: atReview, stop: reviewerFailed, reason: "reviewer failed"},
		{name: "a hold on a Ready PR", base: atReview, stop: reviewerFailed, maxRounds: 3, change: func(g *authGH) { g.draft = false }, reason: "reviewer failed"},
		{name: "a hold on a PR with conflicts", base: atReview, stop: reviewerFailed, maxRounds: 3, change: func(g *authGH) { g.mergeable = github.MergeableConflicting }, reason: "reviewer failed"},
		{name: "a closed issue", base: atReview, stop: reviewerFailed, maxRounds: 3, change: func(g *authGH) { g.issueState = "CLOSED" }, reason: "reviewer failed"},
		{name: "a comment of a person after the stop", base: atReview, stop: reviewerFailed, maxRounds: 3, change: func(g *authGH) {
			g.comments = append(g.comments, legacyComment(30, handoffMe, "wait"))
		}, reason: "reviewer failed"},
		{name: "a drained approval beyond a reduced limit", base: approvedLate, maxRounds: 1, reason: reasonNoResume},
		{name: "a drained approval within the limit", base: approvedLate, maxRounds: 2, reason: "the review approved the PR, but it is still a Draft", resumable: true},
		{name: "a drained review without a reviewer", base: atReview, reason: reasonNoResume},
		{name: "a drained verdict whose comment was not posted", base: commentAbsent, maxRounds: 3, reason: "the fix after review round 1 has not started", resumable: true},
		{name: "a drained verdict whose comment is unproven", base: commentPending, maxRounds: 3, reason: reasonNoResume},
		{name: "a drained verdict of another base", base: movedBase, maxRounds: 3, reason: reasonNoResume},
		{name: "a drained PR with conflicts", base: atReview, maxRounds: 3, change: func(g *authGH) { g.mergeable = github.MergeableConflicting }, reason: reasonNoResume},
		{name: "a drained PR with a review request", base: atReview, maxRounds: 3, change: func(g *authGH) {
			g.reviewRequests = []github.PRReviewer{{Type: "User", Name: "person"}}
		}, reason: reasonNoResume},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := tc.base(t)
			if tc.stop != "" {
				holdFor(t, tc.stop)(&in)
			}
			e := newOwnerEnv(t, in, tc.maxRounds)
			if tc.change != nil {
				tc.change(e.gh)
			}
			if got := e.collect(t); got.Reason != tc.reason || got.Resumable != tc.resumable {
				t.Errorf("got %+v, want %q resumable %v", got, tc.reason, tc.resumable)
			}
		})
	}
	t.Run("a landed fix under the original hold", func(t *testing.T) {
		k := recordedHandoffReview(t, false)
		if got := newOwnerEnvFrom(k.e, 3).collect(t); !got.Resumable || got.Reason != string(fixFailed) {
			t.Errorf("got %+v, want a resumable fix failure", got)
		}
	})
	t.Run("an approval under the original hold", func(t *testing.T) {
		k := recordedHandoffReview(t, false)
		f := recordedHandoffApproval(t, k)
		before := f.authorize(t, ResumeActionPublishReview)
		if !before.Record.HasRecordedHandoffApprovalIntent() {
			t.Fatalf("record = %+v", before.Record)
		}
		if got := newOwnerEnvFrom(k.e, 3).collect(t); !got.Resumable {
			t.Errorf("got %+v, want the held approval to be resumable", got)
		}
	})
}

func TestOwnerPRHintAgreesWithResumeOfLongerReviews(t *testing.T) {
	check := func(t *testing.T, e *authEnv, maxRounds int, resumable bool) {
		t.Helper()
		if got := newOwnerEnvFrom(e, maxRounds).collect(t); got.Resumable != resumable {
			t.Errorf("got %+v, want resumable %v", got, resumable)
		}
	}
	for _, tc := range []struct {
		name                        string
		approval, advanced, pending bool
		repairs                     int
	}{
		{name: "repair before the first review", repairs: 1},
		{name: "repairs after an approval", approval: true, repairs: 2},
		{name: "repair landed during shutdown", approval: true, pending: true, repairs: 2},
		{name: "repeat review started", approval: true, advanced: true, repairs: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check(t, ordinaryRepair(t, tc.approval, tc.advanced, tc.pending, tc.repairs).e, 2, true)
		})
	}
	for name, stop := range map[string]repairedFixStop{
		"fix after a repair": stopAtFix, "held fix after a repair": stopAtHeldFix, "pushed fix after a repair": stopAfterPendingPush,
	} {
		t.Run(name, func(t *testing.T) { check(t, ordinaryRepairedFix(t, 1, 0, stop).e, 2, true) })
	}
	t.Run("review of a resumed fix", func(t *testing.T) {
		k := newCkEnv(t, fixRow, 3)
		landResumedDeveloperFix(t, k)
		check(t, k.e, 3, true)
		f := finishResumeReview(t, k, approve())
		check(t, f.authEnv, 3, true)
		confirmUnheldApproval(t, f)
		check(t, f.authEnv, 3, true)
		check(t, f.authEnv, 1, false)
	})
}

func TestOwnerPRReasonBelongsToTheCurrentHold(t *testing.T) {
	stopped := func(t *testing.T) ownerEnv {
		in := atReview(t)
		holdFor(t, reviewerFailed)(&in)
		return newOwnerEnv(t, in, 3)
	}
	removed := github.PRLabelEvent{ID: "LE_2", Label: handoffAuto, Removed: true, Actor: handoffMe, CreatedAt: handoffAt.Add(time.Minute)}
	reapplied := func(at time.Duration, actor github.PRActor) []github.PRLabelEvent {
		return []github.PRLabelEvent{removed, labelEvent("LE_3", handoffAuto, actor, handoffAt.Add(at))}
	}
	note := func(n int, body string, at time.Duration) github.PRComment {
		c := legacyComment(n, handoffBy, body)
		c.CreatedAt = handoffAt.Add(at)
		return c
	}
	for _, tc := range []struct {
		name   string
		change func(*authGH)
		reason string
	}{
		{name: "original hold", change: func(*authGH) {}, reason: "reviewer failed"},
		{name: "label removed and added again", change: func(g *authGH) { g.events = append(g.events, reapplied(2*time.Minute, handoffBy)...) }},
		{name: "later stop with its own label", change: func(g *authGH) {
			g.comments = append(g.comments, note(5, conflictNote(conflictAmbiguous), 2*time.Minute))
			g.events = append(g.events, reapplied(3*time.Minute, handoffBy)...)
		}, reason: string(conflictAmbiguous)},
		{name: "later stop under the standing label", change: func(g *authGH) {
			g.comments = append(g.comments, note(5, conflictNote(ciExhausted), 2*time.Minute))
		}, reason: string(ciExhausted)},
		{name: "label of a person soon after a stop comment", change: func(g *authGH) {
			g.comments = append(g.comments, note(5, conflictNote(conflictAmbiguous), 2*time.Minute))
			g.events = append(g.events, reapplied(3*time.Minute, handoffMe)...)
		}},
		{name: "label long after the stop comment", change: func(g *authGH) { g.events[0].CreatedAt = handoffAt.Add(time.Hour) }},
		{name: "edited stop comment", change: func(g *authGH) {
			g.comments[len(g.comments)-1].Edited, g.comments[len(g.comments)-1].LastEditedAt = true, handoffAt.Add(time.Minute)
		}},
		{name: "stop comment of another account", change: func(g *authGH) { g.comments[len(g.comments)-1].Author = handoffMe }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := stopped(t)
			tc.change(e.gh)
			if got := e.collect(t); got.Reason != tc.reason || got.Resumable != (tc.name == "original hold") {
				t.Errorf("got %+v, want reason %q", got, tc.reason)
			}
		})
	}
}

func TestHeldPRIsCheckedOnlyWhenItChanges(t *testing.T) {
	in := atReview(t)
	holdFor(t, reviewerFailed)(&in)
	e := newOwnerEnv(t, in, 3)
	pr, now := e.listed(), handoffAt.Add(time.Hour)
	ledger, resumes, histories := &ownerPRLedger{}, 0, 0
	var resumeErr error
	opts := e.options()
	opts.Repo, opts.Ledger, opts.Logger, opts.Now = "o/r", ledger, discardLogger(), func() time.Time { return now }
	opts.List = func(context.Context) (github.OpenPRList, error) {
		return github.OpenPRList{PRs: []github.OpenPR{pr}}, nil
	}
	fetch := opts.History
	opts.History = func(ctx context.Context, repo string, number int, head string) (github.PRHistory, error) {
		histories++
		return fetch(ctx, repo, number, head)
	}
	opts.Resume = func(ctx context.Context, target ResumeTarget) error {
		resumes++
		if resumeErr != nil {
			return resumeErr
		}
		return e.resume(ctx, target)
	}
	c := NewOwnerPRCollector(opts)
	refresh := func(step string, want int, resumable bool) store.OwnerPR {
		t.Helper()
		now = now.Add(ownerPRsMaxAge)
		c.Refresh(context.Background())
		got := ledger.calls[len(ledger.calls)-1].prs[0]
		if resumes != want || histories != want || got.Resumable != resumable {
			t.Fatalf("%s: %d resume checks and %d history reads, want %d; entry %+v", step, resumes, histories, want, got)
		}
		return got
	}
	known := refresh("first read", 1, true)
	refresh("unchanged", 1, true)
	pr.UpdatedAt = "later"
	refresh("changed", 2, true)

	opts.Previous = &store.OwnerPRs{PRs: []store.OwnerPR{known}}
	c = NewOwnerPRCollector(opts)
	pr.UpdatedAt = ""
	refresh("after a restart", 2, true)
	resumeErr, pr.UpdatedAt = errors.New("offline"), "failing"
	if got := refresh("failed check", 3, false); got.Reason != "reviewer failed" || got.Evidence != "" {
		t.Errorf("after a failed check = %+v, want the reason without a hint", got)
	}
	refresh("before the retry", 3, false)
	resumeErr, now = nil, now.Add(ownerPRCheckRetry)
	refresh("retry", 4, true)
}

type ownerWatch struct {
	ownerEnv
	t        *testing.T
	opts     OwnerPROptions
	c        *OwnerPRCollector
	ledger   *ownerPRLedger
	now      time.Time
	pr       github.OpenPR
	rivals   []github.OpenPRClaim
	resumes  int
	working  bool
	unproven error
}

func newOwnerWatch(t *testing.T, in ResumeInput) *ownerWatch {
	t.Helper()
	e := newOwnerEnv(t, in, 3)
	w := &ownerWatch{ownerEnv: e, t: t, ledger: &ownerPRLedger{}, now: handoffAt.Add(time.Hour), pr: e.listed()}
	w.opts = e.options()
	w.opts.Repo, w.opts.Ledger, w.opts.Logger, w.opts.Now = "o/r", w.ledger, discardLogger(), func() time.Time { return w.now }
	w.opts.Working = func(prURL string) bool { return w.working && prURL == w.pr.URL }
	w.opts.List = func(context.Context) (github.OpenPRList, error) {
		claims := append([]github.OpenPRClaim{{Number: w.pr.Number, Issues: w.pr.Issues}}, w.rivals...)
		return github.OpenPRList{Claims: claims, PRs: []github.OpenPR{w.pr}}, nil
	}
	w.opts.Resume = func(ctx context.Context, target ResumeTarget) error {
		w.resumes++
		if w.unproven != nil {
			return w.unproven
		}
		return e.resume(ctx, target)
	}
	w.c = NewOwnerPRCollector(w.opts)
	return w
}

func (w *ownerWatch) refresh(step string, after time.Duration, resumes int, resumable bool) store.OwnerPR {
	w.t.Helper()
	w.now = w.now.Add(after)
	w.c.Refresh(context.Background())
	prs := w.ledger.calls[len(w.ledger.calls)-1].prs
	if len(prs) != 1 {
		w.t.Fatalf("%s: listed %+v, want the PR", step, prs)
	}
	if w.resumes != resumes || prs[0].Resumable != resumable || (prs[0].Status == store.OwnerPRResume) != (resumable && !prs[0].Held()) {
		w.t.Fatalf("%s: %d resume checks, want %d; entry %+v, want resumable %v", step, w.resumes, resumes, prs[0], resumable)
	}
	return prs[0]
}

func TestOwnerPRHintFollowsResumeEvidence(t *testing.T) {
	const lifetime = store.ResumeProofMaxAge
	for name, stop := range map[string]escalationReason{"labelled": reviewerFailed, "unlabelled": ""} {
		known, refused := "reviewer failed", "reviewer failed"
		if stop == "" {
			known, refused = "review round 1 did not finish", reasonNoResume
		}
		candidate := func(t *testing.T) ResumeInput {
			in := atReview(t)
			if stop != "" {
				holdFor(t, stop)(&in)
			}
			return in
		}
		reason := func(t *testing.T, got store.OwnerPR, want string) {
			t.Helper()
			if got.Reason != want {
				t.Errorf("reason = %q, want %q", got.Reason, want)
			}
		}
		t.Run(name+" competing claim", func(t *testing.T) {
			w := newOwnerWatch(t, candidate(t))
			reason(t, w.refresh("first read", ownerPRsMaxAge, 1, true), known)
			w.rivals = []github.OpenPRClaim{{Number: 118, Issues: []int{98}}}
			w.refresh("claim of another issue", ownerPRsMaxAge, 1, true)
			w.rivals, w.gh.contenders = []github.OpenPRClaim{{Number: 117, Issues: []int{3}}}, []int{117}
			reason(t, w.refresh("another PR claims the issue", ownerPRsMaxAge, 2, false), refused)
			w.refresh("the claim stays", ownerPRsMaxAge, 2, false)
			w.rivals, w.gh.contenders = nil, nil
			reason(t, w.refresh("the other PR is closed", ownerPRsMaxAge, 3, true), known)
		})
		t.Run(name+" competing claim read before the check", func(t *testing.T) {
			w := newOwnerWatch(t, candidate(t))
			w.refresh("first read", ownerPRsMaxAge, 1, true)
			w.rivals = []github.OpenPRClaim{{Number: 117, Issues: []int{3}}}
			if _, err := w.c.Claims(context.Background()); err != nil {
				t.Fatal(err)
			}
			got := w.ledger.calls[len(w.ledger.calls)-1].prs
			if len(got) != 1 || got[0].Resumable || w.resumes != 1 {
				t.Errorf("after the shared read %+v with %d checks, want the PR without a command", got, w.resumes)
			}
		})
		t.Run(name+" issue state", func(t *testing.T) {
			w := newOwnerWatch(t, candidate(t))
			w.refresh("first read", ownerPRsMaxAge, 1, true)
			w.gh.issueState = "CLOSED"
			reason(t, w.refresh("closed issue", lifetime-ownerPRsMaxAge, 2, false), refused)
			w.gh.issueState = "OPEN"
			reason(t, w.refresh("reopened issue", lifetime-ownerPRsMaxAge, 3, true), known)
		})
		t.Run(name+" new comment", func(t *testing.T) {
			w := newOwnerWatch(t, candidate(t))
			w.refresh("first read", ownerPRsMaxAge, 1, true)
			w.gh.comments = append(w.gh.comments, legacyComment(30, handoffMe, "wait"))
			w.pr.UpdatedAt = "later"
			w.refresh("comment of a person", ownerPRsMaxAge, 2, stop == "")
		})
		t.Run(name+" mergeability", func(t *testing.T) {
			w := newOwnerWatch(t, candidate(t))
			w.gh.mergeable, w.pr.Mergeable = github.MergeableUnknown, github.MergeableUnknown
			reason(t, w.refresh("unknown", ownerPRsMaxAge, 1, false), known)
			w.gh.mergeable, w.pr.Mergeable = github.MergeableClean, github.MergeableClean
			w.refresh("known", ownerPRsMaxAge, 2, true)
			w.gh.mergeable, w.pr.Mergeable = github.MergeableUnknown, github.MergeableUnknown
			w.refresh("unknown again", ownerPRsMaxAge, 3, false)
			w.gh.mergeable, w.pr.Mergeable = github.MergeableConflicting, github.MergeableConflicting
			reason(t, w.refresh("conflicting", ownerPRsMaxAge, 3, false), refused)
		})
		t.Run(name+" failed check and restart", func(t *testing.T) {
			w := newOwnerWatch(t, candidate(t))
			proven := w.refresh("first read", ownerPRsMaxAge, 1, true)
			w.unproven = errors.New("offline")
			reason(t, w.refresh("failed check", lifetime-ownerPRsMaxAge, 2, false), known)
			w.refresh("before the retry", ownerPRsMaxAge, 2, false)

			w.opts.Previous = &store.OwnerPRs{PRs: []store.OwnerPR{proven}}
			w.c = NewOwnerPRCollector(w.opts)
			reason(t, w.refresh("restart with an old answer", ownerPRsMaxAge, 3, false), known)
			w.unproven = nil
			w.refresh("retry", ownerPRCheckRetry, 4, true)
		})
		t.Run(name+" run in progress", func(t *testing.T) {
			w := newOwnerWatch(t, candidate(t))
			w.working = true
			reason(t, w.refresh("working", ownerPRsMaxAge, 0, false), known)
			w.refresh("still working", lifetime, 0, false)
			w.working = false
			w.refresh("run ended", ownerPRsTick, 1, true)
		})
	}
}

func TestDraftCommandEndsWhenItsReviewCommentChanges(t *testing.T) {
	for name, change := range map[string]func(*authGH){
		"edited": func(g *authGH) {
			g.comments[0].Edited, g.comments[0].LastEditedAt = true, handoffAt.Add(time.Minute)
		},
		"deleted": func(g *authGH) { g.comments = nil },
	} {
		t.Run(name, func(t *testing.T) {
			w := newOwnerWatch(t, atVerdict(t))
			w.refresh("first read", ownerPRsMaxAge, 1, true)
			change(w.gh)
			w.pr.UpdatedAt = "later"
			if got := w.refresh("changed comment", ownerPRsMaxAge, 2, false); got.Reason != reasonNoResume {
				t.Errorf("reason = %q", got.Reason)
			}
		})
	}
}

func TestDraftStaysListedWithoutRecordAccess(t *testing.T) {
	pr := openPRFrom(atReview(t))
	pr.Labels = []string{"agent:claude"}
	got := collectOwnerPRs(OwnerPROptions{MaxRounds: 3}, pr)
	if len(got) != 1 || got[0].Reason != reasonRecordUnreadable || got[0].Resumable || got[0].Status != store.OwnerPRHumanReview {
		t.Errorf("got %+v, want the Draft without a command", got)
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
		got := collectOwnerPRs(OwnerPROptions{Records: recs, MaxRounds: 3}, openPRFrom(in))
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
		History: func(context.Context, string, int, string) (github.PRHistory, error) { return github.PRHistory{}, nil },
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
	if claims, err := c.Claims(context.Background()); err != nil || len(claims) != 1 || !claims[0].Held {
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
	c.Final(context.Background())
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
	c.Final(context.Background())
	if claims, err := c.Claims(context.Background()); err != nil || len(claims) != 1 || reads != 1 {
		t.Errorf("claims = %v, %v after %d reads", claims, err, reads)
	}
}

func TestStopCommentsNameTheReason(t *testing.T) {
	loop := func(rounds int, rev *fakeReviewer) *fakeGH {
		gh := &fakeGH{}
		if got := newTestLoop(t, rounds, rev, successCoder(), gh).run(context.Background()); got != reviewEscalated {
			t.Fatalf("outcome = %v, want escalated", got)
		}
		return gh
	}
	conflict := func(reason escalationReason) *fakeGH {
		gh := &fakeGH{}
		escalateConflict(context.Background(), discardLogger(), "o/r", testPRURL, reason, gh.comment, gh.addLabel)
		return gh
	}
	for want, gh := range map[string]*fakeGH{
		"review limit reached (2/2)":          loop(2, &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), requestChanges()}}),
		"reviewer failed":                     loop(3, &fakeReviewer{results: []*runner.ReviewResult{nil}, errs: []error{errors.New("boom")}}),
		"reviewer answer rejected":            loop(3, rejectedReviews(2)),
		string(conflictAmbiguous):             conflict(conflictAmbiguous),
		"CI is blocked: " + string(ciBlocked): conflict(ciBlocked),
	} {
		for _, trimmed := range []bool{false, true} {
			h := github.PRHistory{Viewer: handoffBy.Login, LabelEvents: []github.PRLabelEvent{labelEvent("LE_1", handoffAuto, handoffBy, handoffAt.Add(time.Minute))}}
			for i, body := range gh.comments {
				if trimmed {
					body = strings.TrimRight(body, "\n")
				}
				h.Comments = append(h.Comments, legacyComment(i+1, handoffBy, body))
			}
			if got := holdReason(h, handoffAuto); got != want {
				t.Errorf("reason = %q, want %q from %q", got, want, gh.comments)
			}
		}
	}
}
