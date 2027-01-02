package delivery

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

var errSnapshotTimeout = errors.New("gh pr view: Post \"https://api.github.com/graphql\": read: i/o timeout")

type approvalReadback struct {
	*promotionLoop
	rev        *fakeReviewer
	log        *syncBuffer
	afterPosts int
	onRead     func(read int, s *github.PRSnapshot) error
	onSleep    func()
	reads      int
	sleeps     []time.Duration
}

func newApprovalReadback(t *testing.T, afterPosts int, onRead func(read int, s *github.PRSnapshot) error) *approvalReadback {
	t.Helper()
	a := &approvalReadback{rev: &fakeReviewer{results: []*runner.ReviewResult{approve()}}, log: &syncBuffer{}, afterPosts: afterPosts, onRead: onRead}
	a.promotionLoop = newPromotionLoop(t, true, 3, a.rev)
	a.logger = slog.New(slog.NewTextHandler(a.log, nil))
	e := newRepairEnv(publishedSHA(0))
	e.draft = true
	a.conflicts = e.repairer(a.prURL)
	a.snapshot = func(ctx context.Context, repo, prURL string) (github.PRSnapshot, error) {
		s, err := a.gh.snapshot(ctx, repo, prURL)
		s.BaseSHA = testBaseSHA
		if a.rev.calls == 0 || len(a.gh.comments) != a.afterPosts || a.gh.readies != 0 {
			return s, err
		}
		a.reads++
		if err := a.onRead(a.reads, &s); err != nil {
			return github.PRSnapshot{}, err
		}
		return s, nil
	}
	a.sleep = func(ctx context.Context, d time.Duration) error {
		a.sleeps = append(a.sleeps, d)
		if a.onSleep != nil {
			a.onSleep()
		}
		return ctx.Err()
	}
	return a
}

func (a *approvalReadback) onMainRefresh(recheck func(call int) (string, error)) {
	inner, calls := a.conflicts.refreshMain, 0
	a.conflicts.refreshMain = func(ctx context.Context) (string, error) {
		base, err := inner(ctx)
		if a.reads == 0 || err != nil {
			return base, err
		}
		calls++
		moved, err := recheck(calls)
		if moved != "" {
			base = moved
		}
		return base, err
	}
}

func failFirstReads(n int) func(int, *github.PRSnapshot) error {
	return func(read int, _ *github.PRSnapshot) error {
		if read <= n {
			return errSnapshotTimeout
		}
		return nil
	}
}

func (a *approvalReadback) assertUnpromoted(t *testing.T) {
	t.Helper()
	if a.gh.readies != 0 || len(a.gh.labels)+len(a.gh.pushes) != 0 || len(a.gh.comments) != a.afterPosts || a.rev.calls != 1 {
		t.Errorf("readies=%d labels=%v pushes=%v comments=%d reviews=%d, want no write after the failed read and one review",
			a.gh.readies, a.gh.labels, a.gh.pushes, len(a.gh.comments), a.rev.calls)
	}
}

func (a *approvalReadback) assertApprovalKept(t *testing.T) {
	t.Helper()
	rec := a.load(t)
	wantPhase(t, "after the stop", rec, store.ReviewPhaseVerdict, 1, publishedSHA(0), "")
	wantEffects(t, "after the stop", rec, a.comments...)
	wantCoverage(t, "after the stop", rec, store.ReviewCoverageIntentsV1)
	if rec.Verdict == nil || rec.Verdict.Verdict != store.ReviewVerdictApprove || rec.Escalation != nil {
		t.Errorf("record = %+v, want the saved approval without an escalation", rec)
	}
}

func TestApprovalSurvivesTransientReadsBeforeReady(t *testing.T) {
	for failures := 1; failures <= len(previousHeadRetryDelays); failures++ {
		a := newApprovalReadback(t, 1, failFirstReads(failures))
		refreshes := 0
		a.onMainRefresh(func(call int) (string, error) { refreshes = call; return "", nil })
		if got := a.run(context.Background()); got != reviewApproved {
			t.Fatalf("%d failed reads: outcome = %v (%s), want approved", failures, got, a.escalation)
		}
		if a.gh.readies != 1 || len(a.gh.comments) != 1 || len(a.gh.labels)+len(a.gh.pushes) != 0 || a.rev.calls != 1 {
			t.Errorf("%d failed reads: readies=%d comments=%d labels=%v pushes=%v reviews=%d, want one promotion of one review",
				failures, a.gh.readies, len(a.gh.comments), a.gh.labels, a.gh.pushes, a.rev.calls)
		}
		if a.reads != failures+1 || len(a.sleeps) != failures || a.gh.verifies != 3+failures {
			t.Errorf("%d failed reads: reads=%d waits=%v checkout checks=%d, want a fresh checkout check before every read",
				failures, a.reads, a.sleeps, a.gh.verifies)
		}
		if refreshes != failures {
			t.Errorf("%d failed reads: main refreshes = %d, want one before every repeated read", failures, refreshes)
		}
		if log := strings.Join(a.gh.actionLog, ","); !strings.HasSuffix(log, "verify,snapshot,ready") {
			t.Errorf("%d failed reads: actions = %s, want Ready right after a full recheck", failures, log)
		}
		a.assertRetired(t)
		a.assertQuiet(t)
	}
}

func TestApprovalWithUnreadablePRIsKeptWithoutClaimingAHeadChange(t *testing.T) {
	a := newApprovalReadback(t, 1, failFirstReads(100))
	a.rev.results[0].BaseSHA, a.rev.results[0].BaseMayAdvance = testBaseSHA, true
	if got := a.run(context.Background()); got != reviewEscalated {
		t.Fatalf("outcome = %v, want escalated", got)
	}
	a.assertUnpromoted(t)
	a.assertApprovalKept(t)
	if a.escalation != publishedUnread {
		t.Errorf("reason = %q, want %q", a.escalation, publishedUnread)
	}
	if want := len(previousHeadRetryDelays); a.reads != want+1 || len(a.sleeps) != want {
		t.Errorf("reads=%d waits=%v, want %d bounded retries", a.reads, a.sleeps, want)
	}
	log := logText(a.log)
	if !strings.Contains(log, "mark it ready for review by hand only after a fresh check") || strings.Contains(log, "run resume --pr") ||
		strings.Contains(log, "base is unknown") {
		t.Errorf("the log does not name the manual recovery:\n%s", log)
	}
	for _, want := range []string{"reviewed head and base", "Draft status", "no hold label", "no merge conflict", "otherwise inspect the PR", "checked_base_sha=" + testBaseSHA} {
		if !strings.Contains(log, want) {
			t.Errorf("the advice does not name %q:\n%s", want, log)
		}
	}
}

func TestApprovalWithoutAReviewedBaseAsksForAnInspection(t *testing.T) {
	a := newApprovalReadback(t, 1, failFirstReads(100))
	if got := a.run(context.Background()); got != reviewEscalated || a.escalation != publishedUnread {
		t.Fatalf("outcome = %v (%s), want the unread stop", got, a.escalation)
	}
	a.assertUnpromoted(t)
	log := logText(a.log)
	if !strings.Contains(log, "the reviewed base is unknown, so inspect the PR") || strings.Contains(log, "only after a fresh check") {
		t.Errorf("the log promises a comparison that the record cannot support:\n%s", log)
	}
}

func TestUnreadablePRBeforeTheVerdictIsPosted(t *testing.T) {
	t.Run("recovered", func(t *testing.T) {
		a := newApprovalReadback(t, 0, failFirstReads(1))
		if got := a.run(context.Background()); got != reviewApproved {
			t.Fatalf("outcome = %v (%s), want approved", got, a.escalation)
		}
		if a.gh.readies != 1 || len(a.gh.comments) != 1 || a.rev.calls != 1 || len(a.sleeps) != 1 {
			t.Errorf("readies=%d comments=%d reviews=%d waits=%v", a.gh.readies, len(a.gh.comments), a.rev.calls, a.sleeps)
		}
	})
	t.Run("exhausted", func(t *testing.T) {
		a := newApprovalReadback(t, 0, failFirstReads(100))
		if got := a.run(context.Background()); got != reviewEscalated || a.escalation != publishedUnread {
			t.Fatalf("outcome = %v (%s), want the unread stop", got, a.escalation)
		}
		a.assertUnpromoted(t)
		rec := a.load(t)
		wantPhase(t, "after the stop", rec, store.ReviewPhaseReview, 1, publishedSHA(0), "")
		if rec.Escalation != nil || len(rec.Effects) != 0 {
			t.Errorf("record = %+v, want the started round", rec)
		}
		if log := logText(a.log); !strings.Contains(log, "run resume --pr to repeat it") {
			t.Errorf("the log does not name the resume:\n%s", log)
		}
	})
}

func TestApprovalReadRetryStopsOnCancellation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(a *approvalReadback, cancel context.CancelFunc)
		reads int
		waits int
	}{
		{"while waiting", func(a *approvalReadback, cancel context.CancelFunc) { a.onSleep = cancel }, 1, 1},
		{"during the failed read", func(a *approvalReadback, cancel context.CancelFunc) {
			a.onRead = func(int, *github.PRSnapshot) error { cancel(); return errSnapshotTimeout }
		}, 1, 0},
		{"during the recovered read", func(a *approvalReadback, cancel context.CancelFunc) {
			a.onRead = func(read int, _ *github.PRSnapshot) error {
				if read == 1 {
					return errSnapshotTimeout
				}
				cancel()
				return nil
			}
		}, 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			a := newApprovalReadback(t, 1, failFirstReads(100))
			tc.setup(a, cancel)
			if got := a.run(ctx); got != reviewCanceled {
				t.Fatalf("outcome = %v, want canceled", got)
			}
			if a.reads != tc.reads || len(a.sleeps) != tc.waits {
				t.Errorf("reads=%d waits=%v, want %d reads and %d waits", a.reads, a.sleeps, tc.reads, tc.waits)
			}
			a.assertUnpromoted(t)
			a.assertApprovalKept(t)
		})
	}
}

func TestApprovalReadbackRefusesChangedOrBlockedPR(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(s *github.PRSnapshot)
		want   reviewOutcome
		reason escalationReason
		detail string
	}{
		{"head changed", func(s *github.PRSnapshot) { s.HeadSHA = publishedSHA(3) }, reviewEscalated, headChanged, publishedSHA(3)},
		{"retargeted", func(s *github.PRSnapshot) { s.BaseRefName = "release" }, reviewEscalated, prWriteBlocked, "source, base or head unverified"},
		{"other branch", func(s *github.PRSnapshot) { s.HeadRefName = "feat/other" }, reviewEscalated, prWriteBlocked, "source, base or head unverified"},
		{"human hold", func(s *github.PRSnapshot) { s.Labels = []string{needsHumanReviewLabel} }, reviewEscalated, prWriteBlocked, "automation held"},
		{"automation stopped", func(s *github.PRSnapshot) { s.Labels = []string{automationStoppedLabel} }, reviewEscalated, prWriteBlocked, "automation held"},
		{"labels incomplete", func(s *github.PRSnapshot) { s.LabelsComplete = false }, reviewEscalated, prWriteBlocked, "labels incomplete"},
		{"already Ready", func(s *github.PRSnapshot) { s.IsDraft = false }, reviewEscalated, prWriteBlocked, "expected Draft status"},
		{"identity unverified", func(s *github.PRSnapshot) { s.URLVerified = false }, reviewEscalated, prWriteBlocked, "identity unverified"},
		{"merged", func(s *github.PRSnapshot) { s.State = "MERGED" }, reviewMerged, "", ""},
		{"closed", func(s *github.PRSnapshot) { s.State = "CLOSED" }, reviewClosed, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newApprovalReadback(t, 1, func(read int, s *github.PRSnapshot) error {
				if read == 1 {
					return errSnapshotTimeout
				}
				tc.change(s)
				return nil
			})
			if got := a.run(context.Background()); got != tc.want {
				t.Fatalf("outcome = %v, want %v", got, tc.want)
			}
			if a.gh.readies != 0 || a.rev.calls != 1 || len(a.sleeps) != 1 || a.escalation != tc.reason {
				t.Errorf("readies=%d reviews=%d waits=%v reason=%q, want a refusal from the first successful read",
					a.gh.readies, a.rev.calls, a.sleeps, a.escalation)
			}
			if log := logText(a.log); !strings.Contains(log, tc.detail) {
				t.Errorf("the log does not name %q:\n%s", tc.detail, log)
			}
			for _, c := range a.gh.comments {
				if strings.Count(c, "**Verdict:**") != 0 && c != a.gh.comments[0] {
					t.Errorf("the review comment was posted again: %q", c)
				}
			}
		})
	}
}

func TestApprovalReadbackRechecksTheLocalHead(t *testing.T) {
	t.Run("another commit", func(t *testing.T) {
		a := newApprovalReadback(t, 1, failFirstReads(1))
		a.gh.headFn = headSequence(head(publishedSHA(0)), head(publishedSHA(0)), head(publishedSHA(0)), head(publishedSHA(4)))
		if got := a.run(context.Background()); got != reviewEscalated || a.escalation != headChanged {
			t.Fatalf("outcome = %v (%s), want a stop for the changed branch", got, a.escalation)
		}
		if a.gh.readies != 0 || a.rev.calls != 1 || len(a.sleeps) != 1 {
			t.Errorf("readies=%d reviews=%d waits=%v", a.gh.readies, a.rev.calls, a.sleeps)
		}
	})
	for _, failure := range []string{"working tree has uncommitted changes", "check git status: signal: killed"} {
		t.Run(failure, func(t *testing.T) {
			a := newApprovalReadback(t, 1, failFirstReads(1))
			a.gh.headFn = headSequence(head(publishedSHA(0)), head(publishedSHA(0)), head(publishedSHA(0)), headErr(failure))
			if got := a.run(context.Background()); got != reviewEscalated || a.escalation != headUnverified || len(a.sleeps) != 1 {
				t.Fatalf("outcome = %v (%s), waits = %v; want an unverified checkout", got, a.escalation, a.sleeps)
			}
			a.assertUnpromoted(t)
			a.assertApprovalKept(t)
			if log := logText(a.log); !strings.Contains(log, failure) {
				t.Errorf("the log does not name %q:\n%s", failure, log)
			}
		})
	}
	t.Run("another commit while the PR is unreadable", func(t *testing.T) {
		a := newApprovalReadback(t, 1, failFirstReads(100))
		a.gh.headFn = headSequence(head(publishedSHA(0)), head(publishedSHA(0)), head(publishedSHA(4)))
		if got := a.run(context.Background()); got != reviewEscalated || a.escalation != headChanged || len(a.sleeps) != 0 {
			t.Fatalf("outcome = %v (%s), waits = %v; want the known head change without retries", got, a.escalation, a.sleeps)
		}
		a.assertUnpromoted(t)
	})
}

func TestApprovalReadbackRechecksTheReviewedBase(t *testing.T) {
	requireProcessTier(t)
	for name, moved := range map[string]bool{"unchanged base": false, "base moved": true} {
		for _, local := range []bool{false, true} {
			if local && !moved {
				continue
			}
			label := name
			if local {
				label = "local " + name
			}
			t.Run(label, func(t *testing.T) {
				var base string
				a := newApprovalReadback(t, 1, nil)
				inner := a.snapshot
				a.workDir = generateHeadlessFixture(t, 1280<<10)
				base = gitFixture(t, a.workDir, "rev-parse", reviewBaseRef)
				a.rev.results[0].BaseSHA = base
				a.snapshot = func(ctx context.Context, repo, prURL string) (github.PRSnapshot, error) {
					s, err := inner(ctx, repo, prURL)
					if s.BaseSHA = base; moved && !local && a.reads > 1 {
						s.BaseSHA = publishedSHA(5)
					}
					return s, err
				}
				a.onRead = failFirstReads(1)
				a.onSleep = func() {
					if moved && local {
						reviewGit(t, a.workDir, "update-ref", reviewBaseRef, "HEAD")
					}
				}
				want, readies := reviewApproved, 1
				if moved {
					want, readies = reviewEscalated, 0
				}
				if got := a.run(context.Background()); got != want || a.gh.readies != readies || a.rev.calls != 1 || len(a.sleeps) != 1 {
					t.Fatalf("outcome=%v readies=%d reviews=%d waits=%v, want %v", got, a.gh.readies, a.rev.calls, a.sleeps, want)
				}
			})
		}
	}
}

func TestApprovalReadbackNeverRepeatsAnUncertainReady(t *testing.T) {
	a := newApprovalReadback(t, 1, failFirstReads(1))
	sent := 0
	a.ready = func(ctx context.Context, repo, prURL string) error {
		sent++
		_ = a.gh.ready(ctx, repo, prURL)
		a.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
			return github.PRSnapshot{}, errSnapshotTimeout
		}
		return errors.New("connection reset")
	}
	if got := a.run(context.Background()); got != reviewEscalated || sent != 1 || a.rev.calls != 1 || len(a.gh.comments) != 1 || len(a.sleeps) != 1 {
		t.Fatalf("outcome=%v Ready writes=%d reviews=%d comments=%d waits=%v", got, sent, a.rev.calls, len(a.gh.comments), a.sleeps)
	}
	wantEffects(t, "after the uncertain write", a.load(t), with(a.comments, readyEffect(1, publishedSHA(0), store.ReviewEffectPending))...)
}

func TestApprovalReadbackDoesNotRetryARefusedClaim(t *testing.T) {
	for name, refusal := range map[string]error{
		"contended claim":   &github.ClaimContendedError{Issue: 7, Numbers: []int{10}},
		"approval withheld": github.ErrApprovalRefused,
	} {
		t.Run(name, func(t *testing.T) {
			a := newApprovalReadback(t, 1, func(int, *github.PRSnapshot) error { return refusal })
			if got := a.run(context.Background()); got != reviewEscalated || a.escalation == publishedUnread || len(a.sleeps) != 0 || a.reads != 1 {
				t.Fatalf("outcome=%v reason=%q reads=%d waits=%v, want a refusal without retries", got, a.escalation, a.reads, a.sleeps)
			}
			a.assertUnpromoted(t)
			a.assertApprovalKept(t)
		})
	}
}

func TestRepairedApprovalWithUnreadablePRStaysUnchanged(t *testing.T) {
	limit := len(previousHeadRetryDelays) + 1
	for _, tc := range []struct {
		name     string
		failures int
		head     string
	}{
		{"readable afterwards", limit, publishedSHA(0)},
		{"head changed by then", limit, publishedSHA(3)},
		{"still unreadable", 100, publishedSHA(0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newRepairedReadback(t, 1)
			reads := 0
			a.onRead = func(_ int, s *github.PRSnapshot) error {
				if reads++; reads <= tc.failures {
					return errSnapshotTimeout
				}
				s.HeadSHA = tc.head
				return nil
			}
			action := reviewRepair(context.Background(), a.logger, a.conflicts, true, func() *reviewLoop { return a.reviewLoop })
			if action != (conflictAction{stop: true, outcome: monitorEscalated}) || a.escalation != publishedUnread {
				t.Fatalf("action = %+v (%s), want a local stop", action, a.escalation)
			}
			a.assertUnpromoted(t)
			if reads != limit {
				t.Errorf("reads = %d, want %d", reads, limit)
			}
			rec := a.load(t)
			wantPhase(t, "after the stop", rec, store.ReviewPhaseVerdict, 1, publishedSHA(0), "")
			if rec.Verdict.Verdict != store.ReviewVerdictApprove || rec.Escalation != nil || rec.ReconciliationCandidate() {
				t.Errorf("record = %+v, want the approval without a claim of coverage", rec)
			}
			if log := logText(a.log); !strings.Contains(log, "inspect the PR before you mark it ready for review by hand") {
				t.Errorf("the log does not name the manual recovery:\n%s", log)
			}
			pr := github.OpenPR{Number: 9, URL: a.prURL, HeadRef: a.branch, HeadSHA: publishedSHA(0), BaseRef: "main", BaseSHA: testBaseSHA, Draft: true, ViewerAuthored: true}
			owned := collectOwnerPRs(OwnerPROptions{Records: a.recs, MaxRounds: 3, Resume: func(context.Context, ResumeTarget) error {
				return resumeRefuse(ResumeRefusedRecord, "no coverage")
			}}, pr)
			if len(owned) != 1 || owned[0].Approved || owned[0].Resumable || owned[0].Status != store.OwnerPRHumanReview {
				t.Errorf("dashboard entry = %+v, want a PR to inspect by hand", owned)
			}
		})
	}
}

func newRepairedReadback(t *testing.T, afterPosts int) *approvalReadback {
	t.Helper()
	a := newApprovalReadback(t, afterPosts, nil)
	a.repaired, a.checkpoint, a.records = true, nil, a.recs
	a.conflicts.expectedHead = publishedSHA(0)
	a.conflicts.sleep = noWait
	return a
}

func TestOtherStopsOfARepairedPRAreHandedOver(t *testing.T) {
	limit := len(previousHeadRetryDelays) + 1
	for _, tc := range []struct {
		name       string
		afterPosts int
		failures   int
		change     func(s *github.PRSnapshot)
		want       escalationReason
		writes     int
		main       string
	}{
		{"unreadable before the review comment", 0, limit, func(*github.PRSnapshot) {}, publishedUnread, 1, ""},
		{"main advanced after the approval", 1, 1, func(*github.PRSnapshot) {}, repairUnconfirmed, 1, publishedSHA(5)},
		{"head moved after the approval", 1, 1, func(s *github.PRSnapshot) { s.HeadSHA = publishedSHA(3) }, headChanged, 1, ""},
		{"held after the approval", 1, 1, func(s *github.PRSnapshot) { s.Labels = []string{needsHumanReviewLabel} }, repairUnconfirmed, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newRepairedReadback(t, tc.afterPosts)
			a.onRead = failFirstReads(tc.failures)
			a.onMainRefresh(func(int) (string, error) { return tc.main, nil })
			inner := a.snapshot
			a.snapshot = func(ctx context.Context, repo, prURL string) (github.PRSnapshot, error) {
				s, err := inner(ctx, repo, prURL)
				if a.rev.calls > 0 && len(a.gh.comments) >= tc.afterPosts {
					tc.change(&s)
				}
				return s, err
			}
			if got := a.run(context.Background()); got != reviewEscalated || a.escalation != tc.want {
				t.Fatalf("outcome = %v (%s), want %s", got, a.escalation, tc.want)
			}
			if a.gh.readies != 0 || a.rev.calls != 1 || len(a.gh.labels) != tc.writes || len(a.gh.comments) != tc.afterPosts+tc.writes {
				t.Fatalf("readies=%d reviews=%d labels=%v comments=%q", a.gh.readies, a.rev.calls, a.gh.labels, a.gh.comments)
			}
			if tc.writes > 0 && !strings.Contains(a.gh.comments[tc.afterPosts], string(tc.want)) {
				t.Errorf("handoff = %q, want %q", a.gh.comments[tc.afterPosts], tc.want)
			}
		})
	}
}

func newHeadlessReadback(t *testing.T, provider string) (*approvalReadback, string) {
	t.Helper()
	fixture := pinnedReviewFixture(t)
	a := newApprovalReadback(t, 1, failFirstReads(1))
	a.prepareReview, a.reviewerCfg.Provider = nil, provider
	a.workDir, a.gh.initialHead = fixture.workDir, fixture.head
	e := newRepairEnv(fixture.head)
	e.draft = true
	a.conflicts = e.repairer(a.prURL)
	a.conflicts.workDir = a.workDir
	a.conflicts.refreshMain = func(ctx context.Context) (string, error) {
		return git.NewChecker(nil).ResolveCommit(ctx, a.workDir, reviewBaseRef)
	}
	a.conflicts.check = git.NewChecker(nil).CheckMergeAgainst
	return a, gitFixture(t, a.workDir, "rev-parse", reviewBaseRef)
}

func TestHeadlessApprovalReadbackBindsTheCheckedBase(t *testing.T) {
	for _, provider := range []string{runner.ProviderClaude, runner.ProviderCodex} {
		for _, tc := range []struct {
			name     string
			advanced bool
			onRetry  func(s *github.PRSnapshot)
			onSleep  func(t *testing.T, a *approvalReadback, next string)
			refresh  int
			waits    int
			want     reviewOutcome
			reason   escalationReason
		}{
			{"unchanged base", false, nil, nil, 0, 1, reviewApproved, ""},
			{"main advanced before the conflict check", true, nil, nil, 0, 1, reviewApproved, ""},
			{"main advanced after the conflict check", false, nil, func(t *testing.T, a *approvalReadback, next string) {
				reviewGit(t, a.workDir, "update-ref", reviewBaseRef, next)
			}, 0, 1, reviewEscalated, prWriteBlocked},
			{"main unreadable once", false, nil, nil, 1, 2, reviewApproved, ""},
			{"main stays unreadable", false, nil, nil, 100, len(previousHeadRetryDelays), reviewEscalated, publishedUnread},
			{"retargeted at the same commit", false, func(s *github.PRSnapshot) { s.BaseRefName = "release" }, nil, 0, 1, reviewEscalated, prWriteBlocked},
		} {
			t.Run(provider+"/"+tc.name, func(t *testing.T) {
				a, base := newHeadlessReadback(t, provider)
				next := gitFixture(t, a.workDir, "commit-tree", base+"^{tree}", "-p", base, "-m", "next main")
				if tc.advanced {
					a.rev.onCall = func() { reviewGit(t, a.workDir, "update-ref", reviewBaseRef, next) }
				}
				a.onRead = func(read int, s *github.PRSnapshot) error {
					if s.BaseSHA = base; read > 1 && tc.onRetry != nil {
						tc.onRetry(s)
					}
					return failFirstReads(1)(read, s)
				}
				a.onMainRefresh(func(call int) (string, error) {
					if call <= tc.refresh {
						return "", errSnapshotTimeout
					}
					return "", nil
				})
				if tc.onSleep != nil {
					a.onSleep = func() { tc.onSleep(t, a, next) }
				}
				readies := 0
				if tc.want == reviewApproved {
					readies = 1
				}
				if got := a.run(context.Background()); got != tc.want || a.escalation != tc.reason {
					t.Fatalf("outcome = %v (%s), want %v (%s)\n%s", got, a.escalation, tc.want, tc.reason, logText(a.log))
				}
				if a.gh.readies != readies || a.rev.calls != 1 || len(a.gh.comments) != 1 || len(a.sleeps) != tc.waits {
					t.Errorf("readies=%d reviews=%d comments=%d waits=%v", a.gh.readies, a.rev.calls, len(a.gh.comments), a.sleeps)
				}
				if tc.want == reviewApproved {
					return
				}
				if rec := a.load(t); rec.Verdict == nil || rec.Verdict.BaseSHA != base || rec.Verdict.Provider != provider {
					t.Errorf("verdict = %+v, want the reviewed base %s", rec.Verdict, base)
				}
			})
		}
	}
}

func TestHeadlessApprovalOnExhaustionIsProvenForTheReviewedBaseOnly(t *testing.T) {
	for _, provider := range []string{runner.ProviderClaude, runner.ProviderCodex} {
		t.Run(provider, func(t *testing.T) {
			a, base := newHeadlessReadback(t, provider)
			a.onRead = failFirstReads(100)
			if got := a.run(context.Background()); got != reviewEscalated || a.escalation != publishedUnread {
				t.Fatalf("outcome = %v (%s), want the unread stop", got, a.escalation)
			}
			a.assertUnpromoted(t)
			pr := github.OpenPR{Number: 9, URL: a.prURL, HeadRef: a.branch, HeadSHA: a.gh.initialHead, BaseRef: "main", BaseSHA: base, Draft: true, ViewerAuthored: true}
			moved, retargeted := pr, pr
			moved.BaseSHA, retargeted.BaseRef = publishedSHA(5), "release"
			for want, prs := range map[bool][]github.OpenPR{true: {pr}, false: {moved, retargeted}} {
				for _, pr := range prs {
					owned := collectOwnerPRs(OwnerPROptions{Records: a.recs, MaxRounds: 3, Resume: func(context.Context, ResumeTarget) error {
						return resumeRefuse(ResumeRefusedRecord, "not resumable")
					}}, pr)
					if len(owned) != 1 || owned[0].Approved != want {
						t.Errorf("base %s %s: dashboard entry = %+v, want approved %v", pr.BaseRef, pr.BaseSHA, owned, want)
					}
				}
			}
		})
	}
}
