package delivery

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

func TestPublishedPRAdmission(t *testing.T) {
	head := publishedSHA(0)
	pr := publishedPR{repo: "o/r", url: testPRURL, branch: "feat/issue-7-x"}
	for _, tc := range []struct {
		name   string
		change func(*github.PRSnapshot)
	}{
		{"unverified URL", func(s *github.PRSnapshot) { s.URLVerified = false }},
		{"other PR", func(s *github.PRSnapshot) { s.Number++ }},
		{"other repository", func(s *github.PRSnapshot) { s.URL = "https://github.com/o/other/pull/9" }},
		{"unknown state", func(s *github.PRSnapshot) { s.State = "" }},
		{"fork or deleted repository", func(s *github.PRSnapshot) { s.SameRepo = false }},
		{"other base", func(s *github.PRSnapshot) { s.BaseRefName = "release" }},
		{"other branch", func(s *github.PRSnapshot) { s.HeadRefName = "feat/other" }},
		{"missing head", func(s *github.PRSnapshot) { s.HeadSHA = "" }},
		{"missing stage", func(s *github.PRSnapshot) { s.DraftKnown = false }},
		{"unexpected Draft", func(s *github.PRSnapshot) { s.IsDraft = true }},
		{"incomplete labels", func(s *github.PRSnapshot) { s.LabelsComplete = false }},
		{"unnamed label", func(s *github.PRSnapshot) { s.Labels = []string{""} }},
		{"manual hold", func(s *github.PRSnapshot) { s.Labels = []string{"Needs-Human-Review"} }},
		{"operational stop", func(s *github.PRSnapshot) { s.Labels = []string{automationStoppedLabel} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := snap("CONFLICTING", "OPEN", head)
			tc.change(&s)
			if err := pr.admit(s, head); !errors.Is(err, errPRWriteBlocked) {
				t.Fatalf("admission error = %v, want blocked", err)
			}
		})
	}

	s := snap("CONFLICTING", "OPEN", head)
	if err := pr.admit(s, head); err != nil {
		t.Fatalf("active PR with no attribution: %v", err)
	}
	pr.recoveredLabels = map[string]struct{}{"agent:codex": {}}
	if err := pr.admit(s, head); !errors.Is(err, errPRWriteBlocked) {
		t.Fatalf("recovered PR with no attribution: %v", err)
	}
	s.Labels = []string{"agent:codex"}
	pr.branch = github.ArchiveBranchName(5)
	s.HeadRefName, s.MilestoneNumber = pr.branch, 5
	if err := pr.admit(s, head); err != nil {
		t.Fatalf("attributed archive PR with matching milestone: %v", err)
	}
	pr.branch += "-other"
	s.HeadRefName = pr.branch
	if err := pr.admit(s, head); !errors.Is(err, errPRWriteBlocked) {
		t.Fatalf("noncanonical archive branch: %v", err)
	}
}

func TestRecoveredConflictRevalidatesAfterPreparingWorkspace(t *testing.T) {
	for _, tc := range []struct {
		name    string
		archive bool
		change  func(*github.PRSnapshot)
	}{
		{"manual hold", false, func(s *github.PRSnapshot) { s.Labels = append(s.Labels, needsHumanReviewLabel) }},
		{"attribution removed", false, func(s *github.PRSnapshot) { s.Labels = nil }},
		{"attribution replaced", false, func(s *github.PRSnapshot) { s.Labels = []string{"agent:claude"} }},
		{"archive attribution replaced", true, func(s *github.PRSnapshot) { s.Labels = []string{"agent:claude"} }},
		{"changed stage", false, func(s *github.PRSnapshot) { s.IsDraft = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			head := publishedSHA(0)
			e := newRepairEnv(head, head)
			p, calls := fakePublished(e, true, nil, head)
			p.attributed = true
			s := snap("CONFLICTING", "OPEN", head)
			s.Labels = []string{"agent:codex"}
			wantCalls := 3
			if tc.archive {
				s.HeadRefName, s.MilestoneNumber = github.ArchiveBranchName(5), 5
				wantCalls = 2
			}
			fresh := s
			prepare := p.prepare
			p.prepare = func(ctx context.Context, n int, branch string) (string, string, func(), error) {
				tc.change(&fresh)
				return prepare(ctx, n, branch)
			}
			newRepairer := p.newRepairer
			p.newRepairer = func(dir, branch, url, subject, prompt string, logger *slog.Logger) *conflictRepairer {
				r := newRepairer(dir, branch, url, subject, prompt, logger)
				r.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) { return fresh, nil }
				return r
			}
			action, err := p.repair(context.Background(), s, &prRepairState{})
			if !errors.Is(err, errRepairSkipped) || action.stop || action.escalate != "" ||
				len(*calls) != wantCalls || (*calls)[wantCalls-1] != "release" || len(e.coderPrompts)+len(e.pushes) != 0 {
				t.Fatalf("action=%+v err=%v calls=%v coder runs=%d pushes=%v", action, err, *calls, len(e.coderPrompts), e.pushes)
			}
		})
	}
}

func TestIssueMonitorRevalidatesConflictReports(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake gh requires /bin/sh")
	}
	const script = `#!/bin/sh
set -eu
case "$1 $2" in
  "pr comment") printf 'comment\n' >> "$FACTORY_REPORT_WRITES" ;;
  "label list") printf '[]\n' ;;
  "label create") ;;
  "pr edit") printf 'label\n' >> "$FACTORY_REPORT_WRITES" ;;
  *) exit 1 ;;
esac
`
	for _, tc := range []struct {
		name           string
		incomplete     bool
		holdOnCheckout bool
		holdOnLabel    bool
		wantWrites     string
	}{
		{name: "unknown labels at external head", incomplete: true},
		{name: "hold added during failed checkout", holdOnCheckout: true},
		{name: "verified external head", wantWrites: "comment\nlabel\n"},
		{name: "hold added after comment", holdOnLabel: true, wantWrites: "comment\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			writes := filepath.Join(dir, "writes")
			t.Setenv("PATH", dir)
			t.Setenv("FACTORY_REPORT_WRITES", writes)
			head := publishedSHA(0)
			e := newRepairEnv(head, head)
			r := e.repairer(testPRURL)
			current := snap("CONFLICTING", "OPEN", publishedSHA(1))
			current.LabelsComplete = !tc.incomplete
			if tc.holdOnCheckout {
				current.HeadSHA = head
			}
			r.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
				s := current
				if tc.holdOnLabel {
					if _, err := os.Stat(writes); err == nil {
						s.Labels = []string{needsHumanReviewLabel}
					}
				}
				return s, nil
			}
			w := &issueWorker{cfg: &config.Config{Repo: r.repo}}
			m := w.newMonitor(nil, "", r.workDir, r.branch, r.prURL, r, discardLogger())
			m.snapshot = r.snapshot
			m.checkoutHead = func(context.Context) (string, error) {
				current.Labels = []string{needsHumanReviewLabel}
				return "", errors.New("checkout changed")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if got := m.run(ctx); got != monitorEscalated {
				t.Fatalf("outcome = %v, want escalation", got)
			}
			log, err := os.ReadFile(writes)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			if string(log) != tc.wantWrites {
				t.Fatalf("writes = %q, want %q", log, tc.wantWrites)
			}
		})
	}
}

func TestIdleRepairReportsOnItsNewDraft(t *testing.T) {
	head := publishedSHA(0)
	e := newRepairEnv(head, head)
	e.coderErr = errors.New("repair failed")
	p, _ := fakePublished(e, true, nil, head)
	p.attributed = true
	read := func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
		s, err := e.snapshot(ctx, repo, url)
		s.Labels = []string{"agent:codex"}
		return s, err
	}
	newRepairer := p.newRepairer
	p.newRepairer = func(dir, branch, url, subject, prompt string, logger *slog.Logger) *conflictRepairer {
		r := newRepairer(dir, branch, url, subject, prompt, logger)
		r.snapshot = read
		return r
	}
	gh := &fakeGH{}
	writes := prWrites{snapshot: read, comment: gh.comment, addLabel: gh.addLabelIf}
	p.report = newConflictReporter(discardLogger(), writes)
	pr := trackedPR(9, head)
	pr.HeadRef = e.publishedBranch
	c := &conflictReconciler{
		repo: p.repo, registry: newPRRegistry(), logger: discardLogger(),
		listOpen: func(context.Context) ([]github.PullRequest, error) { return []github.PullRequest{pr}, nil },
		snapshot: read, repair: p.repair, report: reconcilerReport(discardLogger(), p.repo, p.report, writes),
	}
	if got := c.onIdle(context.Background()); !got.Failed || len(gh.comments) != 1 || len(gh.labels) != 1 || !e.draft {
		t.Fatalf("idle result=%+v comments=%v labels=%v draft=%v", got, gh.comments, gh.labels, e.draft)
	}
}

func TestIdleExternalConflictReportsWhenFreshAdmissionPasses(t *testing.T) {
	for _, tc := range []struct {
		name string
		pr   int
		held bool
	}{
		{"fresh human hold", 9, true},
		{"eligible on first read", 10, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := trackedPR(tc.pr, publishedSHA(1))
			registry := newPRRegistry()
			state := registry.acquire(pr.URL)
			state.expectedHead = publishedSHA(0)
			registry.release(pr.URL)
			held := tc.held
			gh := &fakeGH{}
			writes := prWrites{
				snapshot: func(_ context.Context, repo, url string) (github.PRSnapshot, error) {
					if repo != pr.HeadRepo || url != pr.URL {
						t.Errorf("client for %s read %s in %s", pr.URL, url, repo)
					}
					s := idleSnapshot(pr, "CONFLICTING")
					if held {
						s.Labels = append(s.Labels, needsHumanReviewLabel)
					}
					return s, nil
				},
				comment: gh.comment, addLabel: gh.addLabelIf,
			}
			c := &conflictReconciler{
				repo: pr.HeadRepo, registry: registry, logger: discardLogger(),
				report:   reconcilerReport(discardLogger(), pr.HeadRepo, nil, writes),
				listOpen: func(context.Context) ([]github.PullRequest, error) { return []github.PullRequest{pr}, nil },
				snapshot: func(context.Context, string, string) (github.PRSnapshot, error) {
					return idleSnapshot(pr, "CONFLICTING"), nil
				},
			}
			t.Parallel()

			ctx := context.Background()
			c.onIdle(ctx)
			if held && len(gh.comments)+len(gh.labels) != 0 {
				t.Fatalf("held PR received comments=%v labels=%v", gh.comments, gh.labels)
			}
			if !held && (len(gh.comments) != 1 || len(gh.labels) != 1) {
				t.Fatalf("eligible PR received comments=%v labels=%v, want one of each", gh.comments, gh.labels)
			}
			held = false
			c.onIdle(ctx)
			c.onIdle(ctx)
			if len(gh.comments) != 1 || len(gh.labels) != 1 {
				t.Fatalf("expected one report after admission, got comments=%v labels=%v", gh.comments, gh.labels)
			}
		})
	}
}

func TestConflictPushRevalidatesAfterCoder(t *testing.T) {
	for _, tc := range []struct {
		name   string
		quota  bool
		change func(*github.PRSnapshot, context.CancelFunc)
		want   gateResult
	}{
		{"hold during normal repair", false, func(s *github.PRSnapshot, _ context.CancelFunc) {
			s.Labels = []string{needsHumanReviewLabel}
		}, gateBlocked},
		{"archive milestone changed after resume", true, func(s *github.PRSnapshot, _ context.CancelFunc) {
			s.MilestoneNumber++
		}, gateBlocked},
		{"canceled during snapshot", false, func(_ *github.PRSnapshot, cancel context.CancelFunc) {
			cancel()
		}, gateCanceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			head := publishedSHA(0)
			e := newRepairEnv(head, head)
			e.publishedBranch = github.ArchiveBranchName(5)
			e.coderBranch = e.publishedBranch
			r := e.repairer(testPRURL)
			r.branch = e.publishedBranch
			if tc.quota {
				e.coderErrs = []error{quotaErr(time.Time{})}
				r.waitProvider = func(context.Context, string) error { return nil }
			}
			r.snapshot = func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
				s, err := e.snapshot(ctx, repo, url)
				if e.head != head {
					tc.change(&s, cancel)
				}
				return s, err
			}
			if got := r.ensureClean(ctx, nil); got != tc.want {
				t.Fatalf("gate=%v (%s), want %v", got, r.failure, tc.want)
			}
			if len(e.pushes) != 0 || r.repairs != 1 || r.expectedHead != head || e.head == head {
				t.Fatalf("pushes=%v repairs=%d expected=%s local=%s", e.pushes, r.repairs, r.expectedHead, e.head)
			}
		})
	}
}

func TestReviewWritesRevalidateAfterWork(t *testing.T) {
	for _, tc := range []struct {
		name   string
		fix    bool
		change func(*github.PRSnapshot, context.CancelFunc)
		want   reviewOutcome
	}{
		{"hold before Ready", false, func(s *github.PRSnapshot, _ context.CancelFunc) {
			s.Labels = []string{automationStoppedLabel}
		}, reviewEscalated},
		{"incomplete labels after fix", true, func(s *github.PRSnapshot, _ context.CancelFunc) {
			s.LabelsComplete = false
		}, reviewEscalated},
		{"canceled during fix snapshot", true, func(_ *github.PRSnapshot, cancel context.CancelFunc) {
			cancel()
		}, reviewCanceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			rev := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
			if tc.fix {
				rev.results[0] = requestChanges()
			}
			coder := successCoder()
			gh := &fakeGH{}
			l := newTestLoop(t, 3, rev, coder, gh)
			l.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
				s := draftSnapshot(publishedSHA(0))
				if coder.calls > 0 || (!tc.fix && len(gh.comments) > 0) {
					tc.change(&s, cancel)
				}
				return s, nil
			}
			if outcome := l.run(ctx); outcome != tc.want {
				t.Fatalf("outcome=%v, want %v", outcome, tc.want)
			}
			if len(gh.comments) != 1 || len(gh.pushes)+len(gh.labels)+gh.readies != 0 {
				t.Fatalf("comments=%v pushes=%v labels=%v ready=%d", gh.comments, gh.pushes, gh.labels, gh.readies)
			}
		})
	}
}

func TestReviewEscalationRevalidatesBeforeLabel(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*github.PRSnapshot)
		want   reviewOutcome
	}{
		{"manual hold", func(s *github.PRSnapshot) { s.Labels = append(s.Labels, needsHumanReviewLabel) }, reviewEscalated},
		{"promoted", func(s *github.PRSnapshot) { s.IsDraft = false }, reviewEscalated},
		{"closed", func(s *github.PRSnapshot) { s.State = "CLOSED" }, reviewClosed},
		{"merged", func(s *github.PRSnapshot) { s.State = "MERGED" }, reviewMerged},
		{"attribution replaced", func(s *github.PRSnapshot) { s.Labels = []string{"agent:claude"} }, reviewEscalated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			head := publishedSHA(0)
			gh := &fakeGH{}
			l := newTestLoop(t, 1, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}, successCoder(), gh)
			l.conflicts = newRepairEnv(head).repairer(testPRURL)
			l.conflicts.recoveredLabels = map[string]struct{}{"agent:codex": {}}
			l.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
				s := draftSnapshot(head)
				s.Labels = []string{"agent:codex"}
				if len(gh.comments) == 2 {
					tc.change(&s)
				}
				return s, nil
			}
			if got := l.run(context.Background()); got != tc.want {
				t.Fatalf("outcome = %v, want %v", got, tc.want)
			}
			if len(gh.comments) != 2 || len(gh.labels) != 0 || l.handedOff() {
				t.Fatalf("comments=%v labels=%v handed off=%v", gh.comments, gh.labels, l.handedOff())
			}
		})
	}
}

func TestRecoveredReviewFixRevalidatesAttributionAfterQuota(t *testing.T) {
	head := publishedSHA(0)
	coder := &fakeCoder{err: quotaErr(time.Time{})}
	gh := &fakeGH{}
	l := newTestLoop(t, 3, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}, coder, gh)
	l.conflicts = newRepairEnv(head).repairer(testPRURL)
	l.conflicts.recoveredLabels = map[string]struct{}{"agent:codex": {}}
	agent := "agent:codex"
	l.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
		s := draftSnapshot(head)
		s.Labels = []string{agent}
		return s, nil
	}
	l.waitProvider = func(context.Context, string) error {
		agent = "agent:claude"
		return nil
	}
	if got := l.run(context.Background()); got != reviewEscalated {
		t.Fatalf("outcome = %v, want escalation without a PR report", got)
	}
	if coder.calls != 1 || len(gh.comments) != 1 || len(gh.labels)+len(gh.pushes)+gh.readies != 0 {
		t.Fatalf("fix attempts=%d comments=%v labels=%v pushes=%v ready=%d", coder.calls, gh.comments, gh.labels, gh.pushes, gh.readies)
	}
}

func TestConflictPushRetriesTransientReadWithoutRerunningCoder(t *testing.T) {
	for _, tc := range []struct {
		name     string
		failures int
		want     gateResult
		pushes   int
	}{
		{"one failed read", 1, gateRepaired, 1},
		{"read keeps failing", len(previousHeadRetryDelays) + 1, gateBlocked, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			head := publishedSHA(0)
			e := newRepairEnv(head, head)
			r := e.repairer(testPRURL)
			failures := tc.failures
			var slept []time.Duration
			r.sleep = func(_ context.Context, d time.Duration) error {
				slept = append(slept, d)
				return nil
			}
			r.snapshot = func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
				// Only the read right before the push fails.
				if e.head != head && failures > 0 {
					failures--
					return github.PRSnapshot{}, errors.New("temporary GitHub failure")
				}
				return e.snapshot(ctx, repo, url)
			}
			if got := r.ensureClean(context.Background(), nil); got != tc.want {
				t.Fatalf("gate=%v (%s), want %v", got, r.failure, tc.want)
			}
			if len(e.coderPrompts) != 1 || len(e.pushes) != tc.pushes {
				t.Fatalf("coder runs=%d pushes=%v, want one coder run and %d pushes", len(e.coderPrompts), e.pushes, tc.pushes)
			}
			if want := min(tc.failures, len(previousHeadRetryDelays)); len(slept) != want {
				t.Fatalf("retry delays = %v, want %d bounded retries", slept, want)
			}
		})
	}
}

func TestConflictPushReadRetryStopsOnCancellationAndDenial(t *testing.T) {
	head := publishedSHA(0)
	t.Run("canceled while waiting", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		e := newRepairEnv(head, head)
		r := e.repairer(testPRURL)
		r.sleep = func(ctx context.Context, _ time.Duration) error {
			cancel()
			return ctx.Err()
		}
		r.snapshot = func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
			if e.head != head {
				return github.PRSnapshot{}, errors.New("temporary GitHub failure")
			}
			return e.snapshot(ctx, repo, url)
		}
		if got := r.ensureClean(ctx, nil); got != gateCanceled || len(e.pushes) != 0 {
			t.Fatalf("gate=%v pushes=%v, want canceled without a push", got, e.pushes)
		}
	})
	t.Run("denied read is not retried", func(t *testing.T) {
		e := newRepairEnv(head, head)
		r := e.repairer(testPRURL)
		r.sleep = func(context.Context, time.Duration) error {
			t.Error("a denial must not be retried")
			return nil
		}
		reads := 0
		r.snapshot = func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
			s, err := e.snapshot(ctx, repo, url)
			if e.head != head {
				reads++
				s.Labels = []string{needsHumanReviewLabel}
			}
			return s, err
		}
		if got := r.ensureClean(context.Background(), nil); got != gateBlocked || len(e.pushes) != 0 || reads == 0 {
			t.Fatalf("gate=%v pushes=%v reads=%d, want blocked without a push", got, e.pushes, reads)
		}
	})
}

func TestReviewEscalationRevalidatesAfterLabelPreparation(t *testing.T) {
	head := publishedSHA(0)
	gh := &fakeGH{}
	l := newTestLoop(t, 1, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}, successCoder(), gh)
	held := false
	l.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
		s := draftSnapshot(head)
		if held {
			s.Labels = []string{needsHumanReviewLabel}
		}
		return s, nil
	}
	l.addLabel = func(ctx context.Context, repo, url, label string, guard func(context.Context) error) error {
		held = true // a human adds the hold while the label is looked up or created
		return gh.addLabelIf(ctx, repo, url, label, guard)
	}
	if got := l.run(context.Background()); got != reviewEscalated {
		t.Fatalf("outcome = %v, want %v", got, reviewEscalated)
	}
	if len(gh.labels) != 0 || l.handedOff() {
		t.Fatalf("labels=%v handed off=%v, want no label and no clean handoff", gh.labels, l.handedOff())
	}
}

func TestConflictReportRevalidatesAfterLabelPreparation(t *testing.T) {
	head := publishedSHA(0)
	listed := trackedPR(7, head)
	pr := publishedPR{repo: "o/r", url: listed.URL, branch: listed.HeadRef}
	for _, tc := range []struct {
		name       string
		change     func(*github.PRSnapshot)
		wantLabels int
	}{
		{"unchanged", func(*github.PRSnapshot) {}, 1},
		{"manual hold", func(s *github.PRSnapshot) { s.Labels = []string{needsHumanReviewLabel} }, 0},
		{"head changed", func(s *github.PRSnapshot) { s.HeadSHA = publishedSHA(1) }, 0},
		{"closed", func(s *github.PRSnapshot) { s.State = "CLOSED" }, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gh := &fakeGH{}
			prepared := false
			report := newConflictReporter(discardLogger(), prWrites{
				snapshot: func(context.Context, string, string) (github.PRSnapshot, error) {
					s := idleSnapshot(listed, "CONFLICTING")
					if prepared {
						tc.change(&s)
					}
					return s, nil
				},
				comment: gh.comment,
				addLabel: func(ctx context.Context, repo, url, label string, guard func(context.Context) error) error {
					prepared = true
					return gh.addLabelIf(ctx, repo, url, label, guard)
				},
			})
			if !report(context.Background(), pr, head, conflictPushFailed) || len(gh.comments) != 1 || len(gh.labels) != tc.wantLabels {
				t.Fatalf("comments=%v labels=%v, want one comment and %d labels", gh.comments, gh.labels, tc.wantLabels)
			}
		})
	}
}

func TestReviewFixPushRetriesOnlyFailedReads(t *testing.T) {
	for _, tc := range []struct {
		name     string
		failures int  // failed reads between the fix and its push
		hold     bool // a manual hold appears after the fix
		cancel   bool
		want     reviewOutcome
		pushes   int
		sleeps   int
	}{
		{name: "transient failure", failures: 1, want: reviewApproved, pushes: 1, sleeps: 1},
		{name: "exhausted retries", failures: 100, want: reviewEscalated, sleeps: len(previousHeadRetryDelays)},
		{name: "canceled while waiting", failures: 100, cancel: true, want: reviewCanceled, sleeps: 1},
		{name: "denial is not retried", hold: true, want: reviewEscalated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}
			coder := successCoder()
			gh := &fakeGH{}
			l := newTestLoop(t, 3, rev, coder, gh)
			failures, sleeps := tc.failures, 0
			l.snapshot = func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
				afterFix := coder.calls > 0 && len(gh.pushes) == 0
				if afterFix && failures > 0 {
					failures--
					return github.PRSnapshot{}, errors.New("temporary GitHub failure")
				}
				s, err := gh.snapshot(ctx, repo, url)
				if afterFix && tc.hold {
					s.Labels = []string{needsHumanReviewLabel}
				}
				return s, err
			}
			l.sleep = func(ctx context.Context, _ time.Duration) error {
				sleeps++
				if tc.cancel {
					cancel()
				}
				return ctx.Err()
			}
			if got := l.run(ctx); got != tc.want {
				t.Fatalf("outcome = %v, want %v", got, tc.want)
			}
			if coder.calls != 1 || len(gh.pushes) != tc.pushes || sleeps != tc.sleeps {
				t.Fatalf("coder runs=%d pushes=%v sleeps=%d, want 1 run, %d pushes, %d sleeps", coder.calls, gh.pushes, sleeps, tc.pushes, tc.sleeps)
			}
		})
	}
}
