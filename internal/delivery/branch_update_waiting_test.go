package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/git"
	"dumb-factory/internal/git/gittest"
	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

func claimOf(issue int) claimReader {
	return func(_ context.Context, repo string, number int, head string) (github.PRIssueClaim, error) {
		return github.PRIssueClaim{
			Repo: repo, PRNumber: number, PRURL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number),
			HeadRef: fmt.Sprintf("feat/issue-%d-x", issue), HeadSHA: head, IssueNumber: issue,
		}, nil
	}
}

func contendedClaim(context.Context, string, int, string) (github.PRIssueClaim, error) {
	return github.PRIssueClaim{}, github.ErrUnverifiedClaim
}

type releasedWatch struct {
	*fakeUpdates
	pending *PendingReadyPR
	pr      github.PRSnapshot
	failed  *github.FailedRunAttempt
}

func newReleasedWatch(t *testing.T, claim claimReader) *releasedWatch {
	w := &releasedWatch{fakeUpdates: newFakeUpdates(t), pr: snap("MERGEABLE", "OPEN", publishedSHA(0))}
	w.put = func(string) error { w.pr.HeadSHA = publishedSHA(1); return nil }
	o := readyObserverFixture().updateWith(w.updater(), claim, 7)
	o.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) { return w.pr, nil }
	o.ciStatus = failedRunStatus(func(context.Context, string, github.PRSnapshot) (*github.FailedRunAttempt, error) {
		return w.failed, nil
	})
	w.pending = &PendingReadyPR{observer: o, issue: 7, registry: newPRRegistry(), repair: unexpectedReadyRepair(t)}
	return w
}

func (w *releasedWatch) observe() readypr.Observation {
	o := w.pending.Observe(context.Background())
	w.now = w.now.Add(o.After)
	return o
}

func TestReleasedSlotUpdatesABehindBranch(t *testing.T) {
	w := newReleasedWatch(t, claimOf(7))
	if o := w.observe(); o.Repair.Head != "" || o.Err != nil || o.After != minMonitorRetry || w.puts != 1 {
		t.Fatalf("observation = %+v, updates = %d", o, w.puts)
	}
	w.failed = &github.FailedRunAttempt{RunID: 7, Attempt: 1}
	state := w.pending.observer.state
	if o := w.observe(); o.Repair.Head != publishedSHA(1) || o.Repair.Failed != w.failed || state.expectedHead != publishedSHA(1) {
		t.Fatalf("CI on the updated head = %+v, state = %+v", o, state)
	}
	w.failed, w.pr.Mergeable = nil, "CONFLICTING"
	w.observe()
	if o := w.observe(); o.Repair.Head != publishedSHA(1) || !o.Repair.Conflict {
		t.Fatalf("conflict on the updated head = %+v", o)
	}
	if w.puts != 1 || state.repairs != 0 || state.externalHead != "" {
		t.Fatalf("updates = %d, state = %+v", w.puts, state)
	}
}

func TestReleasedSlotHoldsRepairsWhileAnUpdateLands(t *testing.T) {
	for _, mergeable := range []string{"MERGEABLE", "CONFLICTING"} {
		t.Run(mergeable, func(t *testing.T) {
			w := newReleasedWatch(t, claimOf(7))
			w.put = func(string) error { return errors.New("gh: Bad Gateway (HTTP 502)") }
			w.observe()
			w.failed, w.pr.Mergeable = &github.FailedRunAttempt{RunID: 7, Attempt: 1}, mergeable
			start := w.now
			for i := 0; i < 20; i++ {
				o := w.observe()
				if o.Repair.Head == "" {
					continue
				}
				if w.now.Sub(start) < branchUpdateSettle-2*minMonitorRetry || o.Repair.Conflict != (mergeable == "CONFLICTING") {
					t.Fatalf("repair = %+v after %v", o.Repair, w.now.Sub(start))
				}
				return
			}
			t.Fatal("the lost update blocked repairs")
		})
	}
}

func TestReleasedSlotSendsOneUpdateUntilItSettles(t *testing.T) {
	w := newReleasedWatch(t, claimOf(7))
	w.put = func(string) error { return nil }
	var sent []time.Time
	for i := 0; i < 100; i++ {
		before, at := w.puts, w.now
		if o := w.pending.Observe(context.Background()); o.Repair.Head != "" || o.Err != nil {
			t.Fatalf("observation = %+v", o)
		}
		if w.puts != before {
			sent = append(sent, at)
		}
		if i%2 == 1 {
			w.now = w.now.Add(minMonitorRetry)
		}
	}
	if len(sent) != branchUpdateAttempts {
		t.Fatalf("updates at %v, want %d", sent, branchUpdateAttempts)
	}
	for i := 1; i < len(sent); i++ {
		if wait := sent[i].Sub(sent[i-1]); wait < branchUpdateSettle {
			t.Fatalf("update %d repeated after %v", i, wait)
		}
	}
	w.pr.HeadSHA = publishedSHA(1)
	w.observe()
	if state := w.pending.observer.state; state.expectedHead != publishedSHA(1) || state.externalHead != "" {
		t.Fatalf("the delayed head was not accepted: %+v", state)
	}
}

func TestReleasedSlotRepairsFailedCIBeforeAnUpdate(t *testing.T) {
	w := newReleasedWatch(t, claimOf(7))
	w.failed = &github.FailedRunAttempt{RunID: 7, Attempt: 1}
	if o := w.observe(); o.Repair.Failed == nil || w.puts != 0 {
		t.Fatalf("observation = %+v, updates = %d", o, w.puts)
	}
	w.pending.repair = func(context.Context, int, *PendingReadyPR, readypr.Repair) readypr.Outcome { return "" }
	w.pending.Repair(context.Background(), 1, readypr.Repair{Head: publishedSHA(0), Failed: w.failed})
	if o := w.observe(); o.Repair.Head != "" || w.puts != 1 {
		t.Fatalf("after a repair without a push = %+v, updates = %d", o, w.puts)
	}
}

func TestReleasedSlotLeavesIneligibleBranch(t *testing.T) {
	for name, change := range map[string]func(*releasedWatch){
		"not required":   func(w *releasedWatch) { w.strict = false },
		"draft":          func(w *releasedWatch) { w.pr.IsDraft = true },
		"held":           func(w *releasedWatch) { w.pr.Labels = []string{needsHumanReviewLabel} },
		"foreign head":   func(w *releasedWatch) { w.pr.HeadSHA = publishedSHA(2) },
		"conflict":       func(w *releasedWatch) { w.pr.Mergeable = "CONFLICTING" },
		"labels changed": func(w *releasedWatch) { w.pending.observer.pr.recoveredLabels = map[string]struct{}{"agent:codex": {}} },
		"claim lost":     func(w *releasedWatch) { w.pending.observer.updateWith(w.updater(), contendedClaim, 7) },
	} {
		t.Run(name, func(t *testing.T) {
			w := newReleasedWatch(t, claimOf(7))
			change(w)
			for i := 0; i < 3; i++ {
				w.observe()
			}
			if w.puts != 0 {
				t.Fatalf("updates = %d", w.puts)
			}
		})
	}
}

func TestReleasedSlotReportsMergeWhenVerificationTimesOut(t *testing.T) {
	w := newReleasedWatch(t, claimOf(7))
	w.put = func(string) error { w.pr.HeadSHA, w.pr.State = publishedSHA(1), "MERGED"; return nil }
	w.verify = func(string, string) error { return context.DeadlineExceeded }
	w.observe()
	for i := 1; i <= branchUpdateAttempts; i++ {
		expired, cancel := context.WithTimeout(context.Background(), 0)
		err := w.pending.observer.settleUpdate(expired, w.pr)
		cancel()
		if (err == nil) != (i == branchUpdateAttempts) {
			t.Fatalf("attempt %d = %v", i, err)
		}
	}
}

func TestReadyRepairStartsAtUpdatedHead(t *testing.T) {
	f := newReadyRepairFixture(t)
	gittest.AdvanceOrigin(t, f.remote)
	gitFixture(t, f.clone, "branch", "-f", rsBranch, f.head)
	u := newFakeUpdates(t)
	u.behind = func(head string) int {
		if head == f.head {
			return 1
		}
		return 0
	}
	u.put = func(string) error {
		server := filepath.Join(t.TempDir(), "server")
		gitFixture(t, f.root, "clone", "-q", "-b", rsBranch, f.remote, server)
		gitFixture(t, server, "merge", "-q", "--no-ff", "--no-edit", "origin/main")
		gitFixture(t, server, "push", "-q", "origin", rsBranch)
		return nil
	}
	updates := u.updater()
	updates.verify, updates.repoDir = f.wm.VerifyBranchUpdate, f.clone
	failing := false
	o := f.pending.observer.updateWith(updates, f.worker.claim, 97)
	o.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
		s := f.snapshot
		s.HeadSHA = f.remoteHead()
		return s, nil
	}
	f.worker.client = github.NewClient(func(_ context.Context, args ...string) (string, error) {
		switch call := strings.Join(args, " "); {
		case strings.HasPrefix(call, "api repos/o/r/actions/runs?"):
			if !failing || o.state.expectedHead != f.remoteHead() {
				return `{"total_count":0,"workflow_runs":[]}`, nil
			}
			return strings.NewReplacer(publishedSHA(0), f.remoteHead(), "feat/issue-7-x", rsBranch, `"number": 9`, `"number": 116`).Replace(observedRunsJSON), nil
		case strings.Contains(call, "/attempts/2/jobs?"):
			return ciFailedJobs, nil
		case strings.HasSuffix(call, "--log-failed"):
			return "test failed", nil
		default:
			t.Fatalf("unexpected gh %s", call)
			return "", nil
		}
	})
	o.ciStatus = f.worker.client.CIStatus
	f.worker.reviewEnabled = false
	build := f.worker.newRepairer
	var updated string
	f.worker.newRepairer = func(dir, branch, url, subject string, prompt taskPrompts, l *slog.Logger) *conflictRepairer {
		r := build(dir, branch, url, subject, prompt, l)
		r.newCICoder = func(int) runner.Coder { return f.coder }
		return r
	}
	f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
		if head := gitFixture(t, dir, "rev-parse", "HEAD"); head != updated {
			t.Fatalf("CI repair started at %s, want the updated head %s", head, updated)
		}
		commitFix(t, dir, "ci-fix.txt")
		return fixSuccess()
	})

	f.pending.Observe(context.Background())
	updated = f.remoteHead()
	if u.puts != 1 || updated == f.head {
		t.Fatalf("updates = %d, head = %s", u.puts, updated)
	}
	if got := f.repair(readypr.Repair{Head: f.head, Failed: &github.FailedRunAttempt{RunID: 7, Attempt: 2}}); got != "" || o.state.expectedHead != updated || f.coder.calls() != 0 {
		t.Fatalf("repair of the previous head = %q, state = %+v", got, o.state)
	}
	failing = true
	observed := f.pending.Observe(context.Background())
	if observed.Repair.Failed == nil || observed.Repair.Head != updated {
		t.Fatalf("observation = %+v", observed)
	}
	if got := f.repair(observed.Repair); got != "" || f.coder.calls() != 1 || o.state.expectedHead != f.remoteHead() || f.remoteHead() == updated || o.state.repairs != 0 {
		t.Fatalf("repair = %q, coder calls = %d, state = %+v", got, f.coder.calls(), o.state)
	}
}

func recoverWatch(t *testing.T, e *authEnv, u *fakeUpdates, pr *github.PRSnapshot) *PendingReadyPR {
	t.Helper()
	gh := github.NewClient(func(ctx context.Context, args ...string) (string, error) {
		if strings.Contains(strings.Join(args, " "), "query LaunchVisibility") {
			return `{"data":{"repository":{"nameWithOwner":"o/r","visibility":"PUBLIC"}}}`, nil
		}
		return e.admissionClient(ctx, args...)
	})
	d := New(Options{Config: e.cfg, Owner: "o", Repo: "r", RepairReady: unexpectedReadyRepair(t)})
	d.worker.updates = u.updater()
	recovered, err := d.recoverReady(context.Background(), gh, github.OpenPRClaim{Repo: "o/r", Number: e.gh.pr, URL: pr.URL, Issues: []int{e.gh.issue}})
	if err != nil || recovered == nil {
		t.Fatalf("recovery = %+v, %v", recovered, err)
	}
	p := recovered.Monitor.(*PendingReadyPR)
	p.observer.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) { return *pr, nil }
	p.observer.ciStatus = failedRunStatus(func(context.Context, string, github.PRSnapshot) (*github.FailedRunAttempt, error) { return nil, nil })
	return p
}

func TestRestartedWatchUpdatesAndKeepsUnprovenHeadExternal(t *testing.T) {
	setup := func(t *testing.T) (*authEnv, *fakeUpdates, *github.PRSnapshot) {
		e := newAuthEnv(t, atReview(t))
		e.gh.draft, e.gh.labels = false, []string{"agent:codex"}
		pr := snap("MERGEABLE", "OPEN", e.gh.head)
		pr.Number, pr.URL = e.gh.pr, fmt.Sprintf("https://github.com/o/r/pull/%d", e.gh.pr)
		pr.HeadRefName, pr.Labels = e.gh.branch, e.gh.labels
		u, previous := newFakeUpdates(t), e.gh.head
		u.behind = func(head string) int {
			if head == previous {
				return 1
			}
			return 0
		}
		return e, u, &pr
	}
	t.Run("update after a restart", func(t *testing.T) {
		e, u, pr := setup(t)
		u.put = func(string) error { pr.HeadSHA = publishedSHA(1); return nil }
		p := recoverWatch(t, e, u, pr)
		p.Observe(context.Background())
		if o := p.Observe(context.Background()); o.Err != nil || u.puts != 1 || p.observer.state.expectedHead != publishedSHA(1) {
			t.Fatalf("observation = %+v, updates = %d, state = %+v", o, u.puts, p.observer.state)
		}
	})
	t.Run("claim lost after a restart", func(t *testing.T) {
		e, u, pr := setup(t)
		u.put = func(string) error { t.Error("updated a branch without the issue claim"); return nil }
		p := recoverWatch(t, e, u, pr)
		e.gh.contenders = []int{e.gh.pr + 1}
		p.Observe(context.Background())
		if u.compares != 1 || !strings.Contains(logText(u.logs), "issue claim is not verified") {
			t.Fatalf("comparisons = %d, logs = %s", u.compares, logText(u.logs))
		}
	})
	t.Run("update lands before the restart", func(t *testing.T) {
		e, u, pr := setup(t)
		u.put = func(string) error { pr.HeadSHA = publishedSHA(1); return nil }
		recoverWatch(t, e, u, pr).Observe(context.Background())
		e.gh.head = pr.HeadSHA
		p := recoverWatch(t, e, u, pr)
		if o := p.Observe(context.Background()); o.Err != nil || u.puts != 1 || p.observer.state.expectedHead != publishedSHA(1) {
			t.Fatalf("observation = %+v, updates = %d, state = %+v", o, u.puts, p.observer.state)
		}
	})
	t.Run("update lands after the restart", func(t *testing.T) {
		e, u, pr := setup(t)
		u.put = func(string) error { return errors.New("gh: Bad Gateway (HTTP 502)") }
		recoverWatch(t, e, u, pr).Observe(context.Background())
		p := recoverWatch(t, e, u, pr)
		previous := pr.HeadSHA
		pr.HeadSHA = publishedSHA(1)
		for i := 0; i < 3; i++ {
			var changed *github.HeadMismatchError
			if o := p.Observe(context.Background()); !errors.As(o.Err, &changed) || o.Repair.Head != "" || o.Terminal != "" {
				t.Fatalf("observation = %+v, want an external change", o)
			}
		}
		if u.puts != 1 || len(u.verified) != 0 || p.observer.state.expectedHead != previous {
			t.Fatalf("updates = %d, verified = %v, state = %+v", u.puts, u.verified, p.observer.state)
		}
	})
}

func TestRecoveryKeepsItsFirstHeadAcrossRetries(t *testing.T) {
	e := newAuthEnv(t, atReview(t))
	e.gh.draft, e.gh.labels = false, []string{"agent:codex"}
	first, moved := e.gh.head, publishedSHA(1)
	e.gh.hook = func(kind string, n int) {
		if kind == "claim" && n == 1 {
			e.gh.set(func(g *authGH) { g.head = moved })
		}
	}
	d := New(Options{Config: e.cfg, Owner: "o", Repo: "r", RepairReady: unexpectedReadyRepair(t)})
	listed := github.OpenPRClaim{Repo: "o/r", Number: e.gh.pr, URL: fmt.Sprintf("https://github.com/o/r/pull/%d", e.gh.pr), Issues: []int{e.gh.issue}}
	gh := github.NewClient(e.admissionClient)
	var changed *github.HeadMismatchError
	if recovered, err := d.recoverReady(context.Background(), gh, listed); recovered != nil || !errors.As(err, &changed) {
		t.Fatalf("recovery during a push = %+v, %v", recovered, err)
	}
	if recovered, err := d.recoverReady(context.Background(), gh, listed); recovered != nil || err != nil {
		t.Fatalf("recovery after a push = %+v, %v", recovered, err)
	}
	state := d.registry.acquire(listed.URL)
	if state == nil || state.expectedHead != first {
		t.Fatalf("state = %+v, want the first head %s", state, first)
	}
}

func TestWatchReportsWhoOwnsTheSlotDecision(t *testing.T) {
	for name, tc := range map[string]struct {
		change      func(*releasedWatch)
		hold        readypr.Hold
		provisional bool
	}{
		"ready":            {change: func(*releasedWatch) {}, hold: readypr.HoldAbsent},
		"draft":            {change: func(w *releasedWatch) { w.pr.IsDraft = true }, hold: readypr.HoldPresent},
		"needs a person":   {change: func(w *releasedWatch) { w.pr.Labels = []string{needsHumanReviewLabel} }, hold: readypr.HoldPresent},
		"stopped":          {change: func(w *releasedWatch) { w.pr.Labels = []string{automationStoppedLabel} }, hold: readypr.HoldPresent},
		"partial labels":   {change: func(w *releasedWatch) { w.pr.LabelsComplete = false }, hold: readypr.HoldUnknown, provisional: true},
		"unknown merge":    {change: func(w *releasedWatch) { w.pr.Mergeable = "UNKNOWN" }, hold: readypr.HoldAbsent, provisional: true},
		"foreign head":     {change: func(w *releasedWatch) { w.pr.HeadSHA = publishedSHA(2) }, hold: readypr.HoldAbsent, provisional: true},
		"first conflict":   {change: func(w *releasedWatch) { w.pr.Mergeable = "CONFLICTING" }, hold: readypr.HoldAbsent, provisional: true},
		"unreadable state": {change: func(w *releasedWatch) { w.pending.observer.snapshot = failedSnapshot }, provisional: true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newReleasedWatch(t, claimOf(7))
			tc.change(w)
			if o := w.observe(); o.Hold != tc.hold || o.Provisional != tc.provisional {
				t.Fatalf("observation = %+v, want hold %d and provisional %v", o, tc.hold, tc.provisional)
			}
			if name != "first conflict" {
				return
			}
			if o := w.observe(); !o.Repair.Conflict || o.Provisional {
				t.Fatalf("confirmed conflict = %+v", o)
			}
		})
	}
}

func failedSnapshot(context.Context, string, string) (github.PRSnapshot, error) {
	return github.PRSnapshot{}, errors.New("gh: Bad Gateway (HTTP 502)")
}

type idleWatch struct {
	*fakeUpdates
	c       *conflictReconciler
	listed  github.PullRequest
	current github.PRSnapshot
	checked []string
	repairs []string
	reports []escalationReason
}

func newIdleWatch(t *testing.T) *idleWatch {
	listed := trackedPR(9, publishedSHA(0))
	w := &idleWatch{fakeUpdates: newFakeUpdates(t), listed: listed, current: idleSnapshot(listed, "MERGEABLE")}
	w.put = func(string) error { w.current.HeadSHA = publishedSHA(1); return nil }
	w.restart()
	return w
}

func (w *idleWatch) restart() {
	w.c = &conflictReconciler{
		repo: "o/r", logger: discardLogger(), registry: newPRRegistry(), updates: w.updater(), claim: claimOf(9),
		listOpen: func(context.Context) ([]github.PullRequest, error) { return []github.PullRequest{w.listed}, nil },
		snapshot: func(context.Context, string, string) (github.PRSnapshot, error) { return w.current, nil },
		onCI: func(_ context.Context, s github.PRSnapshot, _ *prRepairState) (conflictAction, error) {
			w.checked = append(w.checked, s.HeadSHA)
			return conflictAction{}, nil
		},
		repair: func(_ context.Context, s github.PRSnapshot, _ *prRepairState) (conflictAction, error) {
			w.repairs = append(w.repairs, s.HeadSHA)
			return conflictAction{head: publishedSHA(3)}, nil
		},
		report: func(_ context.Context, _ github.PRSnapshot, reason escalationReason, _ bool) bool {
			w.reports = append(w.reports, reason)
			return true
		},
	}
}

func (w *idleWatch) pass(after time.Duration) IdleResult {
	res := w.c.onIdle(context.Background())
	w.now = w.now.Add(after)
	return res
}

func (w *idleWatch) state() prRepairState {
	defer w.c.registry.release(w.listed.URL)
	return *w.c.registry.acquire(w.listed.URL)
}

func TestIdleReconciliationUpdatesABehindBranch(t *testing.T) {
	w := newIdleWatch(t)
	if res := w.pass(time.Minute); res != (IdleResult{}) || w.puts != 1 {
		t.Fatalf("first pass = %+v, updates = %d", res, w.puts)
	}
	if res := w.pass(time.Minute); res != (IdleResult{}) || w.state().expectedHead != publishedSHA(1) || w.state().externalHead != "" {
		t.Fatalf("pass with the previous head in the listing = %+v, state = %+v", res, w.state())
	}
	w.listed.HeadSHA = publishedSHA(1)
	w.pass(time.Minute)
	w.current.Mergeable = "CONFLICTING"
	w.pass(time.Minute)
	if want := []string{publishedSHA(0), publishedSHA(1)}; !reflect.DeepEqual(w.checked, want) || !reflect.DeepEqual(w.repairs, want[1:]) {
		t.Fatalf("checked CI on %v, repaired conflicts on %v", w.checked, w.repairs)
	}
	if w.puts != 1 || len(w.reports) != 0 || w.state().repairs != 0 {
		t.Fatalf("updates = %d, reports = %v, state = %+v", w.puts, w.reports, w.state())
	}
}

func TestIdleReconciliationHoldsRepairsWhileAnUpdateLands(t *testing.T) {
	w := newIdleWatch(t)
	w.put = func(string) error { return errors.New("gh: Bad Gateway (HTTP 502)") }
	w.pass(10 * time.Second)
	w.pass(10 * time.Second)
	w.current.Mergeable = "CONFLICTING"
	w.pass(2 * time.Minute)
	if len(w.checked) != 1 || len(w.repairs) != 0 {
		t.Fatalf("checked CI on %v and repaired %v while the update was landing", w.checked, w.repairs)
	}
	w.pass(time.Minute)
	if len(w.repairs) != 1 || len(w.reports) != 0 {
		t.Fatalf("repairs = %v, reports = %v", w.repairs, w.reports)
	}
}

func TestIdleReconciliationLeavesIneligibleBranch(t *testing.T) {
	for name, change := range map[string]func(*idleWatch){
		"not required": func(w *idleWatch) { w.strict = false },
		"claim lost":   func(w *idleWatch) { w.c.claim = contendedClaim },
		"held before the request": func(w *idleWatch) {
			w.behind = func(string) int { w.current.Labels = append(w.current.Labels, needsHumanReviewLabel); return 1 }
		},
		"CI repaired": func(w *idleWatch) {
			w.c.onCI = func(context.Context, github.PRSnapshot, *prRepairState) (conflictAction, error) {
				return conflictAction{head: publishedSHA(3)}, nil
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newIdleWatch(t)
			change(w)
			if w.pass(0); w.puts != 0 || len(w.reports) != 0 {
				t.Fatalf("updates = %d, reports = %v", w.puts, w.reports)
			}
		})
	}
}

func TestIdleReconciliationUpdatesAnArchivePRWithoutAClaim(t *testing.T) {
	w := newIdleWatch(t)
	w.listed.HeadRef, w.listed.MilestoneNumber = github.ArchiveBranchName(5), 5
	w.current = idleSnapshot(w.listed, "MERGEABLE")
	w.c.claim = contendedClaim
	if w.pass(0); w.puts != 1 {
		t.Fatalf("updates = %d, logs = %s", w.puts, logText(w.logs))
	}
}

func TestArchiveUpdatesRunBesideBusySlots(t *testing.T) {
	archive := func(w *idleWatch) {
		w.listed.HeadRef, w.listed.MilestoneNumber = github.ArchiveBranchName(5), 5
		w.current = idleSnapshot(w.listed, "MERGEABLE")
		w.c.claim = contendedClaim
	}
	for name, tc := range map[string]struct {
		change func(*idleWatch)
		puts   int
	}{
		"behind":     {change: archive, puts: 1},
		"issue PR":   {change: func(*idleWatch) {}},
		"conflict":   {change: func(w *idleWatch) { archive(w); w.current.Mergeable = "CONFLICTING" }},
		"unknown":    {change: func(w *idleWatch) { archive(w); w.current.Mergeable = "UNKNOWN" }},
		"held":       {change: func(w *idleWatch) { archive(w); w.current.Labels = append(w.current.Labels, needsHumanReviewLabel) }},
		"other head": {change: func(w *idleWatch) { archive(w); w.current.HeadSHA = publishedSHA(2) }},
		"unreadable": {change: func(w *idleWatch) { archive(w); w.c.snapshot = failedSnapshot }},
		"watched":    {change: func(w *idleWatch) { archive(w); w.c.registry.acquire(w.listed.URL) }},
	} {
		t.Run(name, func(t *testing.T) {
			w := newIdleWatch(t)
			tc.change(w)
			for i := 0; i < 3; i++ {
				w.c.updateArchives(context.Background())
				w.now = w.now.Add(30 * time.Second)
			}
			if w.puts != tc.puts || len(w.checked)+len(w.repairs)+len(w.reports) != 0 {
				t.Fatalf("updates = %d, want %d; checked %v, repaired %v, reported %v", w.puts, tc.puts, w.checked, w.repairs, w.reports)
			}
			if tc.puts == 0 {
				return
			}
			w.listed.HeadSHA = publishedSHA(1)
			if w.pass(0); w.state().expectedHead != publishedSHA(1) || w.state().externalHead != "" || len(w.verified) != 1 {
				t.Fatalf("idle reconciliation lost the update: state = %+v, verified = %v", w.state(), w.verified)
			}
		})
	}
}

func TestRestartedIdleReconciliationKeepsUnprovenHeadExternal(t *testing.T) {
	for name, landed := range map[string]bool{"lands before the restart": true, "lands after the restart": false} {
		t.Run(name, func(t *testing.T) {
			w := newIdleWatch(t)
			w.put = func(string) error { return errors.New("gh: Bad Gateway (HTTP 502)") }
			w.pass(time.Second)
			w.restart()
			w.strict = false
			if !landed {
				w.pass(time.Second)
			}
			w.listed.HeadSHA, w.current.HeadSHA, w.current.Mergeable = publishedSHA(1), publishedSHA(1), "CONFLICTING"
			w.pass(time.Second)
			if landed && (len(w.repairs) != 1 || len(w.reports) != 0) ||
				!landed && (len(w.repairs) != 0 || !reflect.DeepEqual(w.reports, []escalationReason{conflictUnsafe})) {
				t.Fatalf("repairs = %v, reports = %v", w.repairs, w.reports)
			}
			if len(w.verified) != 0 {
				t.Fatalf("verified = %v without a known request", w.verified)
			}
		})
	}
}

func TestRestartedIdleReconciliationKeepsListedHeadAfterFailedRead(t *testing.T) {
	w := newIdleWatch(t)
	w.behind = func(string) int { return 1 }
	read := w.c.snapshot
	w.c.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
		return github.PRSnapshot{}, errors.New("gh: Bad Gateway (HTTP 502)")
	}
	if res := w.pass(time.Minute); !res.Failed {
		t.Fatalf("pass with a failed read = %+v", res)
	}
	w.c.snapshot = read
	w.listed.HeadSHA, w.current.HeadSHA = publishedSHA(1), publishedSHA(1)
	w.pass(time.Minute)
	if state := w.state(); w.puts != 0 || state.expectedHead != publishedSHA(0) || state.externalHead != publishedSHA(1) {
		t.Fatalf("updates = %d, state = %+v", w.puts, state)
	}
}

func TestIdleReconciliationUpdatesAPRClaimedOnlyInItsBody(t *testing.T) {
	for name, tc := range map[string]struct {
		claimed string
		puts    int
	}{
		"verified claim":        {claimed: "feat/search", puts: 1},
		"claim of other branch": {claimed: "feat/other"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newIdleWatch(t)
			env := startTeleEnv(t, 1, nil)
			w.listed.HeadRef = "feat/search"
			w.current = idleSnapshot(w.listed, "MERGEABLE")
			w.c.tele = env.tele
			w.c.claim = func(ctx context.Context, repo string, number int, head string) (github.PRIssueClaim, error) {
				claim, err := claimOf(9)(ctx, repo, number, head)
				claim.HeadRef = tc.claimed
				return claim, err
			}
			w.pass(time.Minute)
			w.pass(time.Minute)
			if w.puts != tc.puts {
				t.Fatalf("updates = %d, logs = %s", w.puts, logText(w.logs))
			}
			if tc.puts == 0 {
				return
			}
			if w.state().expectedHead != publishedSHA(1) {
				t.Fatalf("state = %+v", w.state())
			}
			run := runForIssue(t, env.runs(), 9)
			if got := milestoneKinds(run); !reflect.DeepEqual(got, []string{store.MilestoneHeadChanged, store.MilestoneReady}) {
				t.Fatalf("milestones = %v", got)
			}
			if run.Status != store.StatusSucceeded || run.Summary != store.SummaryReady {
				t.Fatalf("status = %q, summary = %q", run.Status, run.Summary)
			}
			if tasks := env.w.Snapshot().Tasks; len(tasks.Waiting) != 1 || tasks.Waiting[0].IssueNumber != 9 || len(tasks.History) != 0 {
				t.Fatalf("waiting = %+v, history = %+v", tasks.Waiting, tasks.History)
			}
		})
	}
}

func TestArchiveWaitVerifiesAnUpdateRequestedByIdleReconciliation(t *testing.T) {
	for name, tc := range map[string]struct {
		verify error
		want   PROutcome
		head   string
	}{
		"own update":      {want: PRMerged, head: publishedSHA(1)},
		"external change": {verify: git.ErrNotBranchUpdate, want: PRClosed, head: publishedSHA(0)},
	} {
		t.Run(name, func(t *testing.T) {
			pr := testArchivePR(testPRURL, 2)
			w := newIdleWatch(t)
			w.verify = func(string, string) error { return tc.verify }
			w.listed.HeadRef, w.listed.MilestoneNumber = pr.Branch, pr.MilestoneNumber
			w.current = idleSnapshot(w.listed, "MERGEABLE")
			if w.pass(0); w.puts != 1 {
				t.Fatalf("updates = %d, logs = %s", w.puts, logText(w.logs))
			}
			fakeArchiveSnapshots(t, pr)(publishedSHA(1), "MERGED")
			pr.HeadSHA = publishedSHA(1)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			repair := &publishedRepair{repo: "o/r", logger: discardLogger(), updates: w.c.updates}
			got := waitForArchiveMerge(ctx, "o/r", pr, 0, 0, discardLogger(), w.c.registry, repair)
			if got != tc.want || len(w.verified) != 1 || w.state().expectedHead != tc.head {
				t.Fatalf("archive wait = %v, verified = %v, state = %+v", got, w.verified, w.state())
			}
		})
	}
}
