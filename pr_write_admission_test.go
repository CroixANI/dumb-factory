package main

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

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
	pr.attributed = true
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
		name   string
		change func(*runner.PRSnapshot)
	}{
		{"manual hold", func(s *runner.PRSnapshot) { s.Labels = append(s.Labels, needsHumanReviewLabel) }},
		{"attribution removed", func(s *runner.PRSnapshot) { s.Labels = nil }},
		{"changed stage", func(s *runner.PRSnapshot) { s.IsDraft = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			head := publishedSHA(0)
			e := newRepairEnv(head, head)
			p, calls := fakePublished(e, true, nil, head)
			p.attributed = true
			s := snap("CONFLICTING", "OPEN", head)
			s.Labels = []string{"agent:codex"}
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
			if !errors.Is(err, errRepairSkipped) || !action.stop || action.escalate != "" ||
				len(*calls) != 3 || (*calls)[2] != "release" || len(e.coderPrompts)+len(e.pushes) != 0 {
				t.Fatalf("action=%+v err=%v calls=%v coder runs=%d pushes=%v", action, err, *calls, len(e.coderPrompts), e.pushes)
			}
		})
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
