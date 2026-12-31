package delivery

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

func unexpectedReadyRepair(t *testing.T) ReadyRepairFunc {
	return func(context.Context, int, *PendingReadyPR, readypr.Repair) readypr.Outcome {
		t.Error("unexpected PR repair")
		return readypr.Canceled
	}
}

func TestPendingReadyPRFinish(t *testing.T) {
	for _, tc := range []struct {
		outcome readypr.Outcome
		status  store.Status
		summary string
	}{
		{readypr.Merged, store.StatusSucceeded, "merged"},
		{readypr.Closed, store.StatusFailed, "failed"},
		{readypr.Canceled, store.StatusInterrupted, "stopped by shutdown"},
		{readypr.HandedOff, store.StatusEscalated, "handed off to a human after review"},
		{readypr.Escalated, store.StatusEscalated, "escalated to a human"},
	} {
		t.Run(string(tc.outcome), func(t *testing.T) {
			env := startTeleEnv(t, 1, nil)
			p := &PendingReadyPR{observer: readyObserverFixture(), registry: newPRRegistry(),
				trace: env.tele.beginIssue(1, &github.Issue{Number: 7})}
			url := p.observer.pr.url
			p.observer.state = p.registry.acquire(url)
			p.Finish(tc.outcome)
			if p.registry.acquire(url) == nil {
				t.Fatal("terminal monitor kept the registry entry")
			}
			p.Finish(readypr.Closed)
			if !p.registry.watched(url) {
				t.Fatal("duplicate completion released the next owner's registry entry")
			}
			runs := env.runs()
			if len(runs) != 1 || runs[0].Status != tc.status || runs[0].Summary != tc.summary {
				t.Fatalf("completed runs = %+v", runs)
			}
		})
	}
}

func TestVerifiedReadyWorkerHandoff(t *testing.T) {
	for _, name := range []string{"without review", "with review", "refused", "canceled before activation"} {
		t.Run(name, func(t *testing.T) {
			e, w, bin := retainedWorker(t)
			env := startTeleEnv(t, 1, nil)
			w.tele, w.logDir = env.tele, e.logDir
			updates := newFakeUpdates(t)
			updates.strict = false
			w.updates = updates.updater()
			if name == "with review" {
				t.Setenv("FIXTURE_DRAFT", "true")
				w.cfg.Reviewer = &config.ReviewerConfig{AgentConfig: config.AgentConfig{
					Provider: "claude", Skill: "skill.md", Binary: testcmd.Install(t, filepath.Join(bin, "reviewer"), "approving-reviewer"),
				}}
			}
			merged := filepath.Join(bin, "merged")
			t.Setenv("FIXTURE_MERGED_AFTER_CLOSE", merged)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			handoff := &readypr.Handoff{Quarantine: func(err error) { t.Fatalf("cleanup: %v", err) }}
			offers := 0
			w.repairReady = unexpectedReadyRepair(t)
			handoff.Accept = func(id readypr.Identity) bool {
				offers++
				if id != readypr.Identify("o/r", 9) || !testcmd.Exists(e.dir) || !testcmd.Exists(filepath.Join(bin, "closed")) || !e.registry.watched(testPRURL) {
					t.Fatal("offered before coder shutdown or without checkout and PR ownership")
				}
				if name == "with review" && !testcmd.Exists(e.gh+".ready-9") {
					t.Fatal("offered before review approval and Ready promotion")
				}
				if name == "refused" {
					testcmd.Write(merged, "")
					return false
				}
				return true
			}
			got := w.run(readypr.WithHandoff(ctx, handoff), 1, *e.issue())
			if offers != 1 || testcmd.Exists(e.dir) {
				t.Fatalf("worker returned %s, offers %d, checkout exists %v", got, offers, testcmd.Exists(e.dir))
			}
			if name == "refused" {
				if got != ResultMerged || handoff.Monitor != nil || e.registry.watched(testPRURL) {
					t.Fatal("refusal did not continue inline through merge")
				}
				wantWorkerMilestones(t, env, name, gitFixture(t, e.remote, "rev-parse", "refs/heads/"+fixtureBranch()))
				return
			}
			if got != ResultTransferred || handoff.Monitor == nil || e.registry.acquire(testPRURL) != nil {
				t.Fatal("worker failed to transfer exclusive ownership")
			}
			pending := handoff.Monitor.(*PendingReadyPR)
			if pending.observer.updates != w.updates || pending.observer.claimed == nil {
				t.Fatal("pending PR cannot update its branch")
			}
			head := gitFixture(t, e.remote, "rev-parse", "refs/heads/"+fixtureBranch())
			if name == "canceled before activation" {
				cancel()
				if o := pending.Observe(ctx); o.Terminal != readypr.Canceled {
					t.Fatalf("canceled observation = %+v", o)
				}
				pending.Finish(readypr.Canceled)
			} else {
				if pending == nil || !pending.trace.sum.SlotReleased() || pending.issue != matrixIssue || pending.trace.finished || pending.observer.state.expectedHead != gitFixture(t, e.remote, "rev-parse", "refs/heads/"+fixtureBranch()) {
					t.Fatal("pending PR lost its run or published head")
				}
				const secondPR = "https://github.com/o/r/pull/10"
				t.Setenv("FIXTURE_CREATE_URL", secondPR)
				second := &readypr.Handoff{Accept: func(id readypr.Identity) bool {
					if id != readypr.Identify("o/r", 10) || !e.registry.watched(testPRURL) {
						t.Fatal("second publication displaced the first PR")
					}
					return true
				}}
				if got := w.run(readypr.WithHandoff(ctx, second), 1, github.Issue{Number: 8}); got != ResultTransferred {
					t.Fatalf("second worker returned %s", got)
				}
				second.Monitor.Finish(readypr.Merged)
				if e.registry.watched(secondPR) || !e.registry.watched(testPRURL) || pending.trace.finished {
					t.Fatal("completion in the reused slot retired the wrong PR")
				}
				pending.Finish(readypr.Merged)
				pending.Finish(readypr.Closed)
			}
			if e.registry.watched(testPRURL) {
				t.Fatal("terminal outcome did not retire the registry entry exactly once")
			}
			wantWorkerMilestones(t, env, name, head)
		})
	}
}

func TestWorkerLeavesTheSlotWhenItsPRWaitsForAPerson(t *testing.T) {
	for name, held := range map[string][2]string{
		"hold label": {"false", `[{"name":"agent:claude"},{"name":"needs-human-review"}]`},
		"stop label": {"false", `[{"name":"automation-stopped"}]`},
		"draft":      {"true", "[]"},
	} {
		t.Run(name, func(t *testing.T) {
			e, w, bin := retainedWorker(t)
			env := startTeleEnv(t, 1, nil)
			w.tele, w.logDir = env.tele, e.logDir
			w.repairReady = unexpectedReadyRepair(t)
			updates := newFakeUpdates(t)
			updates.strict = false
			w.updates = updates.updater()
			t.Setenv("FIXTURE_HELD_AFTER_CLOSE", filepath.Join(bin, "closed"))
			t.Setenv("FIXTURE_HELD_DRAFT", held[0])
			t.Setenv("FIXTURE_HELD_LABELS", held[1])
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			handoff := &readypr.Handoff{AcceptHeld: func(id readypr.Identity) bool {
				if id != readypr.Identify("o/r", 9) || !testcmd.Exists(e.dir) {
					t.Errorf("offered %v after the checkout was removed", id)
				}
				return true
			}}
			if got := w.run(readypr.WithHandoff(ctx, handoff), 1, *e.issue()); got != ResultTransferred || handoff.PR != readypr.Identify("o/r", 9) {
				t.Fatalf("worker returned %s with PR %v", got, handoff.PR)
			}
			pending := handoff.Monitor.(*PendingReadyPR)
			if testcmd.Exists(e.dir) || !e.registry.watched(testPRURL) || !pending.trace.sum.SlotReleased() || pending.trace.finished {
				t.Fatal("the worker kept the checkout or slot, or lost the PR")
			}
			if o := pending.Observe(ctx); o.Hold != readypr.HoldPresent || o.Err != nil || o.Terminal != "" {
				t.Fatalf("held observation = %+v", o)
			}
			t.Setenv("FIXTURE_HELD_DRAFT", "false")
			t.Setenv("FIXTURE_HELD_LABELS", "[]")
			if o := pending.Observe(ctx); o.Hold != readypr.HoldAbsent || o.Terminal != "" {
				t.Fatalf("observation after the hold = %+v", o)
			}
			t.Setenv("FIXTURE_MERGED_AFTER_CLOSE", filepath.Join(bin, "closed"))
			if o := pending.Observe(ctx); o.Terminal != readypr.Merged {
				t.Fatalf("observation after the merge = %+v", o)
			}
			pending.Finish(readypr.Merged)
			if run := runForIssue(t, env.runs(), matrixIssue); run.Status != store.StatusSucceeded || e.registry.watched(testPRURL) {
				t.Fatalf("finished run = %+v", run)
			}
		})
	}
}

func TestWorkerRetriesTheWorktreeCleanupOfAHeldPR(t *testing.T) {
	for name, cleared := range map[string]bool{"cleared": true, "still blocked": false} {
		t.Run(name, func(t *testing.T) {
			e, w, bin := retainedWorker(t)
			logs := &syncBuffer{}
			w.logDir, w.logger = e.logDir, slog.New(slog.NewTextHandler(logs, nil))
			w.repairReady = unexpectedReadyRepair(t)
			updates := newFakeUpdates(t)
			updates.strict = false
			w.updates = updates.updater()
			t.Setenv("FIXTURE_HELD_AFTER_CLOSE", filepath.Join(bin, "closed"))
			t.Setenv("FIXTURE_HELD_DRAFT", "true")
			t.Setenv("FIXTURE_HELD_LABELS", "[]")
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			blocker := filepath.Join(e.dir, "partial.txt")
			handoff := &readypr.Handoff{AcceptHeld: func(readypr.Identity) bool {
				testcmd.Write(blocker, "unfinished")
				return true
			}}
			result := make(chan Result, 1)
			go func() { result <- w.run(readypr.WithHandoff(ctx, handoff), 1, *e.issue()) }()
			for !strings.Contains(logText(logs), "keeps its slot") {
				if ctx.Err() != nil {
					t.Fatalf("the cleanup did not fail:\n%s", logText(logs))
				}
				time.Sleep(time.Millisecond)
			}
			if cleared {
				if err := os.Remove(blocker); err != nil {
					t.Fatal(err)
				}
			}
			cancel()
			if got := <-result; got != ResultCanceled || handoff.Monitor != nil {
				t.Fatalf("worker returned %s with monitor %v", got, handoff.Monitor)
			}
			text := logText(logs)
			removed, failed := strings.Count(text, "removed worktree"), strings.Count(text, "failed to clean up worktree")
			if testcmd.Exists(e.dir) == cleared || cleared != (removed == 1) || cleared != (failed == 0) || removed+failed != 1 {
				t.Fatalf("checkout exists %v, logged %d removals and %d failures:\n%s", testcmd.Exists(e.dir), removed, failed, text)
			}
		})
	}
}

func TestHeldPRKeepsItsSlotUntilTheWorktreeIsRemoved(t *testing.T) {
	cleanupErr := errors.New("worktree is locked")
	accepted := false
	handoff := &readypr.Handoff{AcceptHeld: func(readypr.Identity) bool { return accepted }}
	ctx := readypr.WithHandoff(context.Background(), handoff)
	w := &issueWorker{registry: newPRRegistry(), repairReady: unexpectedReadyRepair(t)}
	repairer := &conflictRepairer{repo: "o/r", prURL: testPRURL, branch: "feat/issue-7-x", prRepairState: &prRepairState{expectedHead: publishedSHA(0)}}
	cleanups := 0
	cleanup := untilDone(func() error { cleanups++; return cleanupErr })
	leave := w.transferHeld(ctx, discardLogger(), 7, repairer, cleanup)
	held := snap("MERGEABLE", "OPEN", publishedSHA(0))
	held.IsDraft = true
	if leave(held) != heldTransferRefused || cleanups != 0 {
		t.Fatal("cleaned up a PR that the pool did not accept")
	}
	accepted = true
	if leave(held) != heldTransferRetry || cleanups != 1 || handoff.Monitor != nil {
		t.Fatal("left the slot with the worktree in place")
	}
	if leave(held) != heldTransferRetry || cleanups != 2 {
		t.Fatal("did not repeat the failed cleanup")
	}
	cleanupErr = nil
	if leave(held) != heldTransferDone || cleanups != 3 || handoff.Monitor == nil {
		t.Fatal("kept the slot after the cleanup")
	}
	if err := cleanup(); err != nil || cleanups != 3 {
		t.Fatalf("cleaned up again after the PR left its slot: %d cleanups, %v", cleanups, err)
	}
	if w.transferHeld(context.Background(), discardLogger(), 7, repairer, nil) != nil {
		t.Fatal("a pool without held handoffs changed its behavior")
	}
}

func TestConflictingHeldPRWaitsForTheWorktreeCleanup(t *testing.T) {
	head := publishedSHA(0)
	draft := snap("CONFLICTING", "OPEN", head)
	draft.IsDraft = true
	labelled := snap("CONFLICTING", "OPEN", head)
	labelled.Labels = []string{needsHumanReviewLabel}
	foreign := draft
	foreign.HeadSHA = publishedSHA(1)
	accept := &readypr.Handoff{AcceptHeld: func(readypr.Identity) bool { return true }}
	refuse := &readypr.Handoff{AcceptHeld: func(readypr.Identity) bool { return false }}
	for _, tc := range []struct {
		name      string
		handoff   *readypr.Handoff
		snaps     []github.PRSnapshot
		external  string
		onSleep   func(*shutdown.Controller)
		want      monitorOutcome
		cleanups  int
		conflicts int
		waits     int
	}{
		{name: "draft", handoff: accept, snaps: []github.PRSnapshot{draft}, want: monitorTransferred, cleanups: 3, waits: 2},
		{name: "hold label", handoff: accept, snaps: []github.PRSnapshot{labelled}, want: monitorTransferred, cleanups: 3, waits: 2},
		{name: "foreign head", handoff: accept, snaps: []github.PRSnapshot{foreign}, external: foreign.HeadSHA, want: monitorTransferred, cleanups: 3, waits: 2},
		{name: "merged", handoff: accept, snaps: []github.PRSnapshot{draft, snap("", "MERGED", head)}, want: monitorMerged, cleanups: 1, waits: 1},
		{name: "closed", handoff: accept, snaps: []github.PRSnapshot{draft, snap("", "CLOSED", head)}, want: monitorClosed, cleanups: 1, waits: 1},
		{name: "returned", handoff: accept, snaps: []github.PRSnapshot{draft, snap("CONFLICTING", "OPEN", head)}, want: monitorEscalated, cleanups: 1, conflicts: 1, waits: 1},
		{name: "first signal", handoff: accept, snaps: []github.PRSnapshot{draft}, onSleep: func(c *shutdown.Controller) { c.Stop() }, want: monitorCanceled, cleanups: 1, waits: 1},
		{name: "second signal", handoff: accept, snaps: []github.PRSnapshot{draft}, onSleep: (*shutdown.Controller).Force, want: monitorCanceled, cleanups: 1, waits: 1},
		{name: "refused transfer", handoff: refuse, snaps: []github.PRSnapshot{draft}, want: monitorEscalated, conflicts: 1},
		{name: "no held transfers", handoff: &readypr.Handoff{}, snaps: []github.PRSnapshot{draft}, want: monitorEscalated, conflicts: 1},
		{name: "no handoff", snaps: []github.PRSnapshot{draft}, want: monitorEscalated, conflicts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			controller := shutdown.New(parent)
			ctx := controller.Execution()
			if tc.handoff != nil {
				handoff := *tc.handoff
				ctx = readypr.WithHandoff(ctx, &handoff)
			}
			s := &scriptedMonitor{snaps: tc.snaps, action: func(int, github.PRSnapshot) conflictAction {
				return conflictAction{stop: true, outcome: monitorEscalated}
			}}
			m := s.monitor(head)
			m.state.externalHead = tc.external
			m.sleep = func(ctx context.Context, d time.Duration) error {
				s.sleeps = append(s.sleeps, d)
				if tc.onSleep == nil {
					return ctx.Err()
				}
				tc.onSleep(controller)
				return sleepCtx(ctx, d)
			}
			w := &issueWorker{registry: newPRRegistry(), repairReady: unexpectedReadyRepair(t)}
			repairer := &conflictRepairer{repo: "o/r", prURL: testPRURL, branch: m.branch, prRepairState: m.state}
			cleanups := 0
			m.onHold = w.transferHeld(ctx, discardLogger(), 7, repairer, func() error {
				if cleanups++; cleanups < 3 {
					return errors.New("worktree is locked")
				}
				return nil
			})
			got := m.run(ctx)
			if got != tc.want || cleanups != tc.cleanups || s.conflicts != tc.conflicts || len(s.reports) != 0 {
				t.Fatalf("outcome %s after %d cleanups, %d conflict repairs and reports %v, want %s, %d and %d",
					got, cleanups, s.conflicts, s.reports, tc.want, tc.cleanups, tc.conflicts)
			}
			if len(s.sleeps) != tc.waits || slices.ContainsFunc(s.sleeps, func(d time.Duration) bool { return d != m.poll }) {
				t.Fatalf("waits = %v, want %d of %s", s.sleeps, tc.waits, m.poll)
			}
			if parent.Err() != nil {
				t.Fatal("the signal did not end the wait")
			}
		})
	}
}

func wantWorkerMilestones(t *testing.T, env *teleEnv, name, head string) {
	t.Helper()
	want := []string{store.MilestoneClaimed, store.MilestonePublished, store.MilestoneReady, store.MilestoneMerged}
	switch name {
	case "with review":
		want = []string{store.MilestoneClaimed, store.MilestonePublished, store.MilestoneApproved, store.MilestoneReady, store.MilestoneMerged}
	case "canceled before activation":
		want = want[:3]
	}
	r := runForIssue(t, env.runs(), matrixIssue)
	var got []string
	for _, m := range r.DeliveryMilestones {
		got = append(got, m.Kind)
		if m.Kind != store.MilestoneClaimed && (m.PR != 9 || m.PRURL != testPRURL) {
			t.Errorf("milestone without PR identity: %+v", m)
		}
		if (m.Kind == store.MilestoneApproved || m.Kind == store.MilestoneReady) && m.HeadSHA != strings.ToLower(head) {
			t.Errorf("%s milestone on head %q, want %q", m.Kind, m.HeadSHA, head)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("milestones = %v, want %v", got, want)
	}
	if approval, ok := r.CurrentApproval(); ok != (name == "with review") || ok && approval.HeadSHA != strings.ToLower(head) {
		t.Errorf("current approval = %+v, %v", approval, ok)
	}
	if ready, ok := r.CurrentReady(); !ok || ready.HeadSHA != strings.ToLower(head) {
		t.Errorf("confirmed Ready = %+v, %v", ready, ok)
	}
	labels := transitionLabels(r)
	reviewed := slices.ContainsFunc(r.StageTransitions, func(t store.StageTransition) bool { return t.Stage == store.StageReviewing })
	if reviewed && name != "with review" || len(labels) < 3 || labels[0] != string(store.StagePreparingWorktree) || !slices.Contains(labels, "coding/"+stageIDImplementation) {
		t.Errorf("transitions = %v", labels)
	}
	last := "completed=succeeded"
	if name == "canceled before activation" {
		last = "waiting_merge=interrupted(shutdown)"
	}
	if labels[len(labels)-1] != last {
		t.Errorf("final transition = %v, want %s", labels, last)
	}
	checkTransitionOrder(t, r)
	if r.RetryCause != "" {
		t.Errorf("first run marked as retry: %q", r.RetryCause)
	}
}

func TestReadyHandoffAbortsOnCleanupFailureOrCancellation(t *testing.T) {
	for _, name := range []string{"cleanup failed", "canceled during cleanup"} {
		t.Run(name, func(t *testing.T) {
			pr := publishedPR{repo: "o/r", url: testPRURL, branch: "feat/issue-7-x"}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			errCleanup := errors.New("checkout removal failed")
			quarantined := false
			handoff := &readypr.Handoff{Quarantine: func(err error) { quarantined = errors.Is(err, errCleanup) }}
			handoff.Accept = func(readypr.Identity) bool { return true }
			w := &issueWorker{registry: newPRRegistry(), repairReady: unexpectedReadyRepair(t)}
			state := w.registry.acquire(pr.url)
			state.expectedHead = publishedSHA(0)
			read := func(context.Context, string, string) (github.PRSnapshot, error) {
				s := snap("MERGEABLE", "OPEN", state.expectedHead)
				s.HeadRefName = pr.branch
				return s, nil
			}
			result, done := w.transferReady(readypr.WithHandoff(ctx, handoff), 7, pr, state, false, read, func() error {
				if name == "cleanup failed" {
					return errCleanup
				}
				cancel()
				return nil
			})
			want := ResultCanceled
			if name == "cleanup failed" {
				want = ResultFailed
			}
			if !done || result != want || handoff.Monitor != nil || quarantined != (want == ResultFailed) {
				t.Fatalf("result %s done %v quarantined %v", result, done, quarantined)
			}
		})
	}
}

func prepareReadyResume(t *testing.T, f *resumeExecutionFixture, tele *Telemetry) *PreparedResume {
	t.Helper()
	d := New(Options{Config: f.cfg, Owner: "o", Repo: "r", ReviewRecords: f.recs, Telemetry: tele, Logger: discardLogger()})
	target := ResumeTarget{Repo: "o/r", PR: handoffPR, Head: f.work.head}
	a, err := NewResumeEvidenceAuthorizer(f.cfg, github.NewClient(f.runGH), f.recs, target)
	if err != nil {
		t.Fatal(err)
	}
	decision, err := a.preflight(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	p := &PreparedResume{d: d, auth: a, Decision: decision, Issue: github.Issue{Number: 97}, PRURL: a.binding().url}
	if !p.Reserve() {
		t.Fatal("could not reserve the resumed PR")
	}
	t.Cleanup(p.Release)
	return p
}

func TestContinuousResumeTransfersRetiredCheckpoint(t *testing.T) {
	f := newResumeExecutionFixture(t, ordinaryUndispatchedReview, "")
	env := startTeleEnv(t, 1, nil)
	p := prepareReadyResume(t, f, env.tele)
	d, target := p.d, p.auth.target
	state := p.state
	state.repairs = 2
	d.repair.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
		return readyResumeSnapshot(p, f.gh.head), nil
	}
	d.worker.repairReady = unexpectedReadyRepair(t)
	handoff := &readypr.Handoff{Accept: func(readypr.Identity) bool {
		if _, err := f.recs.Load(target.PR); !errors.Is(err, store.ErrReviewRecordMissing) || f.gh.draft {
			t.Fatalf("offered before retirement or Ready: %v", err)
		}
		return true
	}}
	parent, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	ctx := readypr.WithHandoff(parent, handoff)
	req := store.ResumeRequest{ID: "test-request", PR: target.PR, ObservedSHA: target.Head}
	if got := p.runContinuous(ctx, 1, req, false, f.work.step, discardLogger()); got != ResultTransferred {
		t.Fatalf("resume = %s", got)
	}
	p.Release()
	if !d.ResumeWatched(target) || p.Reserve() || handoff.Monitor == nil || handoff.PR != readypr.Identify(target.Repo, target.PR) {
		t.Fatal("worker exit dropped the resumed claim")
	}
	pending := handoff.Monitor.(*PendingReadyPR)
	if pending == nil || !pending.trace.sum.SlotReleased() || pending.observer.pr.recoveredLabels == nil || pending.observer.state != state || state.repairs != 2 || state.expectedHead != f.gh.head || state.previousHead != f.work.head || pending.trace.finished {
		t.Fatal("resume transfer lost its state or finished its run")
	}
	pending.Finish(readypr.Merged)
	pending.Finish(readypr.Closed)
	runs := env.runs()
	if d.ResumeWatched(target) || len(runs) != 1 || runs[0].Status != store.StatusSucceeded || runs[0].Kind != store.KindResume {
		t.Fatalf("runs = %+v", runs)
	}
	wantResumeEvents(t, env.store(), runs[0].RunID, []store.ResumeEvent{
		{RequestID: req.ID, PR: target.PR, HeadSHA: target.Head, Step: string(p.Decision.Action), Round: p.Decision.Round, Reason: "accepted"},
		{RequestID: req.ID, PR: target.PR, HeadSHA: f.gh.head, Step: "promote", Round: 2, Reason: "ready"},
	})
}

func TestReadyTransferRequiresCurrentOpenUnheldHead(t *testing.T) {
	for name, change := range map[string]func(*github.PRSnapshot){
		"draft":      func(s *github.PRSnapshot) { s.IsDraft = true },
		"closed":     func(s *github.PRSnapshot) { s.State = "CLOSED" },
		"unverified": func(s *github.PRSnapshot) { s.URLVerified = false },
		"fork":       func(s *github.PRSnapshot) { s.SameRepo = false },
		"base":       func(s *github.PRSnapshot) { s.BaseRefName = "other" },
		"branch":     func(s *github.PRSnapshot) { s.HeadRefName = "other" },
		"head":       func(s *github.PRSnapshot) { s.HeadSHA = publishedSHA(1) },
		"held":       func(s *github.PRSnapshot) { s.Labels = []string{needsHumanReviewLabel} },
	} {
		t.Run(name, func(t *testing.T) {
			m := readyObserverFixture()
			w := &issueWorker{registry: newPRRegistry(), repairReady: unexpectedReadyRepair(t)}
			handoff := &readypr.Handoff{Accept: func(readypr.Identity) bool {
				t.Fatal("offered an ineligible PR")
				return false
			}}
			ctx := readypr.WithHandoff(context.Background(), handoff)
			read := func(context.Context, string, string) (github.PRSnapshot, error) {
				s := snap("MERGEABLE", "OPEN", m.state.expectedHead)
				change(&s)
				return s, nil
			}
			if _, done := w.transferReady(ctx, 7, m.pr, m.state, false, read, nil); done {
				t.Fatal("worker gave up its checkout")
			}
		})
	}
}

func TestContinuousResumeKeepsRefusedTransferInline(t *testing.T) {
	f := newResumeExecutionFixture(t, ordinaryUndispatchedReview, "")
	p := prepareReadyResume(t, f, nil)
	refused := false
	p.d.worker.repairReady = unexpectedReadyRepair(t)
	handoff := &readypr.Handoff{Accept: func(readypr.Identity) bool {
		refused = true
		return false
	}}
	p.d.repair.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
		s := readyResumeSnapshot(p, f.gh.head)
		if refused {
			if !p.d.registry.watched(p.PRURL) {
				t.Error("resume released the PR before inline monitoring ended")
			}
			s.State = "MERGED"
		}
		return s, nil
	}
	parent, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req := store.ResumeRequest{PR: handoffPR, ObservedSHA: f.work.head}
	got := p.runContinuous(readypr.WithHandoff(parent, handoff), 1, req, false, f.work.step, discardLogger())
	if !refused || got != ResultMerged || handoff.Monitor != nil {
		t.Fatalf("refused resume = %s", got)
	}
}

func TestContinuousResumeQuarantinesRetainedCheckout(t *testing.T) {
	f := newResumeExecutionFixture(t, ordinaryUndispatchedReview, "")
	p := prepareReadyResume(t, f, nil)
	f.work.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
		writeFixture(t, dir, "unfinished.txt", "unfinished")
		return fixSuccess()
	})
	var retained *git.RetainedError
	handoff := &readypr.Handoff{Quarantine: func(err error) {
		if !errors.As(err, &retained) {
			t.Errorf("quarantine cause = %v", err)
		}
	}}
	ctx := readypr.WithHandoff(context.Background(), handoff)
	got := p.runContinuous(ctx, 1, store.ResumeRequest{PR: handoffPR, ObservedSHA: f.work.head}, false, f.work.step, discardLogger())
	if got != ResultFailed || retained == nil || !f.gh.draft || handoff.Monitor != nil || !testcmd.Exists(f.work.wtPath()) {
		t.Fatalf("resume = %s, retained = %v", got, retained)
	}
}
