package delivery

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

func TestVerifiedReadyWorkerHandoff(t *testing.T) {
	for _, name := range []string{"without review", "with review", "refused", "canceled before activation"} {
		t.Run(name, func(t *testing.T) {
			e, w, bin := retainedWorker(t)
			env := startTeleEnv(t, 1, nil)
			w.tele, w.logDir = env.tele, e.logDir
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
			offers, settlements := 0, 0
			var pending *PendingReadyPR
			w.reserveReady = func(_ context.Context, url string) ReadyReservation {
				offers++
				if url != testPRURL || !testcmd.Exists(e.dir) || !testcmd.Exists(filepath.Join(bin, "closed")) || !e.registry.watched(url) {
					t.Fatal("offered before coder shutdown or without checkout and PR ownership")
				}
				if name == "with review" && !testcmd.Exists(e.gh+".ready-9") {
					t.Fatal("offered before review approval and Ready promotion")
				}
				if name == "refused" {
					testcmd.Write(merged, "")
					return nil
				}
				return func(p *PendingReadyPR) { settlements++; pending = p }
			}
			got := w.run(readypr.WithHandoff(ctx, handoff), 1, *e.issue())
			if offers != 1 || settlements != 0 || testcmd.Exists(e.dir) {
				t.Fatalf("worker returned %s, offers %d, settlements %d, checkout exists %v", got, offers, settlements, testcmd.Exists(e.dir))
			}
			if name == "refused" {
				if got != ResultMerged || handoff.Start != nil || e.registry.watched(testPRURL) {
					t.Fatal("refusal did not continue inline through merge")
				}
				return
			}
			if got != ResultTransferred || handoff.Start == nil || e.registry.acquire(testPRURL) != nil {
				t.Fatal("worker failed to transfer exclusive ownership")
			}
			want := readypr.Merged
			if name == "canceled before activation" {
				cancel()
				want = readypr.Canceled
			}
			completed := 0
			handoff.Start(ctx, func(outcome readypr.Outcome) {
				if outcome != want {
					t.Errorf("terminal outcome %s, want %s", outcome, want)
				}
				completed++
			})
			if settlements != 1 {
				t.Fatalf("settlements = %d", settlements)
			}
			if want == readypr.Merged {
				if pending == nil || !pending.trace.sum.SlotReleased() || pending.issue != matrixIssue || pending.trace.finished || pending.observer.state.expectedHead != gitFixture(t, e.remote, "rev-parse", "refs/heads/"+fixtureBranch()) {
					t.Fatal("pending PR lost its run or published head")
				}
				const secondPR = "https://github.com/o/r/pull/10"
				t.Setenv("FIXTURE_CREATE_URL", secondPR)
				w.reserveReady = func(_ context.Context, url string) ReadyReservation {
					if url != secondPR || !e.registry.watched(testPRURL) {
						t.Fatal("second publication displaced the first PR")
					}
					return func(second *PendingReadyPR) { second.Finish(readypr.Merged) }
				}
				second := &readypr.Handoff{}
				if got := w.run(readypr.WithHandoff(ctx, second), 1, github.Issue{Number: 8}); got != ResultTransferred {
					t.Fatalf("second worker returned %s", got)
				}
				second.Start(ctx, func(outcome readypr.Outcome) {
					if outcome != readypr.Merged {
						t.Errorf("second PR ended %s", outcome)
					}
				})
				if e.registry.watched(secondPR) || !e.registry.watched(testPRURL) || pending.trace.finished {
					t.Fatal("completion in the reused slot retired the wrong PR")
				}
				pending.Finish(readypr.Merged)
				pending.Finish(readypr.Closed)
			} else if pending != nil {
				t.Fatal("canceled transfer activated its watcher")
			}
			if completed != 1 || e.registry.watched(testPRURL) {
				t.Fatal("terminal outcome did not retire the registry entry exactly once")
			}
		})
	}
}

func TestReadyHandoffAbortsOnCleanupFailureOrCancellation(t *testing.T) {
	for _, name := range []string{"cleanup failed", "canceled during cleanup"} {
		t.Run(name, func(t *testing.T) {
			pr := publishedPR{repo: "o/r", url: testPRURL, branch: "feat/issue-7-x"}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			errCleanup := errors.New("checkout removal failed")
			quarantined, aborted := false, false
			handoff := &readypr.Handoff{Quarantine: func(err error) { quarantined = errors.Is(err, errCleanup) }}
			w := &issueWorker{registry: newPRRegistry(), reserveReady: func(context.Context, string) ReadyReservation {
				return func(p *PendingReadyPR) { aborted = p == nil }
			}}
			state := w.registry.acquire(pr.url)
			state.expectedHead = publishedSHA(0)
			read := func(context.Context, string, string) (github.PRSnapshot, error) {
				s := snap("MERGEABLE", "OPEN", state.expectedHead)
				s.HeadRefName = pr.branch
				return s, nil
			}
			result, done := w.transferReady(readypr.WithHandoff(ctx, handoff), 7, pr, state, read, func() error {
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
			if !done || result != want || !aborted || handoff.Start != nil || quarantined != (want == ResultFailed) {
				t.Fatalf("result %s done %v aborted %v quarantined %v", result, done, aborted, quarantined)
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
	var pending *PendingReadyPR
	d.worker.reserveReady = func(context.Context, string) ReadyReservation {
		if _, err := f.recs.Load(target.PR); !errors.Is(err, store.ErrReviewRecordMissing) || f.gh.draft {
			t.Fatalf("offered before retirement or Ready: %v", err)
		}
		return func(pr *PendingReadyPR) { pending = pr }
	}
	handoff := &readypr.Handoff{}
	parent, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	ctx := readypr.WithHandoff(parent, handoff)
	req := store.ResumeRequest{ID: "test-request", PR: target.PR, ObservedSHA: target.Head}
	if got := p.runContinuous(ctx, 1, req, false, f.work.step, discardLogger()); got != ResultTransferred {
		t.Fatalf("resume = %s", got)
	}
	p.Release()
	if !d.ResumeWatched(target) || p.Reserve() || handoff.Start == nil || handoff.PR != readypr.Identify(target.Repo, target.PR) {
		t.Fatal("worker exit dropped the resumed claim")
	}
	var completed int
	handoff.Start(ctx, func(outcome readypr.Outcome) {
		completed++
		if outcome != readypr.Merged {
			t.Errorf("outcome = %s", outcome)
		}
	})
	if pending == nil || !pending.trace.sum.SlotReleased() || pending.observer.state != state || state.repairs != 2 || state.expectedHead != f.gh.head || state.previousHead != f.work.head || pending.trace.finished {
		t.Fatal("resume transfer lost its state or finished its run")
	}
	pending.Finish(readypr.Merged)
	pending.Finish(readypr.Closed)
	runs := env.runs()
	if completed != 1 || d.ResumeWatched(target) || len(runs) != 1 || runs[0].Status != store.StatusSucceeded || runs[0].Kind != store.KindResume {
		t.Fatalf("completed %d times, runs = %+v", completed, runs)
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
			w := &issueWorker{registry: newPRRegistry(), reserveReady: func(context.Context, string) ReadyReservation {
				t.Fatal("offered an ineligible PR")
				return nil
			}}
			ctx := readypr.WithHandoff(context.Background(), &readypr.Handoff{})
			read := func(context.Context, string, string) (github.PRSnapshot, error) {
				s := snap("MERGEABLE", "OPEN", m.state.expectedHead)
				change(&s)
				return s, nil
			}
			if _, done := w.transferReady(ctx, 7, m.pr, m.state, read, nil); done {
				t.Fatal("worker gave up its checkout")
			}
		})
	}
}

func TestContinuousResumeKeepsRefusedTransferInline(t *testing.T) {
	f := newResumeExecutionFixture(t, ordinaryUndispatchedReview, "")
	p := prepareReadyResume(t, f, nil)
	refused := false
	p.d.worker.reserveReady = func(context.Context, string) ReadyReservation {
		refused = true
		return nil
	}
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
	handoff := &readypr.Handoff{}
	req := store.ResumeRequest{PR: handoffPR, ObservedSHA: f.work.head}
	got := p.runContinuous(readypr.WithHandoff(parent, handoff), 1, req, false, f.work.step, discardLogger())
	if !refused || got != ResultMerged || handoff.Start != nil {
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
	if got != ResultFailed || retained == nil || !f.gh.draft || handoff.Start != nil || !testcmd.Exists(f.work.wtPath()) {
		t.Fatalf("resume = %s, retained = %v", got, retained)
	}
}
