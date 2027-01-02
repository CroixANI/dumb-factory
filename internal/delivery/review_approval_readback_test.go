package delivery

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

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
		if log := strings.Join(a.gh.actionLog, ","); !strings.HasSuffix(log, "verify,snapshot,ready") {
			t.Errorf("%d failed reads: actions = %s, want Ready right after a full recheck", failures, log)
		}
		a.assertRetired(t)
		a.assertQuiet(t)
	}
}

func TestApprovalWithUnreadablePRIsKeptWithoutClaimingAHeadChange(t *testing.T) {
	a := newApprovalReadback(t, 1, failFirstReads(100))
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
	if log := logText(a.log); !strings.Contains(log, "mark it ready for review by hand") || strings.Contains(log, "run resume --pr") {
		t.Errorf("the log does not name the manual recovery:\n%s", log)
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
	}{
		{"head changed", func(s *github.PRSnapshot) { s.HeadSHA = publishedSHA(3) }, reviewEscalated},
		{"retargeted", func(s *github.PRSnapshot) { s.BaseRefName = "release" }, reviewEscalated},
		{"other branch", func(s *github.PRSnapshot) { s.HeadRefName = "feat/other" }, reviewEscalated},
		{"human hold", func(s *github.PRSnapshot) { s.Labels = []string{needsHumanReviewLabel} }, reviewEscalated},
		{"automation stopped", func(s *github.PRSnapshot) { s.Labels = []string{automationStoppedLabel} }, reviewEscalated},
		{"labels incomplete", func(s *github.PRSnapshot) { s.LabelsComplete = false }, reviewEscalated},
		{"already Ready", func(s *github.PRSnapshot) { s.IsDraft = false }, reviewEscalated},
		{"identity unverified", func(s *github.PRSnapshot) { s.URLVerified = false }, reviewEscalated},
		{"merged", func(s *github.PRSnapshot) { s.State = "MERGED" }, reviewMerged},
		{"closed", func(s *github.PRSnapshot) { s.State = "CLOSED" }, reviewClosed},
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
			if a.gh.readies != 0 || a.rev.calls != 1 || len(a.sleeps) != 1 || a.escalation == publishedUnread {
				t.Errorf("readies=%d reviews=%d waits=%v reason=%q, want a refusal from the first successful read",
					a.gh.readies, a.rev.calls, a.sleeps, a.escalation)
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
	for name, moved := range map[string]func() (string, error){
		"another commit": head(publishedSHA(4)),
		"dirty checkout": headErr("working tree has uncommitted changes"),
	} {
		t.Run(name, func(t *testing.T) {
			a := newApprovalReadback(t, 1, failFirstReads(1))
			a.gh.headFn = headSequence(head(publishedSHA(0)), head(publishedSHA(0)), head(publishedSHA(0)), moved)
			if got := a.run(context.Background()); got != reviewEscalated || a.escalation != headChanged {
				t.Fatalf("outcome = %v (%s), want a stop for the changed branch", got, a.escalation)
			}
			if a.gh.readies != 0 || a.rev.calls != 1 || len(a.sleeps) != 1 {
				t.Errorf("readies=%d reviews=%d waits=%v", a.gh.readies, a.rev.calls, a.sleeps)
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

func TestRepairedApprovalWithUnreadablePRIsHandedOver(t *testing.T) {
	limit := len(previousHeadRetryDelays) + 1
	for _, tc := range []struct {
		name     string
		failures int
		head     string
		want     escalationReason
		writes   int
	}{
		{"readable for the handoff", limit, publishedSHA(0), publishedUnread, 1},
		{"head changed by then", limit, publishedSHA(3), headChanged, 1},
		{"still unreadable", 100, publishedSHA(0), publishedUnread, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newApprovalReadback(t, 1, nil)
			a.repaired = true
			a.conflicts.expectedHead = publishedSHA(0)
			a.conflicts.sleep = noWait
			failures := 0
			inner := a.snapshot
			a.snapshot = func(ctx context.Context, repo, prURL string) (github.PRSnapshot, error) {
				if len(a.gh.comments) == 0 {
					return inner(ctx, repo, prURL)
				}
				if failures < tc.failures {
					failures++
					return github.PRSnapshot{}, errSnapshotTimeout
				}
				return draftSnapshot(tc.head), nil
			}
			if got := a.run(context.Background()); got != reviewEscalated || a.escalation != tc.want {
				t.Fatalf("outcome = %v (%s), want %s", got, a.escalation, tc.want)
			}
			if a.gh.readies != 0 || a.rev.calls != 1 || len(a.gh.labels) != tc.writes || len(a.gh.comments) != 1+tc.writes {
				t.Fatalf("readies=%d reviews=%d labels=%v comments=%q", a.gh.readies, a.rev.calls, a.gh.labels, a.gh.comments)
			}
			if tc.writes > 0 && !strings.Contains(a.gh.comments[1], string(tc.want)) {
				t.Errorf("handoff = %q, want %q", a.gh.comments[1], tc.want)
			}
		})
	}
}
