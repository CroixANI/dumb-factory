package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

type drainRepair struct {
	*drainLoop
	rev    *fakeReviewer
	env    *repairEnv
	r      *conflictRepairer
	drafts int
}

func newDrainRepair(t *testing.T, draft bool) *drainRepair {
	t.Helper()
	rev := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
	d := &drainRepair{drainLoop: newDrainLoop(t, 3, rev, successCoder()), rev: rev}
	d.records = d.recs
	d.env = newRepairEnv(publishedSHA(0), publishedSHA(0))
	d.env.draft = draft
	d.r = d.env.repairer(testPRURL)
	d.r.push = d.push
	d.r.logger = d.logger
	d.env.onCoder = func(context.Context) { d.c.Stop() }
	return d
}

func (d *drainRepair) push(ctx context.Context, repo, workDir, branch, head string, logger *slog.Logger) (string, error) {
	pushed, err := d.gh.push(ctx, repo, workDir, branch, head, logger)
	if err == nil {
		d.env.remoteHead = pushed
	}
	return pushed, err
}

func (d *drainRepair) toDraft(context.Context, string, string) error {
	d.drafts++
	d.env.draft = true
	return nil
}

func (d *drainRepair) loop() *reviewLoop { return d.reviewLoop }

func decideStored(rec store.ReviewRecord, prURL, head string, comments []github.PRComment) (ResumeDecision, error) {
	c := resumeCandidate()
	c.Number, c.Head = rec.PR, head
	c.Evidence.URL, c.Evidence.Number, c.Evidence.HeadRef, c.Evidence.HeadSHA = prURL, rec.PR, rec.Branch, head
	c.Claim = github.PRIssueClaim{Repo: "o/r", PRNumber: rec.PR, PRURL: prURL, HeadRef: rec.Branch, HeadSHA: head, IssueNumber: rec.Issue}
	return DecideResume(ResumeInput{Candidate: c, Record: rec, ConfiguredMaxRounds: rec.MaxRounds, History: github.PRHistory{
		Repo: "o/r", URL: prURL, Number: rec.PR, HeadSHA: head, Viewer: c.Evidence.Viewer.Login, Comments: comments,
	}})
}

func (d *drainRepair) requirePendingReview(t *testing.T, head string) {
	t.Helper()
	if got := d.gh.publishedHead(); got != head {
		t.Fatalf("published head %s, want %s", got, head)
	}
	dec, rec, err := d.decide(t)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Issue != 7 || rec.PR != 9 || rec.Branch != "feat/issue-7-x" || rec.HeadSHA != head || rec.Round != 1 || rec.MaxRounds != 3 ||
		rec.Phase != store.ReviewPhaseReview || !rec.UnstartedReview || rec.Verdict != nil || len(rec.Effects) != 0 ||
		rec.Coverage != store.ReviewCoverageIntentsV1 {
		t.Fatalf("pending review record = %+v", rec)
	}
	if dec.Action != ResumeActionReview || dec.Round != 1 || dec.HeadSHA != head {
		t.Fatalf("decision = %+v, want the round 1 review of %s", dec, head)
	}
	d.requireLog(t, "Draft PR repaired during shutdown; run resume --pr to start its review")
}

func (d *drainRepair) requireNoRecord(t *testing.T) {
	t.Helper()
	if _, err := d.recs.Load(9); !errors.Is(err, store.ErrReviewRecordMissing) {
		t.Fatalf("review record = %v, want none", err)
	}
}

func (d *drainRepair) addApproval(t *testing.T, head int) {
	t.Helper()
	visible := formatReviewComment(1, 3, "codex", "m1", publishedSHA(head), runner.VerdictApprove, "looks good", nil)
	d.w.add(d.w.viewer, markedVisible(t, visible, roundMarker(ReviewMarkerReview, 1, head)))
}

func TestDrainConflictRepairLeavesResumableDraft(t *testing.T) {
	for _, tc := range []struct {
		name   string
		draft  bool
		drafts int
	}{{"Ready PR", false, 1}, {"Draft PR", true, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			d := newDrainRepair(t, tc.draft)
			d.addApproval(t, 0)
			action := resolvePublishedConflict(d.c.Execution(), d.logger, d.r, true, d.toDraft, d.loop)
			if action != (conflictAction{stop: true, outcome: monitorCanceled}) || !d.c.Stopping() {
				t.Fatalf("action = %+v\n%s", action, logText(d.logs))
			}
			if d.drafts != tc.drafts || !d.r.draft || len(d.env.coderPrompts) != 1 || d.r.repairs != 1 || len(d.gh.pushes) != 1 ||
				d.rev.calls != 0 || len(d.w.posts) != 0 || d.gh.readies != 0 {
				t.Fatalf("drafts %d, repairs %d/%d, pushes %v, reviews %d, posts %d, readies %d",
					d.drafts, len(d.env.coderPrompts), d.r.repairs, d.gh.pushes, d.rev.calls, len(d.w.posts), d.gh.readies)
			}
			d.requirePendingReview(t, publishedSHA(1))
		})
	}
}

func TestDrainConflictRepairPushedBeforeAnotherConflict(t *testing.T) {
	d := newDrainRepair(t, false)
	d.env.conflicts[publishedSHA(1)] = true
	action := resolvePublishedConflict(d.c.Execution(), d.logger, d.r, true, d.toDraft, d.loop)
	if action != (conflictAction{stop: true, outcome: monitorCanceled}) || len(d.env.coderPrompts) != 1 || d.r.repairs != 1 ||
		len(d.gh.pushes) != 1 || d.rev.calls != 0 {
		t.Fatalf("action %+v, repairs %d/%d, pushes %v, reviews %d", action, len(d.env.coderPrompts), d.r.repairs, d.gh.pushes, d.rev.calls)
	}
	d.requireLog(t, "conflict repair not started: stopped by shutdown")
	d.requirePendingReview(t, publishedSHA(1))
}

func TestDrainConflictRepairWithoutReviewerStopsMonitoring(t *testing.T) {
	d := newDrainRepair(t, false)
	s := snap("CONFLICTING", "OPEN", publishedSHA(0))
	s.URL, s.HeadRefName = testPRURL, "feat/issue-7-x"
	sm := &scriptedMonitor{snaps: []github.PRSnapshot{s}}
	m := sm.monitor(publishedSHA(0))
	m.state = d.r.prRepairState
	m.onConflict = func(ctx context.Context, _ github.PRSnapshot) conflictAction {
		sm.conflicts++
		return resolvePublishedConflict(ctx, d.logger, d.r, false, d.toDraft, nil)
	}
	if got := m.run(d.c.Execution()); got != monitorCanceled {
		t.Fatalf("monitor = %v\n%s", got, logText(d.logs))
	}
	if sm.reads != 1 || sm.conflicts != 1 || d.drafts != 0 || len(d.env.coderPrompts) != 1 || len(d.gh.pushes) != 1 ||
		m.state.expectedHead != publishedSHA(1) || len(sm.sleeps) != 0 {
		t.Fatalf("reads %d, conflicts %d, drafts %d, repairs %d, pushes %v, head %s, sleeps %v",
			sm.reads, sm.conflicts, d.drafts, len(d.env.coderPrompts), d.gh.pushes, m.state.expectedHead, sm.sleeps)
	}
	d.requireNoRecord(t)
}

func (d *drainRepair) runCI(t *testing.T, review bool) (conflictAction, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ci.json")
	r := ciTestRepairer(d.env)
	r.newCICoder, r.push, r.logger = r.newCoder, d.push, d.logger
	d.r = r
	var newLoop func() *reviewLoop
	if review {
		newLoop = d.loop
	}
	action, err := r.runCI(d.c.Execution(), snap("MERGEABLE", "OPEN", publishedSHA(0)), &github.CIFailure{RunID: 5, Attempt: 1},
		path, review, d.toDraft, newLoop, nil)
	if err != nil {
		t.Fatal(err)
	}
	return action, path
}

func ciAttempts(t *testing.T, path string) int {
	t.Helper()
	if !testcmd.Exists(path) {
		return 0
	}
	b, err := loadCI(path, testPRURL)
	if err != nil {
		t.Fatal(err)
	}
	return b.Attempts
}

func TestDrainCIRepair(t *testing.T) {
	t.Run("with a reviewer", func(t *testing.T) {
		d := newDrainRepair(t, false)
		d.addApproval(t, 0)
		action, path := d.runCI(t, true)
		if action != (conflictAction{stop: true, outcome: monitorCanceled}) || d.drafts != 1 || len(d.gh.pushes) != 1 ||
			ciAttempts(t, path) != 1 || d.rev.calls != 0 || len(d.w.posts) != 0 {
			t.Fatalf("action %+v, drafts %d, pushes %v, attempts %d, reviews %d", action, d.drafts, d.gh.pushes, ciAttempts(t, path), d.rev.calls)
		}
		d.requirePendingReview(t, publishedSHA(1))
		h := historyFor(d.recs, d.logger, d.prURL, d.branch, d.issue)
		if got := h.resume(publishedSHA(1), nil); len(got) != 1 || got[0].CIRun != 5 || got[0].Head != publishedSHA(0) {
			t.Fatalf("pending CI review context = %+v", got)
		}
	})
	t.Run("without a reviewer", func(t *testing.T) {
		d := newDrainRepair(t, false)
		action, path := d.runCI(t, false)
		if action != (conflictAction{head: publishedSHA(1)}) || d.drafts != 0 || len(d.gh.pushes) != 1 || ciAttempts(t, path) != 1 {
			t.Fatalf("action %+v, drafts %d, pushes %v, attempts %d", action, d.drafts, d.gh.pushes, ciAttempts(t, path))
		}
		d.requireNoRecord(t)
	})
}

func TestDrainRefusedRepairSpendsNoAttempt(t *testing.T) {
	for _, tc := range []struct {
		name    string
		ci      bool
		stopped bool
	}{
		{"conflict after the signal", false, true},
		{"conflict refused at admission", false, false},
		{"CI after the signal", true, true},
		{"CI refused at admission", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newDrainRepair(t, false)
			if tc.stopped {
				d.c.Stop()
			} else {
				d.env.coderErrs = []error{shutdown.ErrStopped}
			}
			var action conflictAction
			attempts := 0
			if tc.ci {
				var path string
				action, path = d.runCI(t, true)
				attempts = ciAttempts(t, path)
			} else {
				action = resolvePublishedConflict(d.c.Execution(), d.logger, d.r, true, d.toDraft, d.loop)
				attempts = d.r.repairs
			}
			turns := 1
			if tc.stopped {
				turns = 0
			}
			if action != (conflictAction{stop: true, outcome: monitorCanceled}) || attempts != 0 || len(d.env.coderPrompts) != turns ||
				len(d.gh.pushes) != 0 || d.rev.calls != 0 || (tc.stopped || tc.ci) && d.drafts != 0 {
				t.Fatalf("action %+v, attempts %d, turns %d, pushes %v, reviews %d, drafts %d",
					action, attempts, len(d.env.coderPrompts), d.gh.pushes, d.rev.calls, d.drafts)
			}
			d.requireNoRecord(t)
		})
	}
}

func TestDrainGateRepairAfterApprovalStartsNoReview(t *testing.T) {
	d := newDrainRepair(t, true)
	d.env.onCoder = nil
	r := d.r
	r.check = func(_ context.Context, _, base, head string) (git.MergeCheck, error) {
		return git.MergeCheck{BaseSHA: base, HeadSHA: head, Conflict: d.rev.calls == 1 && head == publishedSHA(0)}, nil
	}
	d.env.onCoder = func(context.Context) { d.c.Stop() }
	d.conflicts = r
	d.run(t, reviewCanceled)
	if d.rev.calls != 1 || len(d.env.coderPrompts) != 1 || len(d.gh.pushes) != 1 || d.gh.readies != 0 || len(d.w.posts) != 1 {
		t.Fatalf("reviews %d, repairs %d, pushes %v, readies %d, posts %d",
			d.rev.calls, len(d.env.coderPrompts), d.gh.pushes, d.gh.readies, len(d.w.posts))
	}
	d.requireLog(t, "conflict repair pushed during shutdown; run resume --pr to start the next review")
	if strings.Contains(logText(d.logs), "approval saved during shutdown") {
		t.Fatal("a repaired approval was reported as a saved approval")
	}
	dec, rec, err := d.decide(t)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Phase != store.ReviewPhaseVerdict || rec.HeadSHA != publishedSHA(0) || dec.Action != ResumeActionReview ||
		dec.Round != 1 || dec.HeadSHA != publishedSHA(1) {
		t.Fatalf("record %+v, decision %+v; want the review of the repaired head", rec, dec)
	}
}

func TestDrainConflictRepairWithheldAfterPushLeavesResumableDraft(t *testing.T) {
	d := newDrainRepair(t, false)
	d.env.onCoder = nil
	d.env.conflicts[publishedSHA(1)] = true
	checked := 0
	d.r.checks = &hostChecks{
		repository: &config.RepositoryConfig{}, logger: d.logger, dir: "/w",
		verifyCheckout: func(context.Context, string) error {
			if checked++; len(d.gh.pushes) == 1 {
				d.c.Stop()
				return fmt.Errorf("%w: stopped", errCheckCanceled)
			}
			return nil
		},
	}
	action := resolvePublishedConflict(d.c.Execution(), d.logger, d.r, true, d.toDraft, d.loop)
	if action != (conflictAction{stop: true, outcome: monitorCanceled}) || len(d.gh.pushes) != 1 || checked == 0 || d.rev.calls != 0 {
		t.Fatalf("action %+v, pushes %v, checks %d, reviews %d\n%s", action, d.gh.pushes, checked, d.rev.calls, logText(d.logs))
	}
	d.requirePendingReview(t, publishedSHA(1))
}

func TestDrainRepairRecordFailureNeedsManualHandling(t *testing.T) {
	d := newDrainRepair(t, false)
	d.records = nil
	action := resolvePublishedConflict(d.c.Execution(), d.logger, d.r, true, d.toDraft, d.loop)
	if action != (conflictAction{stop: true, outcome: monitorEscalated, escalate: repairReviewUnsaved}) || len(d.gh.pushes) != 1 || d.rev.calls != 0 {
		t.Fatalf("action %+v, pushes %v, reviews %d", action, d.gh.pushes, d.rev.calls)
	}
	d.requireLog(t, "Draft PR repaired during shutdown needs manual handling: its review record was not saved")
	d.requireNoRecord(t)
}

type drainReady struct {
	*readyRepairFixture
	c    *shutdown.Controller
	recs *store.ReviewRecords
	logs *syncBuffer
}

func newDrainReady(t *testing.T, f *readyRepairFixture) *drainReady {
	t.Helper()
	lock, err := store.AcquireRepoLock(t.TempDir(), "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Release() })
	d := &drainReady{readyRepairFixture: f, c: shutdown.New(context.Background()), logs: &syncBuffer{}}
	if d.recs, err = lock.ReviewRecords(); err != nil {
		t.Fatal(err)
	}
	f.worker.logger = slog.New(slog.NewTextHandler(d.logs, nil))
	f.worker.reviewEnabled = true
	newLoop := f.worker.newReviewLoop
	f.worker.newReviewLoop = func(issue *github.Issue, prompt taskPrompts, dir, branch, url string, l *slog.Logger) *reviewLoop {
		loop := newLoop(issue, prompt, dir, branch, url, l)
		loop.records = d.recs
		loop.newReviewer = func(config.AgentConfig, int) runner.Reviewer {
			t.Fatal("a review started after the first step")
			return nil
		}
		return loop
	}
	return d
}

func (d *drainReady) repair(t *testing.T, req readypr.Repair) readypr.Outcome {
	t.Helper()
	d.pending.repair = d.worker.run
	got := d.pending.Repair(d.c.Execution(), 2, req)
	d.assertGone(d.wm.NamedWorktreePath("repair-pr-116"))
	if !d.c.Stopping() || d.c.Execution().Err() != nil {
		t.Fatal("the repair did not run in a drain")
	}
	return got
}

func (d *drainReady) requirePendingReview(t *testing.T, head string) {
	t.Helper()
	rec, err := d.recs.Load(116)
	if err != nil {
		t.Fatalf("%v\n%s", err, logText(d.logs))
	}
	if rec.Issue != 97 || rec.Branch != rsBranch || rec.HeadSHA != head || rec.Round != 1 || rec.Phase != store.ReviewPhaseReview ||
		!rec.UnstartedReview || len(rec.Effects) != 0 {
		t.Fatalf("pending review record = %+v", rec)
	}
	dec, err := decideStored(rec, rsPR, head, nil)
	if err != nil || dec.Action != ResumeActionReview || dec.Round != 1 || dec.HeadSHA != head {
		t.Fatalf("decision = %+v, %v; want the round 1 review of %s", dec, err, head)
	}
	if text := logText(d.logs); !strings.Contains(text, "Draft PR repaired during shutdown; run resume --pr to start its review") {
		t.Fatalf("missing resume hint:\n%s", text)
	}
}

func TestDrainReadyHandoffConflictRepair(t *testing.T) {
	f := newRepairableReadyConflict(t)
	d := newDrainReady(t, f)
	state := f.pending.observer.state
	f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
		d.c.Stop()
		writeFixture(t, dir, fixtureTasks, "- [x] 1.1 Done\n- [x] 1.2 Open\n")
		return fixSuccess()
	})
	if got := d.repair(t, readypr.Repair{Head: f.head, Conflict: true}); got != readypr.Canceled {
		t.Fatalf("outcome %s\n%s", got, logText(d.logs))
	}
	repaired := f.remoteHead()
	if repaired == f.head || state.expectedHead != repaired || !f.snapshot.IsDraft || state.repairs != maxConflictRepairs || f.coder.calls() != 1 {
		t.Fatalf("remote %s, state %+v, Draft %v, repairs %d", repaired, state, f.snapshot.IsDraft, f.coder.calls())
	}
	d.requirePendingReview(t, repaired)
}

func TestDrainReadyHandoffCIRepair(t *testing.T) {
	f := newReadyCIFixture(t)
	d := newDrainReady(t, f)
	f.worker.draft = func(context.Context, string, string) error { f.snapshot.IsDraft = true; return nil }
	f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
		d.c.Stop()
		commitFix(t, dir, "ci-fix")
		return fixSuccess()
	})
	if got := d.repair(t, readypr.Repair{Head: f.head, Failed: &github.FailedRunAttempt{RunID: 7, Attempt: 2}}); got != readypr.Canceled {
		t.Fatalf("outcome %s\n%s", got, logText(d.logs))
	}
	repaired := f.remoteHead()
	if b, err := loadCI(f.path, rsPR); err != nil || b.Attempts != 1 || b.Handoff != "" || repaired == f.head || !f.snapshot.IsDraft {
		t.Fatalf("budget %+v, %v; remote %s, Draft %v", b, err, repaired, f.snapshot.IsDraft)
	}
	d.requirePendingReview(t, repaired)
}

func TestDrainReadyHandoffRefusesRepairAfterSignal(t *testing.T) {
	for _, conflict := range []bool{true, false} {
		t.Run(map[bool]string{true: "conflict", false: "CI"}[conflict], func(t *testing.T) {
			var f *readyRepairFixture
			req := readypr.Repair{Head: "", Conflict: conflict}
			if conflict {
				f = newRepairableReadyConflict(t)
			} else {
				f = newReadyCIFixture(t)
				req.Failed = &github.FailedRunAttempt{RunID: 7, Attempt: 2}
			}
			req.Head = f.head
			d := newDrainReady(t, f)
			f.worker.draft = func(context.Context, string, string) error {
				t.Fatal("returned the PR to Draft for a refused repair")
				return nil
			}
			repairs := f.pending.observer.state.repairs
			d.c.Stop()
			if got := d.repair(t, req); got != readypr.Canceled {
				t.Fatalf("outcome %s\n%s", got, logText(d.logs))
			}
			if f.coder.calls() != 0 || f.pending.observer.state.repairs != repairs || testcmd.Exists(f.path) || f.remoteHead() != f.head {
				t.Fatalf("turns %d, repairs %d, budget kept %v, remote %s", f.coder.calls(), f.pending.observer.state.repairs, testcmd.Exists(f.path), f.remoteHead())
			}
			if _, err := d.recs.Load(116); !errors.Is(err, store.ErrReviewRecordMissing) {
				t.Fatalf("review record of a refused repair: %v", err)
			}
		})
	}
}
