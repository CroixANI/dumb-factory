package main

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
		change func(*runner.PRSnapshot)
	}{
		{"unverified URL", func(s *runner.PRSnapshot) { s.URLVerified = false }},
		{"other PR", func(s *runner.PRSnapshot) { s.Number++ }},
		{"other repository", func(s *runner.PRSnapshot) { s.URL = "https://github.com/o/other/pull/9" }},
		{"unknown state", func(s *runner.PRSnapshot) { s.State = "" }},
		{"fork or deleted repository", func(s *runner.PRSnapshot) { s.SameRepo = false }},
		{"other base", func(s *runner.PRSnapshot) { s.BaseRefName = "release" }},
		{"other branch", func(s *runner.PRSnapshot) { s.HeadRefName = "feat/other" }},
		{"missing head", func(s *runner.PRSnapshot) { s.HeadSHA = "" }},
		{"missing stage", func(s *runner.PRSnapshot) { s.DraftKnown = false }},
		{"unexpected Draft", func(s *runner.PRSnapshot) { s.IsDraft = true }},
		{"incomplete labels", func(s *runner.PRSnapshot) { s.LabelsComplete = false }},
		{"unnamed label", func(s *runner.PRSnapshot) { s.Labels = []string{""} }},
		{"manual hold", func(s *runner.PRSnapshot) { s.Labels = []string{"Needs-Human-Review"} }},
		{"operational stop", func(s *runner.PRSnapshot) { s.Labels = []string{automationStoppedLabel} }},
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
		change  func(*runner.PRSnapshot)
	}{
		{"manual hold", false, func(s *runner.PRSnapshot) { s.Labels = append(s.Labels, needsHumanReviewLabel) }},
		{"attribution removed", false, func(s *runner.PRSnapshot) { s.Labels = nil }},
		{"attribution replaced", false, func(s *runner.PRSnapshot) { s.Labels = []string{"agent:claude"} }},
		{"archive attribution replaced", true, func(s *runner.PRSnapshot) { s.Labels = []string{"agent:claude"} }},
		{"changed stage", false, func(s *runner.PRSnapshot) { s.IsDraft = true }},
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
				r.snapshot = func(context.Context, string, string) (runner.PRSnapshot, error) { return fresh, nil }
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
			r.snapshot = func(context.Context, string, string) (runner.PRSnapshot, error) {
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
	read := func(ctx context.Context, repo, url string) (runner.PRSnapshot, error) {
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
	p.report = newConflictReporter(discardLogger(), read, gh.comment, gh.addLabel)
	pr := trackedPR(9, head)
	pr.HeadRef = e.publishedBranch
	c := &conflictReconciler{
		repo: p.repo, registry: newPRRegistry(), logger: discardLogger(),
		listOpen: func(context.Context) ([]github.PullRequest, error) { return []github.PullRequest{pr}, nil },
		snapshot: read, repair: p.repair, report: p.report,
	}
	if got := c.onIdle(context.Background()); !got.failed || len(gh.comments) != 1 || len(gh.labels) != 1 || !e.draft {
		t.Fatalf("idle result=%+v comments=%v labels=%v draft=%v", got, gh.comments, gh.labels, e.draft)
	}
}

func TestIdleExternalConflictReportsWhenFreshAdmissionPasses(t *testing.T) {
	pr := trackedPR(9, publishedSHA(1))
	registry := newPRRegistry()
	state := registry.acquire(pr.URL)
	state.expectedHead = publishedSHA(0)
	registry.release(pr.URL)
	held := true
	gh := &fakeGH{}
	report := newConflictReporter(discardLogger(), func(context.Context, string, string) (runner.PRSnapshot, error) {
		s := idleSnapshot(pr, "CONFLICTING")
		if held {
			s.Labels = append(s.Labels, needsHumanReviewLabel)
		}
		return s, nil
	}, gh.comment, gh.addLabel)
	c := &conflictReconciler{
		repo: "o/r", registry: registry, logger: discardLogger(), report: report,
		listOpen: func(context.Context) ([]github.PullRequest, error) { return []github.PullRequest{pr}, nil },
		snapshot: func(context.Context, string, string) (runner.PRSnapshot, error) {
			return idleSnapshot(pr, "CONFLICTING"), nil
		},
	}
	c.onIdle(context.Background())
	if len(gh.comments)+len(gh.labels) != 0 {
		t.Fatalf("held PR received comments=%v labels=%v", gh.comments, gh.labels)
	}
	held = false
	c.onIdle(context.Background())
	c.onIdle(context.Background())
	if len(gh.comments) != 1 || len(gh.labels) != 1 {
		t.Fatalf("expected one report after the hold cleared, got comments=%v labels=%v", gh.comments, gh.labels)
	}
}

func TestConflictPushRevalidatesAfterCoder(t *testing.T) {
	for _, tc := range []struct {
		name   string
		quota  bool
		change func(*runner.PRSnapshot, context.CancelFunc)
		want   gateResult
	}{
		{"hold during normal repair", false, func(s *runner.PRSnapshot, _ context.CancelFunc) {
			s.Labels = []string{needsHumanReviewLabel}
		}, gateBlocked},
		{"archive milestone changed after resume", true, func(s *runner.PRSnapshot, _ context.CancelFunc) {
			s.MilestoneNumber++
		}, gateBlocked},
		{"canceled during snapshot", false, func(_ *runner.PRSnapshot, cancel context.CancelFunc) {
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
			r.snapshot = func(ctx context.Context, repo, url string) (runner.PRSnapshot, error) {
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
		change func(*runner.PRSnapshot, context.CancelFunc)
		want   reviewOutcome
	}{
		{"hold before Ready", false, func(s *runner.PRSnapshot, _ context.CancelFunc) {
			s.Labels = []string{automationStoppedLabel}
		}, reviewEscalated},
		{"incomplete labels after fix", true, func(s *runner.PRSnapshot, _ context.CancelFunc) {
			s.LabelsComplete = false
		}, reviewEscalated},
		{"canceled during fix snapshot", true, func(_ *runner.PRSnapshot, cancel context.CancelFunc) {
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
			l.snapshot = func(context.Context, string, string) (runner.PRSnapshot, error) {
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
		change func(*runner.PRSnapshot)
		want   reviewOutcome
	}{
		{"manual hold", func(s *runner.PRSnapshot) { s.Labels = append(s.Labels, needsHumanReviewLabel) }, reviewEscalated},
		{"promoted", func(s *runner.PRSnapshot) { s.IsDraft = false }, reviewEscalated},
		{"closed", func(s *runner.PRSnapshot) { s.State = "CLOSED" }, reviewClosed},
		{"merged", func(s *runner.PRSnapshot) { s.State = "MERGED" }, reviewMerged},
		{"attribution replaced", func(s *runner.PRSnapshot) { s.Labels = []string{"agent:claude"} }, reviewEscalated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			head := publishedSHA(0)
			gh := &fakeGH{}
			l := newTestLoop(t, 1, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}, successCoder(), gh)
			l.conflicts = newRepairEnv(head).repairer(testPRURL)
			l.conflicts.recoveredLabels = map[string]struct{}{"agent:codex": {}}
			l.snapshot = func(context.Context, string, string) (runner.PRSnapshot, error) {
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
	l.snapshot = func(context.Context, string, string) (runner.PRSnapshot, error) {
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
