package delivery

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

func checkPhaseEvents(t *testing.T, run store.RunSummary, want ...store.PhaseEvent) {
	t.Helper()
	if run.Phases == nil || !slices.Equal(run.Phases.Events, want) {
		t.Fatalf("run phases = %+v, want events %+v", run.Phases, want)
	}
}

func TestPhaseTelemetryPublication(t *testing.T) {
	for name, kind := range map[string]string{"created": store.ReadyConfirmed, "supplied": store.ReadyObserved} {
		t.Run(name, func(t *testing.T) {
			e := newMatrixEnv(t, matrixCell{supplied: name == "supplied"}, "resolve", false)
			clock, _ := steppedClock()
			env := startTeleEnv(t, 1, clock)
			tr := env.tele.beginIssue(1, e.issue())
			logger := discardLogger()
			w := issueWorker{cfg: e.cfg, repoRoot: e.repo, logDir: e.logDir, wm: e.wm, registry: e.registry, logger: logger}
			pub, result, stop := w.publishIssue(withTrace(context.Background(), tr), logger, e.issue(), "Workflow prompt", e.dir, w.newCoder("issue-7", logger), e.response(), "")
			if stop || pub.prURL != testPRURL || (e.created() == "") != e.cell.supplied {
				t.Fatalf("publication = %+v, result %v, stopped %v", pub, result, stop)
			}
			tr.finishIssue(ResultMerged)
			checkPhaseEvents(t, runForIssue(t, env.runs(), matrixIssue), store.PhaseEvent{Time: clock(), Kind: kind, HeadSHA: e.headLocal()})
		})
	}
}

func TestPhaseTelemetryReviewMergeDuringRepair(t *testing.T) {
	for _, path := range []string{"CI", "CI in Draft", "conflict in Draft"} {
		t.Run(path, func(t *testing.T) {
			clock, advance := steppedClock()
			env := startTeleEnv(t, 1, clock)
			loop := newTestLoop(t, 3, &fakeReviewer{results: []*runner.ReviewResult{approve()}}, successCoder(), &fakeGH{})
			tr := env.tele.beginIssue(1, loop.issue)
			tr.published(loop.prURL, loop.branch)
			ctx := withTrace(context.Background(), tr)
			if got := loop.run(ctx); got != reviewApproved {
				t.Fatalf("review = %v", got)
			}
			head := publishedSHA(0)
			want := []store.PhaseEvent{{Time: clock(), Kind: store.ReadyConfirmed, HeadSHA: head}}
			advance(10 * time.Minute)
			e := newRepairEnv(head, head)
			r := ciTestRepairer(e)
			s := snap("MERGEABLE", "OPEN", head)
			r.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
				if path == "CI in Draft" && s.IsDraft {
					advance(time.Minute)
					s.State = "MERGED"
				}
				if s.State == "MERGED" {
					s.IsDraft = false
				}
				return s, nil
			}
			e.onCoder = func(context.Context) {
				advance(10 * time.Minute)
				if path != "CI in Draft" {
					s.State = "MERGED"
				}
			}
			draft := func(context.Context, string, string) error {
				want = append(want, store.PhaseEvent{Time: clock(), Kind: store.RepairDraft, HeadSHA: head})
				s.IsDraft = true
				return nil
			}
			tr.observeCI(s, github.CIStatus{Conclusion: github.CIFailed})
			var action conflictAction
			if path == "conflict in Draft" {
				want = append(want, store.PhaseEvent{Time: clock(), Kind: store.RepairConflict, HeadSHA: head})
				s.Mergeable = "CONFLICTING"
				action = resolvePublishedConflict(ctx, discardLogger(), r, true, draft, nil)
			} else {
				want = append(want, store.PhaseEvent{Time: clock(), Kind: store.RepairCI, HeadSHA: head})
				r.newCICoder = r.newCoder
				var err error
				action, err = r.runCI(ctx, s, &github.CIFailure{RunID: 5, Attempt: 1}, filepath.Join(t.TempDir(), "state"), true, draft, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
			}
			if !action.stop || action.outcome != monitorMerged {
				t.Fatalf("repair = %+v", action)
			}
			tr.finishIssue(ResultMerged)
			checkPhaseEvents(t, runForIssue(t, env.runs(), 7), want...)
			file, err := store.ReadTasks(env.store().TasksPath())
			if err != nil || len(file.Tasks) != 1 {
				t.Fatalf("tasks = %+v, %v", file, err)
			}
			p := file.Tasks[0].Phases
			var unknown []store.UnknownWait
			if path != "CI" {
				unknown = []store.UnknownWait{{Reason: store.WaitAfterReady}}
			}
			if p.AfterReady != 10*time.Minute || p.AfterReadyUnknown != (path != "CI") || len(p.HumanWaits) != 0 || !slices.Equal(p.UnknownWaits, unknown) {
				t.Fatalf("phases = %+v", p)
			}
		})
	}
}

func TestPhaseTelemetryHeldPromotion(t *testing.T) {
	for name, kind := range map[string]string{"success": store.ReadyConfirmed, "lost response": store.ReadyObserved} {
		t.Run(name, func(t *testing.T) {
			p := newLegacyPromotionFixture(t, true)
			if name == "lost response" {
				p.promote = func() error {
					p.landReady(handoffBy)
					return errors.New("response lost")
				}
			}
			clock, _ := steppedClock()
			env := startTeleEnv(t, 1, clock)
			d := New(Options{Config: p.cfg, Owner: "o", Repo: "r", Slots: 1, Once: true, ReviewRecords: p.recs, Telemetry: env.tele, Logger: discardLogger()})
			result, err := d.runForegroundResume(context.Background(), 1, p.auth, &ResumeStep{})
			if err != nil || p.ready.Load() != 1 || p.removals.Load() != 1 {
				t.Fatalf("promotion = %+v, %v", result, err)
			}
			checkPhaseEvents(t, runForIssue(t, env.runs(), result.Issue), store.PhaseEvent{Time: clock(), Kind: kind, HeadSHA: p.target.Head})
		})
	}
}

func TestPhaseTelemetryPendingRepair(t *testing.T) {
	f := newRepairableReadyConflict(t)
	f.worker.reviewEnabled = false
	clock, advance := steppedClock()
	env := startTeleEnv(t, 2, clock)
	f.pending.registry = newPRRegistry()
	f.pending.trace = env.tele.beginRecovered(github.PRIssueClaim{PRURL: rsPR, IssueNumber: 97, HeadRef: rsBranch, HeadSHA: f.head})
	observed := clock()
	advance(time.Minute)
	repair := clock()
	read := f.pending.observer.snapshot
	f.pending.observer.snapshot = func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
		advance(time.Second)
		return read(ctx, repo, url)
	}
	f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
		advance(time.Minute)
		writeFixture(t, dir, fixtureTasks, "- [x] 1.1 Done\n- [x] 1.2 Open\n")
		return fixSuccess()
	})
	if got := f.repair(readypr.Repair{Head: f.head, Conflict: true}); got != "" || f.remoteHead() == f.head || f.snapshot.IsDraft {
		t.Fatalf("repair outcome %s, snapshot %+v", got, f.snapshot)
	}
	f.pending.Finish(readypr.Merged)
	checkPhaseEvents(t, runForIssue(t, env.runs(), 97),
		store.PhaseEvent{Time: observed, Kind: store.ReadyObserved, HeadSHA: f.head},
		store.PhaseEvent{Time: repair, Kind: store.RepairConflict, HeadSHA: f.head},
		store.PhaseEvent{Time: clock(), Kind: store.ReadyConfirmed, HeadSHA: f.remoteHead()})
}

func TestPhaseTelemetryRepair(t *testing.T) {
	for _, path := range []string{"idle", "conflict", "CI"} {
		t.Run(path, func(t *testing.T) {
			clock, advance := steppedClock()
			env := startTeleEnv(t, 1, clock)
			old, head := publishedSHA(0), publishedSHA(1)
			e := newRepairEnv(old, old)
			e.onCoder = func(context.Context) { advance(time.Minute) }
			s := snap("CONFLICTING", "OPEN", old)
			start := clock()
			kind := store.RepairConflict
			var want []store.PhaseEvent
			if path == "idle" {
				p, _ := fakePublished(e, false, nil, old)
				p.tele = env.tele
				action, err := p.repair(context.Background(), s, &prRepairState{})
				if err != nil || action.stop || action.head != head {
					t.Fatalf("repair = %+v, %v", action, err)
				}
			} else {
				tr := env.tele.beginIssue(1, &github.Issue{Number: 7})
				tr.published(s.URL, s.HeadRefName)
				script := scriptedMonitor{snaps: []github.PRSnapshot{s, snap("", "MERGED", head)}}
				m := script.monitor(old)
				m.onConflict = func(ctx context.Context, _ github.PRSnapshot) conflictAction {
					return resolvePublishedConflict(ctx, discardLogger(), e.repairer(testPRURL), false, nil, nil)
				}
				if path == "CI" {
					kind = store.RepairCI
					script.snaps[0].Mergeable = "MERGEABLE"
					m.onCI = func(ctx context.Context, snap github.PRSnapshot, _ *prRepairState) (conflictAction, error) {
						r := ciTestRepairer(e)
						r.newCICoder = r.newCoder
						return r.runCI(ctx, snap, &github.CIFailure{RunID: 5, Attempt: 1}, filepath.Join(t.TempDir(), "state"), false, nil, nil, nil)
					}
				}
				if got := m.run(withTrace(context.Background(), tr)); got != monitorMerged || m.state.currentHead() != head {
					t.Fatalf("monitor = %v, head %q", got, m.state.currentHead())
				}
				tr.finishIssue(ResultMerged)
				want = append(want, store.PhaseEvent{Time: start, Kind: store.ReadyObserved, HeadSHA: old})
			}
			want = append(want, store.PhaseEvent{Time: start, Kind: kind, HeadSHA: old},
				store.PhaseEvent{Time: clock(), Kind: store.ReadyConfirmed, HeadSHA: head})
			checkPhaseEvents(t, runForIssue(t, env.runs(), 7), want...)
		})
	}
}
