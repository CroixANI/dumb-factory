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
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

type ordinaryRepairFixture struct {
	*ckEnv
	loop *recordedLoop
	host *repairEnv
	gh   *fakeGH
	dir  string
}

// newOrdinaryRepairFixture runs the real writer and gate on scripted merge
// checks. Pushes land on the same local origin that ResumeStep will fetch.
func newOrdinaryRepairFixture(t *testing.T, reviewer *fakeReviewer, developer *fakeCoder) *ordinaryRepairFixture {
	t.Helper()
	f := newResumeStepFixture(t)
	f.step.Config.Reviewer.MaxRounds = 2
	in := retarget(decisionInputAt(t, store.ReviewPhaseReview, "", 1, f.head))
	in.Record, in.RecordErr = store.ReviewRecord{}, store.ErrReviewRecordMissing
	e := newAuthEnv(t, in)
	e.cfg = f.step.Config

	dir := filepath.Join(t.TempDir(), "repair")
	gitFixture(t, f.root, "clone", "-q", f.remote, dir)
	gitFixture(t, dir, "checkout", "-q", "-b", rsBranch, "origin/"+rsBranch)
	old := f.head
	gh := &fakeGH{initialHead: old}
	l := newTestLoop(t, 3, reviewer, developer, gh)
	l.prURL, l.branch, l.issue.Number = rsPR, rsBranch, 97
	l.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
		s := draftSnapshot(gh.publishedHead())
		s.URL, s.Number, s.HeadRefName = rsPR, handoffPR, rsBranch
		return s, nil
	}
	l.comment = func(_ context.Context, _, _, body string) error {
		e.gh.set(func(g *authGH) {
			g.comments = append(g.comments, legacyComment(len(g.comments)+1, handoffBy, body))
		})
		return nil
	}
	rl := withCheckpoint(l, e.lock, e.recs)
	client := e.gh.client()
	l.checkpoint.reads = commentReads{evidence: client.FetchPREligibilityEvidence, history: client.FetchPRHistory}

	host := newRepairEnv(old)
	host.publishedBranch, host.coderBranch, host.draft = rsBranch, rsBranch, true
	host.nextHead = func(n int) string {
		commitFix(t, dir, fmt.Sprintf("repair-%d.txt", n))
		return gitFixture(t, dir, "rev-parse", "HEAD")
	}
	r := host.repairer(rsPR)
	r.branch = rsBranch
	r.push = func(ctx context.Context, repo, workDir, branch, head string, logger *slog.Logger) (string, error) {
		gitFixture(t, dir, "push", "-q", "origin", head+":refs/heads/"+branch)
		host.remoteHead = head
		e.gh.set(func(g *authGH) { g.head = head })
		return gh.push(ctx, repo, workDir, branch, head, logger)
	}
	l.conflicts = r
	return &ordinaryRepairFixture{ckEnv: &ckEnv{t: t, f: f, e: e}, loop: rl, host: host, gh: gh, dir: dir}
}

func ordinaryRepair(t *testing.T, afterApproval, advanced, pending bool, repairs int) *ordinaryRepairFixture {
	t.Helper()
	reviewer := &fakeReviewer{results: []*runner.ReviewResult{approve(), approve()}}
	developer := successCoder()
	k := newOrdinaryRepairFixture(t, reviewer, developer)
	old := k.f.head
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := k.loop.conflicts
	check := r.check
	r.check = func(ctx context.Context, workDir, base, head string) (git.MergeCheck, error) {
		k.host.conflicts[head] = len(k.host.coderPrompts) < repairs && (!afterApproval || reviewer.calls > 0)
		return check(ctx, workDir, base, head)
	}
	push := r.push
	r.push = func(ctx context.Context, repo, workDir, branch, head string, logger *slog.Logger) (string, error) {
		pushed, err := push(ctx, repo, workDir, branch, head, logger)
		if !advanced && len(k.gh.pushes) == repairs {
			cancel()
			if pending {
				return "", ctx.Err()
			}
		}
		return pushed, err
	}
	reviewer.onCall = func() {
		if advanced && k.gh.publishedHead() != old {
			cancel()
		}
	}
	if got := k.loop.run(ctx); got != reviewCanceled {
		t.Fatalf("ordinary review ended %v, want canceled", got)
	}
	wantComments := 0
	if afterApproval {
		wantComments = 1
	}
	if len(k.gh.pushes) != repairs || len(k.host.coderPrompts) != repairs || k.gh.readies != 0 ||
		developer.calls != 0 || len(k.e.gh.comments) != wantComments || k.loop.warnings() != 0 {
		t.Fatalf("ordinary side effects: pushes %v, repairs %d, Ready %d, fixes %d, comments %d, warnings %d",
			k.gh.pushes, len(k.host.coderPrompts), k.gh.readies, developer.calls, len(k.e.gh.comments), k.loop.warnings())
	}
	k.f.head = k.f.remoteHead()
	k.authorize()
	d := k.az.Decision
	if d.Action != ResumeActionReview || d.HeadSHA != k.f.head || d.Round != 1 || d.MaxRounds != 2 || d.RecordedMax != 3 ||
		d.Review != nil || d.Provider != "" || d.Model != "" {
		t.Fatalf("decision = %+v, want a fresh same-round review", d)
	}
	return k
}

func TestResumeReviewAfterOrdinaryRepair(t *testing.T) {
	for _, tc := range []struct {
		name               string
		approval, advanced bool
		pending            bool
		repairs            int
		phase              store.ReviewPhase
	}{
		{name: "before first review", repairs: 1, phase: store.ReviewPhaseReview},
		{name: "approval superseded by chained repairs", approval: true, repairs: 2, phase: store.ReviewPhaseVerdict},
		{name: "last repair landed during shutdown", approval: true, pending: true, repairs: 2, phase: store.ReviewPhaseVerdict},
		{name: "writer already started the repeat review", approval: true, advanced: true, repairs: 1, phase: store.ReviewPhaseReview},
		{name: "writer already started the first review", advanced: true, repairs: 1, phase: store.ReviewPhaseReview},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := ordinaryRepair(t, tc.approval, tc.advanced, tc.pending, tc.repairs)
			before, d := k.record(), k.az.Decision
			if before.Phase != tc.phase || (before.HeadSHA == d.HeadSHA) != tc.advanced ||
				(before.Verdict != nil) != (tc.phase == store.ReviewPhaseVerdict) ||
				(before.Effects[len(before.Effects)-1].State == store.ReviewEffectPending) != tc.pending {
				t.Fatalf("unexpected ordinary record %+v", before)
			}

			// Stop on quota after dispatch and authorize again from the store.
			k.f.step.WaitProvider = nil
			k.f.reviewer.errs = []error{quotaErr(time.Time{})}
			k.f.reviewer.results = []*runner.ReviewResult{nil, requestChanges()}
			var dispatched store.ReviewRecord
			k.f.reviewer.onCall = func() {
				dispatched = k.record()
				if head := gitFixture(t, k.f.wtPath(), "rev-parse", "HEAD"); head != d.HeadSHA {
					t.Errorf("reviewer dispatched at %s, want %s", head, d.HeadSHA)
				}
			}
			wantOutcome(t, k.f.run(context.Background()), ResumeStepPaused, ResumeStepQuota)
			started := k.record()
			want := before
			want.HeadSHA, want.Phase, want.Verdict = d.HeadSHA, store.ReviewPhaseReview, nil
			if !tc.advanced {
				want.Revision++
				want.UpdatedAt = started.UpdatedAt
			}
			if tc.pending {
				want.Effects[len(want.Effects)-1].State = store.ReviewEffectConfirmed
			}
			if !reflect.DeepEqual(started, want) || !reflect.DeepEqual(dispatched, want) {
				t.Fatalf("review intent at dispatch = %+v, after pause = %+v, want %+v", dispatched, started, want)
			}
			k.authorize()
			if !sameResumeStep(d, k.az.Decision) {
				t.Fatalf("restart selected %+v, want %+v", k.az.Decision, d)
			}
			wantOutcome(t, k.f.run(context.Background()), ResumeStepDone, "")
			after := k.record()
			wantKept(t, started, after)
			if after.Phase != store.ReviewPhaseVerdict || after.Verdict == nil ||
				after.Verdict.Verdict != runner.VerdictRequestChanges || !reflect.DeepEqual(started.Effects, after.Effects) {
				t.Fatalf("wrong verdict or effects after review: %+v", after)
			}
			_, err := k.tryDecide()
			wantAuthRefusal(t, err, ResumeRefusedUnsettled)
			if k.f.coder.calls() != 0 || k.f.reviewer.calls != 2 || !strings.Contains(k.f.reviewer.prompts[1], "1/2") {
				t.Fatal("restart did not run only the reviewer with the effective budget")
			}
			k.f.assertNothingPublished()
		})
	}
}

func TestResumeRepairedReviewRevalidatesBeforeIntentAndDispatch(t *testing.T) {
	for _, name := range []string{"edited approval before intent", "edited approval before dispatch",
		"competing review before dispatch", "foreign head reviewed before dispatch", "human hold before dispatch",
		"stale intent", "canceled intent", "wrong GitHub tip", "wrong origin tip"} {
		t.Run(name, func(t *testing.T) {
			k := ordinaryRepair(t, true, false, false, 1)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			want := k.record()
			flaky := &flakyRecords{ResumeRecordStore: k.e.recs}
			outcome, reason := ResumeStepRefused, ResumeStepCheckpoint
			switch name {
			case "edited approval before intent":
				flaky.afterLoad = func(int) { k.e.gh.set(editedReview) }
			case "stale intent":
				flaky.afterLoad = func(int) {
					var err error
					if want, err = k.e.recs.Save(want); err != nil {
						t.Fatal(err)
					}
				}
			case "canceled intent":
				flaky.afterLoad = func(int) { cancel() }
				outcome, reason = ResumeStepCanceled, ResumeStepStopRequested
			case "wrong GitHub tip":
				k.e.gh.set(func(g *authGH) { g.head = want.HeadSHA })
				reason = ResumeStepUnauthorized
			case "wrong origin tip":
				k.f.pushOther("unexpected.txt", "foreign commit\n")
				reason = ResumeStepCheckout
			default:
				closing := k.e.gh.count("closing") + 3
				k.e.gh.hook = func(kind string, n int) {
					if kind != "closing" || n != closing {
						return
					}
					k.e.gh.set(func(g *authGH) {
						switch name {
						case "human hold before dispatch":
							g.labels = append(g.labels, needsHumanReviewLabel)
						case "edited approval before dispatch":
							editedReview(g)
						case "foreign head reviewed before dispatch":
							g.comments = append(g.comments, reviewComment(t, 1, decG, true))
						default:
							g.comments = append(g.comments, reviewComment(t, 1, k.f.head, true))
						}
					})
				}
				reason = ResumeStepUnauthorized
			}
			var err error
			k.f.in.Checkpoint, err = NewResumeRecordCheckpoint(flaky, k.az, k.e.auth.Revalidate)
			if err != nil {
				t.Fatal(err)
			}
			res := k.f.run(ctx)
			wantOutcome(t, res, outcome, reason)
			if name == "stale intent" && !errors.Is(res.Err, store.ErrReviewRecordStale) {
				t.Fatalf("error = %v, want stale revision", res.Err)
			}
			if name == "wrong origin tip" || strings.HasSuffix(name, "before dispatch") {
				want.Revision++
				want.UpdatedAt = k.record().UpdatedAt
				want.HeadSHA, want.Phase, want.Verdict = k.f.head, store.ReviewPhaseReview, nil
			}
			if !reflect.DeepEqual(want, k.record()) || k.f.reviewer.calls != 0 || k.f.coder.calls() != 0 {
				t.Fatalf("unexpected save or dispatch: record %+v, want %+v", k.record(), want)
			}
		})
	}
}

func TestResumeRepairedReviewRefusesStaleResult(t *testing.T) {
	k := ordinaryRepair(t, true, true, false, 1)
	before := k.record()
	k.f.reviewer.results = []*runner.ReviewResult{approve()}
	k.f.reviewer.onCall = func() {
		var err error
		if before, err = k.e.recs.Save(before); err != nil {
			t.Fatal(err)
		}
	}
	res := k.f.run(context.Background())
	wantOutcome(t, res, ResumeStepFailed, ResumeStepCheckpoint)
	if !errors.Is(res.Err, ErrResumeRecordChanged) || res.Review != nil || !reflect.DeepEqual(before, k.record()) {
		t.Fatalf("stale verdict was not discarded: %+v", res)
	}
	k.f.assertNothingPublished()
}
