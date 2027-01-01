package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

type drainLoop struct {
	*recordedLoop
	w    *commentWorld
	gh   *fakeGH
	c    *shutdown.Controller
	logs *syncBuffer
}

func newDrainLoop(t *testing.T, maxRounds int, rev *fakeReviewer, coder *fakeCoder) *drainLoop {
	t.Helper()
	gh := &fakeGH{}
	rl, w := newMarkedLoopOn(t, maxRounds, rev, coder, gh)
	d := &drainLoop{recordedLoop: rl, w: w, gh: gh, c: shutdown.New(context.Background()), logs: &syncBuffer{}}
	rl.logger = slog.New(slog.NewTextHandler(d.logs, nil))
	return d
}

func (d *drainLoop) run(t *testing.T, want reviewOutcome) {
	t.Helper()
	if got := d.recordedLoop.run(d.c.Execution()); got != want {
		t.Fatalf("outcome = %v, want %v\n%s", got, want, logText(d.logs))
	}
	if !d.c.Stopping() || d.c.Execution().Err() != nil {
		t.Fatal("the loop did not run in a drain")
	}
}

func (d *drainLoop) requireLog(t *testing.T, part string) {
	t.Helper()
	if text := logText(d.logs); !strings.Contains(text, part) {
		t.Fatalf("missing %q in the log:\n%s", part, text)
	}
}

func (d *drainLoop) marker(round int, head string) ReviewMarker {
	return ReviewMarker{Repo: "o/r", PR: 9, HeadSHA: head, Round: round, Kind: ReviewMarkerReview}
}

func (d *drainLoop) decide(t *testing.T) (ResumeDecision, store.ReviewRecord, error) {
	t.Helper()
	rec := d.load(t)
	head := d.gh.publishedHead()
	c := resumeCandidate()
	c.Number, c.Head = rec.PR, head
	c.Evidence.URL, c.Evidence.Number, c.Evidence.HeadRef, c.Evidence.HeadSHA = testPRURL, rec.PR, rec.Branch, head
	c.Evidence.Viewer, c.Evidence.Author = d.w.viewer, d.w.viewer
	c.Claim = github.PRIssueClaim{Repo: "o/r", PRNumber: rec.PR, PRURL: testPRURL, HeadRef: rec.Branch, HeadSHA: head, IssueNumber: rec.Issue}
	in := ResumeInput{Candidate: c, Record: rec, ConfiguredMaxRounds: rec.MaxRounds, History: github.PRHistory{
		Repo: "o/r", URL: testPRURL, Number: rec.PR, HeadSHA: head, Viewer: d.w.viewer.Login, Comments: slices.Clone(d.w.comments),
	}}
	dec, err := DecideResume(in)
	return dec, rec, err
}

func stopOnReview(c *shutdown.Controller) func() { return func() { c.Stop() } }

func TestDrainReviewRequestingChangesStartsNoFix(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}
	coder := successCoder()
	d := newDrainLoop(t, 3, rev, coder)
	rev.onCall = stopOnReview(d.c)
	d.run(t, reviewCanceled)
	if rev.calls != 1 || coder.calls != 0 || len(d.w.posts) != 1 || len(d.gh.pushes) != 0 || len(d.gh.labels) != 0 || d.gh.readies != 0 {
		t.Fatalf("reviews %d, fixes %d, posts %d, pushes %v, labels %v, readies %d",
			rev.calls, coder.calls, len(d.w.posts), d.gh.pushes, d.gh.labels, d.gh.readies)
	}
	d.requireLog(t, "review delivered during shutdown; run resume --pr to start its fix")
	head := publishedSHA(0)
	dec, rec, err := d.decide(t)
	if err != nil {
		t.Fatal(err)
	}
	wantPhase(t, "saved verdict", rec, store.ReviewPhaseVerdict, 1, head, "")
	wantCoverage(t, "saved verdict", rec, store.ReviewCoverageIntentsV1)
	wantEffects(t, "saved verdict", rec, commentEffect(t, d.marker(1, head), store.ReviewEffectConfirmed, "IC_1"))
	if rec.Verdict == nil || rec.Verdict.Verdict != store.ReviewVerdictRequestChanges {
		t.Fatalf("verdict = %+v", rec.Verdict)
	}
	if dec.Action != ResumeActionFix || dec.Round != 1 || dec.HeadSHA != head || dec.reviewCommentID != "IC_1" ||
		pendingResumeComment(ResumeAuthorization{Decision: dec, Record: rec}) {
		t.Fatalf("decision = %+v, want the fix without another comment", dec)
	}
}

func TestDrainApprovalMarksReady(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
	coder := successCoder()
	d := newDrainLoop(t, 3, rev, coder)
	rev.onCall = stopOnReview(d.c)
	d.run(t, reviewApproved)
	if rev.calls != 1 || coder.calls != 0 || len(d.w.posts) != 1 || d.gh.readies != 1 || len(d.gh.pushes) != 0 {
		t.Fatalf("reviews %d, fixes %d, posts %d, readies %d, pushes %v", rev.calls, coder.calls, len(d.w.posts), d.gh.readies, d.gh.pushes)
	}
	d.assertRetired(t)
}

func TestDrainApprovalWithNewConflictKeepsApproval(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{approve(), approve()}}
	coder := successCoder()
	d := newDrainLoop(t, 3, rev, coder)
	rev.onCall = stopOnReview(d.c)
	e := newRepairEnv(publishedSHA(0))
	r := e.repairer(d.prURL)
	checks := 0
	r.check = func(_ context.Context, _, _, head string) (git.MergeCheck, error) {
		checks++
		return git.MergeCheck{BaseSHA: testBaseSHA, HeadSHA: head, Conflict: checks == 2}, nil
	}
	e.draft, r.draft = true, true
	d.conflicts = r
	d.run(t, reviewCanceled)
	if checks != 2 || rev.calls != 1 || len(e.coderPrompts) != 0 || len(e.pushes) != 0 || r.repairs != 0 ||
		d.gh.readies != 0 || len(d.w.posts) != 1 || len(d.gh.labels) != 0 {
		t.Fatalf("checks %d, reviews %d, repairs %d/%d, pushes %v, readies %d, posts %d, labels %v",
			checks, rev.calls, len(e.coderPrompts), r.repairs, e.pushes, d.gh.readies, len(d.w.posts), d.gh.labels)
	}
	d.requireLog(t, "approval saved during shutdown")
	head := publishedSHA(0)
	dec, rec, err := d.decide(t)
	if err != nil {
		t.Fatal(err)
	}
	wantPhase(t, "saved approval", rec, store.ReviewPhaseVerdict, 1, head, "")
	wantEffects(t, "saved approval", rec, commentEffect(t, d.marker(1, head), store.ReviewEffectConfirmed, "IC_1"))
	if dec.Action != ResumeActionPromote || dec.reviewCommentID != "IC_1" || pendingResumeComment(ResumeAuthorization{Decision: dec, Record: rec}) {
		t.Fatalf("decision = %+v, want the promotion without another comment", dec)
	}
}

func TestDrainFixPushStartsNoReview(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}
	coder := successCoder()
	d := newDrainLoop(t, 3, rev, coder)
	coder.onCall = func() { d.c.Stop() }
	d.run(t, reviewCanceled)
	head, fix := publishedSHA(0), publishedSHA(1)
	if rev.calls != 1 || coder.calls != 1 || len(d.w.posts) != 1 || len(d.gh.pushes) != 1 || d.gh.publishedHead() != fix ||
		len(d.gh.labels) != 0 || d.gh.readies != 0 {
		t.Fatalf("reviews %d, fixes %d, posts %d, pushes %v, head %s, labels %v, readies %d",
			rev.calls, coder.calls, len(d.w.posts), d.gh.pushes, d.gh.publishedHead(), d.gh.labels, d.gh.readies)
	}
	d.requireLog(t, "review fix pushed during shutdown; run resume --pr to start the next review")
	dec, rec, err := d.decide(t)
	if err != nil {
		t.Fatal(err)
	}
	wantPhase(t, "next review", rec, store.ReviewPhaseReview, 2, fix, "")
	wantCoverage(t, "next review", rec, store.ReviewCoverageIntentsV1)
	if len(rec.Effects) != 0 || len(rec.ResumeFixes) != 1 ||
		rec.ResumeFixes[0].Review != commentEffect(t, d.marker(1, head), store.ReviewEffectConfirmed, "IC_1") ||
		rec.ResumeFixes[0].Push != pushEffect(1, head, fix, store.ReviewEffectConfirmed) {
		t.Fatalf("next review lost the confirmed fix: %+v", rec)
	}
	if dec.Action != ResumeActionReview || dec.Round != 2 || dec.HeadSHA != fix || dec.FixSHA != "" {
		t.Fatalf("decision = %+v, want the round 2 review of the pushed fix", dec)
	}
}

func TestDrainLostCommentResponseStaysPending(t *testing.T) {
	errLost := errors.New("comment response lost")
	for _, tc := range []struct {
		name    string
		verdict *runner.ReviewResult
		landed  bool
		action  ResumeAction
	}{
		{"request for changes that landed", requestChanges(), true, ResumeActionFix},
		{"approval that landed", approve(), true, ResumeActionPromote},
		{"request for changes that never landed", requestChanges(), false, ""},
		{"approval that never landed", approve(), false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rev := &fakeReviewer{results: []*runner.ReviewResult{tc.verdict, approve()}}
			coder := successCoder()
			d := newDrainLoop(t, 3, rev, coder)
			rev.onCall = stopOnReview(d.c)
			d.w.onPost = func(*commentWorld, int, string) (bool, error) { return tc.landed, errLost }
			d.run(t, reviewCanceled)
			if rev.calls != 1 || coder.calls != 0 || len(d.w.posts) != 1 || len(d.gh.pushes) != 0 || len(d.gh.labels) != 0 || d.gh.readies != 0 {
				t.Fatalf("reviews %d, fixes %d, posts %d, pushes %v, labels %v, readies %d",
					rev.calls, coder.calls, len(d.w.posts), d.gh.pushes, d.gh.labels, d.gh.readies)
			}
			d.requireLog(t, "review comment unconfirmed during shutdown")
			head := publishedSHA(0)
			dec, rec, err := d.decide(t)
			wantPhase(t, "unproven comment", rec, store.ReviewPhaseVerdict, 1, head, "")
			wantCoverage(t, "unproven comment", rec, store.ReviewCoverageIntentsV1)
			wantEffects(t, "unproven comment", rec, commentEffect(t, d.marker(1, head), store.ReviewEffectPending, ""))
			if !tc.landed {
				wantAuthRefusal(t, err, ResumeRefusedUnsettled)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if dec.Action != tc.action || dec.reviewCommentID != "IC_1" || !pendingResumeComment(ResumeAuthorization{Decision: dec, Record: rec}) {
				t.Fatalf("decision = %+v, want a readback of IC_1 before %s", dec, tc.action)
			}
		})
	}
}

func TestLostCommentResponseOutsideDrainLapses(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}
	coder := successCoder()
	rl, w := newMarkedLoop(t, 3, rev, coder)
	w.onPost = func(_ *commentWorld, n int, _ string) (bool, error) {
		if n == 1 {
			return true, errors.New("comment response lost")
		}
		return true, nil
	}
	coder.onCall = func() { wantCoverage(t, "fix after a lost comment response", rl.load(t), store.ReviewCoverageLapsed) }
	if got := rl.run(context.Background()); got != reviewApproved || coder.calls != 1 {
		t.Fatalf("outcome = %v, fixes = %d", got, coder.calls)
	}
}

type drainResume struct {
	*resumeExecutionFixture
	t    *testing.T
	stop func()
}

func newDrainResume(t *testing.T) *drainResume {
	f := newResumeExecutionFixture(t, ordinaryUndispatchedReview, "")
	f.cfg.Reviewer.MaxRounds = 3
	f.work.reviewer.results = []*runner.ReviewResult{requestChanges(), approve()}
	d := &drainResume{resumeExecutionFixture: f, t: t, stop: func() {}}
	check := f.work.reviewer.onCall
	f.work.reviewer.onCall = func() {
		check()
		d.stop()
	}
	f.work.coderDoes(func(n int, _, dir string) (*runner.CoderResult, error) {
		d.stop()
		commitFix(t, dir, fmt.Sprintf("drain-fix-%d.txt", n))
		return fixSuccess()
	})
	return d
}

func (d *drainResume) drain(head string, stopOnTurn bool) ResumeResult {
	d.t.Helper()
	c := shutdown.New(context.Background())
	d.stop = func() {}
	if stopOnTurn {
		d.stop = func() { c.Stop() }
	} else {
		c.Stop()
	}
	result, err := d.run(c.Execution(), head)
	d.stop = func() {}
	if !shutdown.IsStopped(err) || c.Execution().Err() != nil {
		d.t.Fatalf("drained resume = %+v, %v; want stopped by shutdown", result, err)
	}
	return result
}

func (d *drainResume) want(effects []string, fixes, reviews int) {
	d.t.Helper()
	if !slices.Equal(d.effects, effects) || d.work.coder.calls() != fixes || d.work.reviewer.calls != reviews {
		d.t.Fatalf("effects %v, fixes %d, reviews %d; want %v, %d, %d", d.effects, d.work.coder.calls(), d.work.reviewer.calls, effects, fixes, reviews)
	}
}

func TestRunResumeDeliversTurnsFinishedDuringShutdown(t *testing.T) {
	d := newDrainResume(t)
	result := d.drain(d.work.head, true)
	d.want([]string{"comment", "push"}, 1, 0)
	fix := d.work.remoteHead()
	if result.Action != ResumeActionReview || result.Round != 2 || result.Target.Head != fix {
		t.Fatalf("stopped before %s round %d at %s, want the round 2 review of %s", result.Action, result.Round, result.Target.Head, fix)
	}
	if rec := d.record(); rec.Phase != store.ReviewPhasePush || rec.Round != 1 || rec.FixSHA != fix {
		t.Fatalf("record after the drained fix = %+v", rec)
	}

	result = d.drain(fix, true)
	d.want([]string{"comment", "push", "comment"}, 1, 1)
	if result.Action != ResumeActionFix || result.Round != 2 {
		t.Fatalf("stopped before %s round %d, want the round 2 fix", result.Action, result.Round)
	}
	rec := d.record()
	if rec.Phase != store.ReviewPhaseVerdict || rec.Round != 2 || rec.HeadSHA != fix ||
		len(rec.Effects) == 0 || rec.Effects[len(rec.Effects)-1].State != store.ReviewEffectConfirmed {
		t.Fatalf("record after the drained review = %+v", rec)
	}

	d.drain(fix, false)
	d.want([]string{"comment", "push", "comment"}, 1, 1)
	if after := d.record(); after.Revision != rec.Revision {
		t.Fatalf("a resume after the first step changed the record: %+v", after)
	}

	result, err := d.run(context.Background(), fix)
	if err != nil {
		t.Fatal(err)
	}
	d.verifyReady(t, result, 3, 2, "comment", "push", "comment", "push", "comment", "ready")
}

func TestRunResumeApprovalDuringShutdownReachesReady(t *testing.T) {
	d := newDrainResume(t)
	d.work.reviewer.results = []*runner.ReviewResult{approve()}
	d.drain(d.work.head, true)
	fix := d.work.remoteHead()
	c := shutdown.New(context.Background())
	d.stop = func() { c.Stop() }
	result, err := d.run(c.Execution(), fix)
	if err != nil || !c.Stopping() {
		t.Fatalf("drained approval = %+v, %v", result, err)
	}
	d.verifyReady(t, result, 2, 1, "comment", "push", "comment", "ready")
}

func TestDrainWorkerKeepsUnconfirmedReviewForResume(t *testing.T) {
	d := newDrainEnv(t, "unheld", true)
	d.cfg.Reviewer.Binary = testcmd.Install(t, filepath.Join(d.bin, "reviewer"), "drain-reviewer", "hold")
	d.cfg.Reviewer.Skill = "skill.md"
	if got := d.run(); got != ResultCanceled {
		t.Fatalf("result %v, want stopped by shutdown\n%s", got, logText(d.logs))
	}
	if reviews := strings.Count(d.read(filepath.Join(d.bin, "reviews")), "review"); reviews != 1 {
		t.Fatalf("reviews = %d, want the admitted one only", reviews)
	}
	if turns := strings.Count(d.read(filepath.Join(d.bin, "turns")), "turn"); turns != 1 {
		t.Fatalf("coder turns = %d, want only the implementation", turns)
	}
	if comments := strings.Count(d.read(d.events), "comment"); comments != 1 {
		t.Fatalf("review comments = %d, want one", comments)
	}
	if testcmd.Exists(d.gh + ".ready-9") {
		t.Fatal("the PR was marked ready although its review comment is unconfirmed")
	}
	d.requireLog("review comment unconfirmed during shutdown", "pr_url="+testPRURL)
	rec, err := d.recs.Load(9)
	if err != nil {
		t.Fatal(err)
	}
	head := gitFixture(t, d.remote, "rev-parse", "refs/heads/"+d.branch())
	m := ReviewMarker{Repo: "o/r", PR: 9, HeadSHA: head, Round: 1, Kind: ReviewMarkerReview}
	wantPhase(t, "worker drain", rec, store.ReviewPhaseVerdict, 1, head, "")
	wantCoverage(t, "worker drain", rec, store.ReviewCoverageIntentsV1)
	wantEffects(t, "worker drain", rec, commentEffect(t, m, store.ReviewEffectPending, ""))
	if d.registry.watched(testPRURL) {
		t.Fatal("the slot kept the Draft PR")
	}
}

func TestResumeStepStartsNoTurnDuringShutdown(t *testing.T) {
	f := newResumeStepFixture(t)
	before := f.remoteHead()
	res := f.run(stoppedExecution())
	if res.Outcome != ResumeStepCanceled || res.Reason != ResumeStepStopRequested || !shutdown.IsStopped(res.Err) ||
		res.Calls != 0 || f.coder.calls() != 0 || f.reviewer.calls != 0 {
		t.Fatalf("step = %+v, fixes %d, reviews %d", res, f.coder.calls(), f.reviewer.calls)
	}
	if f.remoteHead() != before {
		t.Fatal("a refused step published a commit")
	}
}

func drainedSecondFix(t *testing.T) *resumeExecutionFixture {
	t.Helper()
	f := newResumeExecutionFixture(t, func(t *testing.T, head string) ResumeInput {
		in := reviewRow(t, head)
		in.Record, in.RecordErr = store.ReviewRecord{}, store.ErrReviewRecordMissing
		return in
	}, "")
	f.cfg.Reviewer.MaxRounds = 3
	f.work.reviewer.onCall = nil
	rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), requestChanges()}}
	coder := successCoder()
	coder.result.Branch = strPtr(rsBranch)
	stop := shutdown.New(context.Background())
	coder.onCall = func() {
		if coder.calls == 2 {
			stop.Stop()
		}
	}
	gh := &fakeGH{}
	gh.headFn = func(int) (string, error) {
		if coder.calls == 2 {
			return f.work.head, nil
		}
		return publishedSHA(coder.calls), nil
	}
	l := newTestLoop(t, 3, rev, coder, gh)
	l.issue.Number, l.prURL, l.branch = 97, rsPR, rsBranch
	l.snapshot = func(_ context.Context, _, _ string) (github.PRSnapshot, error) {
		s := draftSnapshot(gh.publishedHead())
		s.URL, s.Number, s.HeadRefName = rsPR, handoffPR, rsBranch
		return s, nil
	}
	logs := &syncBuffer{}
	l.logger = slog.New(slog.NewTextHandler(logs, nil))
	l.checkpoint = newReviewCheckpoint(f.recs, 97, rsPR, rsBranch, l.logger)
	client := f.gh.client()
	l.checkpoint.reads = commentReads{evidence: client.FetchPREligibilityEvidence, history: client.FetchPRHistory}
	l.comment = func(_ context.Context, _, _, body string) error {
		f.gh.set(func(g *authGH) { g.head = gh.publishedHead() })
		f.post(body)
		return nil
	}
	if got := l.run(stop.Execution()); got != reviewCanceled || len(gh.pushes) != 2 || gh.publishedHead() != f.work.head {
		t.Fatalf("drain = %v, pushes = %v, head = %s, log = %s", got, gh.pushes, gh.publishedHead(), logText(logs))
	}
	f.gh.set(func(g *authGH) { g.head = f.work.head })
	reopenLegacyRecords(t, f.authEnv)
	return f
}

func TestResumeAfterSecondDrainedFixPublishesOnce(t *testing.T) {
	f := drainedSecondFix(t)
	f.interrupt(t, "comment", f.work.head)
	if len(f.work.reviewer.prompts) != 1 || strings.Count(f.work.reviewer.prompts[0], "add a test for X") != 2 || !strings.Contains(f.work.reviewer.prompts[0], "fix pushed at "+f.work.head) {
		t.Fatal("resumed review did not receive both verified rounds")
	}
	if rec := f.record(); rec.Round != 3 || len(rec.ResumeFixes) != 2 || len(rec.Effects) != 1 || rec.Effects[0].State != store.ReviewEffectPending {
		t.Fatalf("interrupted publication = %+v", rec)
	}
	result, err := f.run(context.Background(), f.work.head)
	if err != nil {
		t.Fatal(err)
	}
	if result.Target.Head != f.work.head || f.gh.draft || f.work.reviewer.calls != 1 || f.work.coder.calls() != 0 ||
		!slices.Equal(f.effects, []string{"comment", "comment", "comment", "ready"}) ||
		!strings.Contains(f.bodies[2], "round 3/3") || !strings.Contains(f.bodies[2], f.work.head) {
		t.Fatalf("result = %+v, effects = %v, reviews = %d", result, f.effects, f.work.reviewer.calls)
	}
	if _, err := f.recs.Load(handoffPR); !errors.Is(err, store.ErrReviewRecordMissing) {
		t.Fatalf("record after Ready: %v", err)
	}
}

func TestResumeAfterDrainedFixRejectsEditedFirstReview(t *testing.T) {
	f := drainedSecondFix(t)
	f.gh.set(func(g *authGH) { g.comments[0].Edited = true; g.comments[0].LastEditedAt = g.comments[1].CreatedAt })
	_, err := f.run(context.Background(), f.work.head)
	wantAuthRefusal(t, err, ResumeRefusedUnsettled)
	if f.work.reviewer.calls != 0 || !slices.Equal(f.effects, []string{"comment", "comment"}) {
		t.Fatalf("edited first review allowed work: %v", f.effects)
	}
}
