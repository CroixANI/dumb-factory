package delivery

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

const checkpointWarning = "review checkpointing disabled"

// recordedLoop is a review loop checkpointing into a real record store on a
// temporary state directory, with the existing fake reviewer, coder and GitHub.
type recordedLoop struct {
	*reviewLoop
	lock *store.RepoLock
	recs *store.ReviewRecords
	logs *syncBuffer
}

func newRecordedLoop(t *testing.T, maxRounds int, rev *fakeReviewer, coder *fakeCoder, gh *fakeGH) *recordedLoop {
	t.Helper()
	lock, err := store.AcquireRepoLock(t.TempDir(), "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Release() })
	recs, err := lock.ReviewRecords()
	if err != nil {
		t.Fatal(err)
	}
	l := newTestLoop(t, maxRounds, rev, coder, gh)
	return withCheckpoint(l, lock, recs)
}

func withCheckpoint(l *reviewLoop, lock *store.RepoLock, recs *store.ReviewRecords) *recordedLoop {
	// The checkpoint logs to its own sink: the review loop's lines name heads
	// and verdicts, which the checkpoint warnings must never repeat.
	logs := &syncBuffer{}
	_, pr, err := github.ParsePRURL(l.prURL)
	if err != nil {
		panic(err)
	}
	l.checkpoint = newReviewCheckpoint(recs, l.issue.Number, l.prURL, l.branch, slog.New(slog.NewTextHandler(logs, nil)))
	if l.checkpoint == nil || l.checkpoint.pr != pr {
		panic("checkpoint was not built")
	}
	return &recordedLoop{reviewLoop: l, lock: lock, recs: recs, logs: logs}
}

// followPR makes the fake snapshots describe l's own pull request instead of
// the default one, for loops that review another PR number or repository.
func followPR(t *testing.T, l *reviewLoop) {
	t.Helper()
	_, number, err := github.ParsePRURL(l.prURL)
	if err != nil {
		t.Fatal(err)
	}
	inner := l.snapshot
	l.snapshot = func(ctx context.Context, repo, prURL string) (github.PRSnapshot, error) {
		s, err := inner(ctx, repo, prURL)
		s.URL, s.Number = l.prURL, number
		return s, err
	}
}

func (r *recordedLoop) load(t *testing.T) store.ReviewRecord {
	t.Helper()
	return loadRecord(t, r.recs, 9)
}

func loadRecord(t *testing.T, recs *store.ReviewRecords, pr int) store.ReviewRecord {
	t.Helper()
	rec, err := recs.Load(pr)
	if err != nil {
		t.Fatalf("Load(%d): %v", pr, err)
	}
	return rec
}

func (r *recordedLoop) assertRetired(t *testing.T) {
	t.Helper()
	if _, err := r.recs.Load(9); !errors.Is(err, store.ErrReviewRecordMissing) {
		t.Fatalf("Load after the terminal outcome = %v, want a missing record", err)
	}
}

func (r *recordedLoop) warnings() int {
	return strings.Count(logText(r.logs), checkpointWarning)
}

func (r *recordedLoop) recordPath() string {
	return filepath.Join(filepath.Dir(r.lock.Path()), store.ReviewRecordsDirName, "pr-9.json")
}

func wantInterim(t *testing.T, rec store.ReviewRecord, phase store.ReviewPhase, round, maxRounds int, head string, effects ...store.ReviewEffect) {
	t.Helper()
	if rec.Repository != "o/r" || rec.Issue != 7 || rec.PR != 9 || rec.Branch != "feat/issue-7-x" {
		t.Errorf("identity = %s issue %d pr %d branch %s", rec.Repository, rec.Issue, rec.PR, rec.Branch)
	}
	if rec.Phase != phase || rec.Round != round || rec.MaxRounds != maxRounds || rec.HeadSHA != head {
		t.Errorf("phase=%s round=%d/%d head=%s; want %s %d/%d %s", rec.Phase, rec.Round, rec.MaxRounds, rec.HeadSHA, phase, round, maxRounds, head)
	}
	if !rec.Interim || rec.ReplayEligible() || rec.FixSHA != "" {
		t.Errorf("record must be interim, never replayable and without a fix commit: %+v", rec)
	}
	if len(rec.Effects) != len(effects) || (len(effects) > 0 && !reflect.DeepEqual(rec.Effects, effects)) {
		t.Errorf("effects = %+v, want %+v", rec.Effects, effects)
	}
}

// TestReviewCheckpointRecordsVerifiedRoundStartBeforeReviewer checks the
// record the reviewer already sees: identity, head, round and budget.
func TestReviewCheckpointRecordsVerifiedRoundStartBeforeReviewer(t *testing.T) {
	gh := &fakeGH{}
	rev := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
	rl := newRecordedLoop(t, 3, rev, successCoder(), gh)
	var atReview store.ReviewRecord
	rev.onCall = func() { atReview = rl.load(t) }

	if got := rl.run(context.Background()); got != reviewApproved {
		t.Fatalf("outcome = %v, want approved", got)
	}
	wantInterim(t, atReview, store.ReviewPhaseReview, 1, 3, publishedSHA(0))
	if atReview.Verdict != nil || atReview.Revision != 1 {
		t.Errorf("round start holds verdict %v at revision %d", atReview.Verdict, atReview.Revision)
	}
}

// TestReviewCheckpointRecordsValidatedVerdictBeforeComment checks the verdict
// with reviewer identity and findings, and that it already exists when the
// round comment is posted.
func TestReviewCheckpointRecordsValidatedVerdictBeforeComment(t *testing.T) {
	gh := &fakeGH{}
	rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}
	coder := successCoder()
	rl := newRecordedLoop(t, 3, rev, coder, gh)
	var atComment, atFix store.ReviewRecord
	rl.comment = func(ctx context.Context, repo, prURL, body string) error {
		if atComment.Revision == 0 {
			atComment = rl.load(t)
		}
		return gh.comment(ctx, repo, prURL, body)
	}
	coder.onCall = func() { atFix = rl.load(t) }

	if got := rl.run(context.Background()); got != reviewApproved {
		t.Fatalf("outcome = %v, want approved", got)
	}
	// The fix start is recorded before the coder runs, one revision later.
	for name, rec := range map[string]store.ReviewRecord{"comment": atComment, "fix": atFix} {
		phase, revision := store.ReviewPhaseVerdict, uint64(2)
		if name == "fix" {
			phase, revision = store.ReviewPhaseFix, 3
		}
		wantInterim(t, rec, phase, 1, 3, publishedSHA(0))
		want := &store.ReviewVerdict{
			Verdict: store.ReviewVerdictRequestChanges, Provider: "codex", Model: "m1", Summary: "missing tests",
			Findings: []store.ReviewFinding{{File: "main.go", Line: 42, Severity: "blocker", Comment: "add a test for X"}},
		}
		if !reflect.DeepEqual(rec.Verdict, want) || rec.Revision != revision {
			t.Errorf("at %s: verdict %+v revision %d, want %+v at revision %d", name, rec.Verdict, rec.Revision, want, revision)
		}
	}
}

// TestReviewCheckpointKeepsBudgetAcrossRoundsAndRetiresOnReady follows two
// rounds: the second starts on the pushed head with the same budget and no
// verdict, and the confirmed Ready retires the record.
func TestReviewCheckpointKeepsBudgetAcrossRoundsAndRetiresOnReady(t *testing.T) {
	gh := &fakeGH{}
	rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}
	rl := newRecordedLoop(t, 3, rev, successCoder(), gh)
	var second, atReady store.ReviewRecord
	rev.onCall = func() {
		if rev.calls == 2 {
			second = rl.load(t)
		}
	}
	rl.ready = func(ctx context.Context, repo, prURL string) error {
		atReady = rl.load(t)
		return gh.ready(ctx, repo, prURL)
	}

	if got := rl.run(context.Background()); got != reviewApproved {
		t.Fatalf("outcome = %v, want approved", got)
	}
	wantInterim(t, second, store.ReviewPhaseReview, 2, 3, publishedSHA(1))
	// Round 1 saves its start, verdict, fix start, push intent and confirmation.
	if second.Verdict != nil || second.Revision != 6 {
		t.Errorf("round 2 start: verdict %v revision %d", second.Verdict, second.Revision)
	}
	wantInterim(t, atReady, store.ReviewPhaseApproved, 2, 3, publishedSHA(1), readyEffect(2, publishedSHA(1), store.ReviewEffectPending))
	if atReady.Verdict == nil || atReady.Verdict.Verdict != store.ReviewVerdictApprove {
		t.Errorf("record at Ready = %+v", atReady.Verdict)
	}
	rl.assertRetired(t)
}

// TestReviewCheckpointKeepsRecordWhenReviewEndsWithoutTerminalOutcome covers
// every outcome that is not a confirmed Ready, merge or closure.
func TestReviewCheckpointKeepsRecordWhenReviewEndsWithoutTerminalOutcome(t *testing.T) {
	t.Run("rounds exhausted", func(t *testing.T) {
		gh := &fakeGH{}
		rl := newRecordedLoop(t, 1, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}, successCoder(), gh)
		if got := rl.run(context.Background()); got != reviewEscalated {
			t.Fatalf("outcome = %v, want escalated", got)
		}
		rec := rl.load(t)
		wantInterim(t, rec, store.ReviewPhaseVerdict, 1, 1, publishedSHA(0), labelEffect(1, publishedSHA(0), store.ReviewEffectConfirmed))
		if len(rec.Verdict.Findings) != 1 {
			t.Errorf("findings = %+v", rec.Verdict.Findings)
		}
	})
	t.Run("reviewer failed", func(t *testing.T) {
		rev := &fakeReviewer{results: []*runner.ReviewResult{nil}, errs: []error{errors.New("boom")}}
		rl := newRecordedLoop(t, 3, rev, successCoder(), &fakeGH{})
		if got := rl.run(context.Background()); got != reviewEscalated {
			t.Fatalf("outcome = %v, want escalated", got)
		}
		wantInterim(t, rl.load(t), store.ReviewPhaseReview, 1, 3, publishedSHA(0), labelEffect(1, publishedSHA(0), store.ReviewEffectConfirmed))
	})
	t.Run("coder failed", func(t *testing.T) {
		coder := &fakeCoder{err: errors.New("boom")}
		rl := newRecordedLoop(t, 3, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}, coder, &fakeGH{})
		if got := rl.run(context.Background()); got != reviewEscalated {
			t.Fatalf("outcome = %v, want escalated", got)
		}
		// The fix started and never produced a commit: the start stays recorded.
		wantInterim(t, rl.load(t), store.ReviewPhaseFix, 1, 3, publishedSHA(0), labelEffect(1, publishedSHA(0), store.ReviewEffectConfirmed))
	})
}

// TestReviewCheckpointRetiresOnObservedMergeOrClosure checks that a merge or
// closure seen by the loop retires the record.
func TestReviewCheckpointRetiresOnObservedMergeOrClosure(t *testing.T) {
	for _, tc := range []struct {
		state string
		want  reviewOutcome
	}{
		{"MERGED", reviewMerged},
		{"CLOSED", reviewClosed},
	} {
		t.Run(tc.state, func(t *testing.T) {
			gh := &fakeGH{}
			rev := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
			rl := newRecordedLoop(t, 3, rev, successCoder(), gh)
			reads := 0
			rl.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
				reads++
				if reads == 1 {
					return draftSnapshot(publishedSHA(0)), nil
				}
				return snap("UNKNOWN", tc.state, publishedSHA(0)), nil
			}

			if got := rl.run(context.Background()); got != tc.want {
				t.Fatalf("outcome = %v, want %v", got, tc.want)
			}
			if len(gh.comments) != 0 || gh.readies != 0 {
				t.Fatalf("comments=%q readies=%d after the PR ended", gh.comments, gh.readies)
			}
			rl.assertRetired(t)
		})
	}
}

// TestReviewCheckpointStaleHeadStoresNoVerdict checks that a head that moved
// during the review is never recorded as a verdict, and that a head that cannot
// be verified before the round starts creates no record at all.
func TestReviewCheckpointStaleHeadStoresNoVerdict(t *testing.T) {
	t.Run("moved during the review", func(t *testing.T) {
		gh := &fakeGH{}
		rev := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
		rl := newRecordedLoop(t, 3, rev, successCoder(), gh)
		rev.onCall = func() { gh.remoteHead = publishedSHA(4) }

		if got := rl.run(context.Background()); got == reviewApproved {
			t.Fatalf("outcome = %v for a stale verdict", got)
		}
		for _, c := range gh.comments {
			if strings.Contains(c, "looks good") {
				t.Fatalf("stale verdict was published: %q", c)
			}
		}
		rec := rl.load(t)
		wantInterim(t, rec, store.ReviewPhaseReview, 1, 3, publishedSHA(0), labelEffect(1, publishedSHA(0), store.ReviewEffectConfirmed))
		if rec.Verdict != nil {
			t.Errorf("stale verdict stored: %+v", rec.Verdict)
		}
	})
	t.Run("unverified before the round", func(t *testing.T) {
		gh := &fakeGH{headFn: func(int) (string, error) { return "", errors.New("dirty checkout") }}
		rev := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
		rl := newRecordedLoop(t, 3, rev, successCoder(), gh)

		if got := rl.run(context.Background()); got != reviewEscalated {
			t.Fatalf("outcome = %v, want escalated", got)
		}
		if rev.calls != 0 {
			t.Errorf("reviewer ran %d times on an unverified head", rev.calls)
		}
		if _, err := rl.recs.Load(9); !errors.Is(err, store.ErrReviewRecordMissing) {
			t.Fatalf("Load = %v, want no record for a round that never started", err)
		}
	})
}

// TestReviewCheckpointRepeatsSameRoundAfterConflictRepair checks that a
// conflict repair after approval restarts the same round on the new head and
// drops the invalidated approval from the record.
func TestReviewCheckpointRepeatsSameRoundAfterConflictRepair(t *testing.T) {
	gh := &fakeGH{}
	rev := &fakeReviewer{results: []*runner.ReviewResult{approve(), approve()}}
	rl := newRecordedLoop(t, 3, rev, successCoder(), gh)
	e := newRepairEnv(publishedSHA(0))
	r := e.repairer(rl.prURL)
	r.push = func(ctx context.Context, repo, workDir, branch, head string, logger *slog.Logger) (string, error) {
		return gh.push(ctx, repo, workDir, branch, head, logger)
	}
	checks := 0
	r.check = func(_ context.Context, _, head string) (git.MergeCheck, error) {
		checks++
		return git.MergeCheck{BaseSHA: testBaseSHA, HeadSHA: head, Conflict: checks == 2}, nil
	}
	e.draft, r.draft = true, true
	rl.conflicts = r
	var starts []store.ReviewRecord
	rev.onCall = func() { starts = append(starts, rl.load(t)) }

	if got := rl.run(context.Background()); got != reviewApproved {
		t.Fatalf("outcome = %v, want approved", got)
	}
	if len(starts) != 2 {
		t.Fatalf("reviewer ran %d times, want 2", len(starts))
	}
	wantInterim(t, starts[0], store.ReviewPhaseReview, 1, 3, publishedSHA(0))
	wantPhase(t, "repeated round start", starts[1], store.ReviewPhaseReview, 1, publishedSHA(1), "")
	// Verdict save, repair intent, its confirmation and the new start follow the first start.
	if starts[1].Verdict != nil || starts[1].Revision != 5 {
		t.Errorf("repeated round start: verdict %v revision %d, want none at revision 5", starts[1].Verdict, starts[1].Revision)
	}
	wantEffects(t, "repeated round start", starts[1], repairEffect(1, publishedSHA(0), publishedSHA(1), store.ReviewEffectConfirmed))
	rl.assertRetired(t)
}

// TestReviewCheckpointQuotaPauseKeepsRoundAndRecord checks that a pause never
// advances or rewrites the record, and that a stop on a pause keeps it.
func TestReviewCheckpointQuotaPauseKeepsRoundAndRecord(t *testing.T) {
	t.Run("review resumed", func(t *testing.T) {
		rev := &fakeReviewer{
			results: []*runner.ReviewResult{nil, nil, approve()},
			errs:    []error{reviewQuota(), skipped("codex", nil)},
		}
		gh := &fakeGH{}
		rl := newRecordedLoop(t, 3, rev, successCoder(), gh)
		enablePause(rl.reviewLoop, openDraftAt(publishedSHA(0)))
		var attempts []store.ReviewRecord
		rev.onCall = func() { attempts = append(attempts, rl.load(t)) }

		if got := rl.run(context.Background()); got != reviewApproved {
			t.Fatalf("outcome = %v, want approved", got)
		}
		if len(attempts) != 3 {
			t.Fatalf("review attempts = %d, want 3", len(attempts))
		}
		for i, rec := range attempts {
			wantInterim(t, rec, store.ReviewPhaseReview, 1, 3, publishedSHA(0))
			if rec.Revision != 1 {
				t.Errorf("attempt %d saw revision %d; a pause must not rewrite the round start", i+1, rec.Revision)
			}
		}
		rl.assertRetired(t)
	})
	t.Run("review stopped", func(t *testing.T) {
		rev := &fakeReviewer{results: []*runner.ReviewResult{nil}, errs: []error{reviewQuota()}}
		rl := newRecordedLoop(t, 3, rev, successCoder(), &fakeGH{})
		if got := rl.run(context.Background()); got != reviewPaused {
			t.Fatalf("outcome = %v, want paused", got)
		}
		wantInterim(t, rl.load(t), store.ReviewPhaseReview, 1, 3, publishedSHA(0))
	})
	t.Run("fix stopped", func(t *testing.T) {
		coder := &fakeCoder{err: skipped("claude", quotaErr(time.Time{}))}
		rl := newRecordedLoop(t, 3, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}, coder, &fakeGH{})
		if got := rl.run(context.Background()); got != reviewPaused {
			t.Fatalf("outcome = %v, want paused", got)
		}
		rec := rl.load(t)
		wantInterim(t, rec, store.ReviewPhaseFix, 1, 3, publishedSHA(0))
		if rec.Verdict == nil || len(rec.Verdict.Findings) != 1 {
			t.Errorf("findings lost on a paused fix: %+v", rec.Verdict)
		}
	})
	t.Run("fix resumed keeps findings and round", func(t *testing.T) {
		coder := &scriptedCoder{step: func(n int, _, _ string) (*runner.CoderResult, error) {
			if n == 1 {
				return nil, quotaErr(time.Time{})
			}
			return &runner.CoderResult{Status: "success", Branch: strPtr("feat/issue-7-x")}, nil
		}}
		gh := &fakeGH{}
		rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}
		rl := newRecordedLoop(t, 3, rev, nil, gh)
		rl.newCoder = func(int) runner.Coder { return coder }
		enablePause(rl.reviewLoop, &pausedPR{snap: func(int) (github.PRSnapshot, error) { return draftSnapshot(gh.publishedHead()), nil }})
		var duringFix []store.ReviewRecord
		inner := rl.newCoder
		rl.newCoder = func(round int) runner.Coder {
			return coderFunc(func(ctx context.Context, prompt, dir string) (*runner.CoderResult, error) {
				duringFix = append(duringFix, rl.load(t))
				return inner(round).Run(ctx, prompt, dir)
			})
		}

		if got := rl.run(context.Background()); got != reviewApproved {
			t.Fatalf("outcome = %v, want approved", got)
		}
		if len(duringFix) != 2 {
			t.Fatalf("fix attempts = %d, want 2", len(duringFix))
		}
		for i, rec := range duringFix {
			wantInterim(t, rec, store.ReviewPhaseFix, 1, 3, publishedSHA(0))
			if rec.Revision != 3 || rec.Verdict == nil || len(rec.Verdict.Findings) != 1 {
				t.Errorf("fix attempt %d saw revision %d findings %+v", i+1, rec.Revision, rec.Verdict)
			}
		}
	})
}

type coderFunc func(ctx context.Context, prompt, dir string) (*runner.CoderResult, error)

func (f coderFunc) Run(ctx context.Context, prompt, dir string) (*runner.CoderResult, error) {
	return f(ctx, prompt, dir)
}

// TestReviewCheckpointCancellationKeepsRecord checks that shutdown stops the
// loop with its record in place, at the step it reached.
func TestReviewCheckpointCancellationKeepsRecord(t *testing.T) {
	t.Run("during the review", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		rev := &fakeReviewer{results: []*runner.ReviewResult{nil}, errs: []error{context.Canceled}, onCall: cancel}
		rl := newRecordedLoop(t, 3, rev, successCoder(), &fakeGH{})
		if got := rl.run(ctx); got != reviewCanceled {
			t.Fatalf("outcome = %v, want canceled", got)
		}
		wantInterim(t, rl.load(t), store.ReviewPhaseReview, 1, 3, publishedSHA(0))
	})
	t.Run("while commenting", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}
		rl := newRecordedLoop(t, 3, rev, successCoder(), &fakeGH{})
		rl.comment = func(context.Context, string, string, string) error {
			cancel()
			return context.Canceled
		}
		if got := rl.run(ctx); got != reviewCanceled {
			t.Fatalf("outcome = %v, want canceled", got)
		}
		rec := rl.load(t)
		wantInterim(t, rec, store.ReviewPhaseVerdict, 1, 3, publishedSHA(0))
		if rec.Verdict == nil || rec.Verdict.Verdict != store.ReviewVerdictRequestChanges {
			t.Errorf("verdict = %+v", rec.Verdict)
		}
	})
}

// TestReviewCheckpointNeverTouchesAnExistingRecord checks that an earlier
// record of the PR, whatever its state, is neither overwritten, retired nor
// replaced by a fresh start, and that the review ends as it would without it.
func TestReviewCheckpointNeverTouchesAnExistingRecord(t *testing.T) {
	foreign := store.ReviewRecord{
		Repository: "o/r", Issue: 99, PR: 9, Branch: "other-branch", HeadSHA: publishedSHA(3),
		Round: 2, MaxRounds: 2, Phase: store.ReviewPhaseReview,
		Effects: []store.ReviewEffect{{Key: "k", Kind: store.ReviewEffectPush, State: store.ReviewEffectPending, Round: 2, HeadSHA: publishedSHA(3)}},
	}
	interimOfSamePR := store.ReviewRecord{
		Repository: "o/r", Issue: 7, PR: 9, Branch: "feat/issue-7-x", HeadSHA: publishedSHA(0),
		Round: 1, MaxRounds: 3, Phase: store.ReviewPhaseReview, Interim: true,
	}
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, rl *recordedLoop)
	}{
		{"unrelated record", func(t *testing.T, rl *recordedLoop) {
			if _, err := rl.recs.Save(foreign); err != nil {
				t.Fatal(err)
			}
		}},
		{"interim record of the same pull request", func(t *testing.T, rl *recordedLoop) {
			if _, err := rl.recs.Save(interimOfSamePR); err != nil {
				t.Fatal(err)
			}
		}},
		{"corrupt record", func(t *testing.T, rl *recordedLoop) {
			writeRecordFile(t, rl, []byte("{ truncated"))
		}},
		{"record of a newer version", func(t *testing.T, rl *recordedLoop) {
			writeRecordFile(t, rl, []byte(`{"schema_version": 99}`))
		}},
		{"empty record", func(t *testing.T, rl *recordedLoop) {
			writeRecordFile(t, rl, nil)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gh := &fakeGH{}
			rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}
			rl := newRecordedLoop(t, 3, rev, successCoder(), gh)
			tc.setup(t, rl)
			before, err := os.ReadFile(rl.recordPath())
			if err != nil {
				t.Fatal(err)
			}

			if got := rl.run(context.Background()); got != reviewApproved {
				t.Fatalf("outcome = %v, want approved: an old record must not change the review", got)
			}
			after, err := os.ReadFile(rl.recordPath())
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("record changed or was removed: %v\nbefore:\n%s\nafter:\n%s", err, before, after)
			}
			if n := rl.warnings(); n != 1 {
				t.Fatalf("warnings = %d, want exactly one\n%s", n, logText(rl.logs))
			}
			if gh.readies != 1 || len(gh.comments) != 2 || len(gh.pushes) != 1 {
				t.Fatalf("review was altered: readies=%d comments=%d pushes=%v", gh.readies, len(gh.comments), gh.pushes)
			}
		})
	}
}

func writeRecordFile(t *testing.T, rl *recordedLoop, data []byte) {
	t.Helper()
	if err := os.WriteFile(rl.recordPath(), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestReviewCheckpointPersistenceFailureWarnsOnceAndDisables injects failures
// after the round start and checks that the review ends as it would without
// records, that nothing is written afterwards and that the warning never
// quotes review content.
func TestReviewCheckpointPersistenceFailureWarnsOnceAndDisables(t *testing.T) {
	const secret = "SECRET-FINDING-TEXT"
	for _, tc := range []struct {
		name string
		// result is the reviewer's first result; nil uses a normal one.
		result func() *runner.ReviewResult
		// inject breaks storage when the first review starts.
		inject func(t *testing.T, rl *recordedLoop)
		// frozen: the record of the failed verdict must stay as the round
		// start left it, and the confirmed Ready retires it.
		frozen bool
	}{
		{
			name: "finding too large for a record",
			result: func() *runner.ReviewResult {
				res := requestChanges()
				res.Summary = "SECRET-SUMMARY"
				res.Comments[0].Comment = secret + strings.Repeat("x", store.MaxReviewFindingBytes)
				return res
			},
			frozen: true,
		},
		{
			name: "directory replaced after the round start",
			inject: func(t *testing.T, rl *recordedLoop) {
				dir := filepath.Dir(rl.recordPath())
				if err := os.RemoveAll(dir); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(dir, []byte("not a directory"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "ownership lost after the round start",
			inject: func(t *testing.T, rl *recordedLoop) {
				if err := rl.lock.Release(); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gh := &fakeGH{}
			first := requestChanges()
			if tc.result != nil {
				first = tc.result()
			}
			rev := &fakeReviewer{results: []*runner.ReviewResult{first, approve()}}
			rl := newRecordedLoop(t, 3, rev, successCoder(), gh)
			var secondRound store.ReviewRecord
			rev.onCall = func() {
				switch {
				case rev.calls == 1 && tc.inject != nil:
					tc.inject(t, rl)
				case rev.calls == 2 && tc.frozen:
					secondRound = rl.load(t)
				}
			}

			if got := rl.run(context.Background()); got != reviewApproved {
				t.Fatalf("outcome = %v, want approved: persistence must not change the result", got)
			}
			if gh.readies != 1 || len(gh.comments) != 2 || len(gh.pushes) != 1 || len(gh.labels) != 0 {
				t.Fatalf("review was altered: readies=%d comments=%d pushes=%v labels=%v", gh.readies, len(gh.comments), gh.pushes, gh.labels)
			}
			if n := rl.warnings(); n != 1 {
				t.Fatalf("warnings = %d, want exactly one\n%s", n, logText(rl.logs))
			}
			for _, leaked := range []string{secret, "SECRET-SUMMARY", "add a test for X", "missing tests", "looks good", publishedSHA(0), "feat/issue-7-x"} {
				if strings.Contains(logText(rl.logs), leaked) {
					t.Errorf("warning exposes review data %q:\n%s", leaked, logText(rl.logs))
				}
			}
			if tc.frozen {
				// Round 2 started after the failure and left no trace.
				wantInterim(t, secondRound, store.ReviewPhaseReview, 1, 3, publishedSHA(0))
				rl.assertRetired(t)
			}
		})
	}
}

// TestReviewCheckpointRejectsBudgetBeyondRecordBound checks that a configured
// budget a record cannot hold disables checkpoints without changing rounds.
func TestReviewCheckpointRejectsBudgetBeyondRecordBound(t *testing.T) {
	gh := &fakeGH{}
	rev := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
	rl := newRecordedLoop(t, store.MaxReviewRounds+1, rev, successCoder(), gh)
	rl.reviewerCfg = &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: "codex", Model: "m1"}, MaxRounds: store.MaxReviewRounds + 1}

	if got := rl.run(context.Background()); got != reviewApproved {
		t.Fatalf("outcome = %v, want approved", got)
	}
	if rl.warnings() != 1 {
		t.Fatalf("want one warning:\n%s", logText(rl.logs))
	}
	if ids, err := rl.recs.List(); err != nil || len(ids) != 0 {
		t.Fatalf("records = %v, %v; want none", ids, err)
	}
}

// TestReviewCheckpointIsolatesConcurrentReviews runs reviews of different
// pull requests over one store: each keeps only its own record.
func TestReviewCheckpointIsolatesConcurrentReviews(t *testing.T) {
	lock, err := store.AcquireRepoLock(t.TempDir(), "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Release() }()
	recs, err := lock.ReviewRecords()
	if err != nil {
		t.Fatal(err)
	}

	const reviews = 8
	var wg sync.WaitGroup
	kept := map[int]bool{}
	for i := 0; i < reviews; i++ {
		pr, issue := 20+i, 120+i
		escalate := i%2 == 0
		kept[pr] = escalate
		results := []*runner.ReviewResult{approve()}
		if escalate {
			res := requestChanges()
			res.Comments[0].Comment = fmt.Sprintf("finding of pr %d", pr)
			results = []*runner.ReviewResult{res}
		}
		l := newTestLoop(t, 1, &fakeReviewer{results: results}, successCoder(), &fakeGH{})
		l.prURL = fmt.Sprintf("https://github.com/o/r/pull/%d", pr)
		l.issue = &github.Issue{Number: issue, Title: "t"}
		l.logger = discardLogger()
		followPR(t, l)
		l.checkpoint = newReviewCheckpoint(recs, issue, l.prURL, l.branch, l.logger)
		wg.Add(1)
		go func() {
			defer wg.Done()
			l.run(context.Background())
		}()
	}
	wg.Wait()

	ids, err := recs.List()
	if err != nil {
		t.Fatal(err)
	}
	want := 0
	for pr, keep := range kept {
		if !keep {
			if _, err := recs.Load(pr); !errors.Is(err, store.ErrReviewRecordMissing) {
				t.Errorf("approved pr %d kept a record: %v", pr, err)
			}
			continue
		}
		want++
		rec := loadRecord(t, recs, pr)
		if rec.Issue != 100+pr || rec.PR != pr || rec.Phase != store.ReviewPhaseVerdict ||
			rec.Verdict == nil || rec.Verdict.Findings[0].Comment != fmt.Sprintf("finding of pr %d", pr) {
			t.Errorf("record of pr %d holds another review: %+v", pr, rec)
		}
	}
	if len(ids) != want {
		t.Errorf("records = %v, want %d", ids, want)
	}
}

// TestReviewCheckpointWiring checks what the worker passes to the loop: only
// the ordinary issue review checkpoints, and only with a store and a valid PR.
func TestReviewCheckpointWiring(t *testing.T) {
	lock, err := store.AcquireRepoLock(t.TempDir(), "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Release() }()
	recs, err := lock.ReviewRecords()
	if err != nil {
		t.Fatal(err)
	}

	t.Run("options reach the worker", func(t *testing.T) {
		cfg := &config.Config{Repo: "o/r"}
		d := New(Options{Config: cfg, Owner: "o", Repo: "r", ReviewRecords: recs})
		if d.worker.records != recs {
			t.Fatal("delivery dropped the review record store")
		}
		if New(Options{Config: cfg, Owner: "o", Repo: "r"}).worker.records != nil {
			t.Fatal("a worker without a store has one")
		}
	})
	t.Run("conflict re-review does not checkpoint", func(t *testing.T) {
		cfg := &config.Config{Repo: "o/r", Reviewer: &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: "codex"}}}
		w := &issueWorker{cfg: cfg, logger: discardLogger(), records: recs}
		if l := w.newReviewLoop(&github.Issue{Number: 7}, "p", "dir", "b", testPRURL, discardLogger()); l == nil || l.checkpoint != nil {
			t.Fatalf("newReviewLoop = %+v; the ordinary review sets the checkpoint itself", l)
		}
	})
	t.Run("no store or no pull request number", func(t *testing.T) {
		if newReviewCheckpoint(nil, 7, testPRURL, "b", discardLogger()) != nil {
			t.Error("checkpoint without a store")
		}
		logs := &syncBuffer{}
		if newReviewCheckpoint(recs, 7, "https://example.com/x", "b", slog.New(slog.NewTextHandler(logs, nil))) != nil {
			t.Error("checkpoint for an unparsable pull request")
		}
		if !strings.Contains(logText(logs), checkpointWarning) {
			t.Errorf("no warning for an unparsable pull request:\n%s", logText(logs))
		}
	})
	t.Run("nil checkpoint is inert", func(*testing.T) {
		var c *reviewCheckpoint
		c.roundStarted(1, 3, publishedSHA(0))
		c.verdictReached(1, 3, publishedSHA(0), "p", "m", approve())
		c.finish(reviewApproved)
	})
}

// TestReviewCheckpointBindsRepositoryToRecords checks that a pull request of
// another repository never writes into these records, whatever its number, and
// that the owner and name match without regard to case.
func TestReviewCheckpointBindsRepositoryToRecords(t *testing.T) {
	lock, err := store.AcquireRepoLock(t.TempDir(), "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Release() }()
	recs, err := lock.ReviewRecords()
	if err != nil {
		t.Fatal(err)
	}

	for _, url := range []string{
		"https://github.com/other/r/pull/9",
		"https://github.com/o/other/pull/9",
		"https://github.com/o/r2/pull/9",
		"https://github.com/oo/r/pull/9",
	} {
		logs := &syncBuffer{}
		if c := newReviewCheckpoint(recs, 7, url, "b", slog.New(slog.NewTextHandler(logs, nil))); c != nil {
			t.Errorf("checkpoint built for %s", url)
		}
		if !strings.Contains(logText(logs), checkpointWarning) || strings.Contains(logText(logs), url) {
			t.Errorf("want one warning without the URL for %s:\n%s", url, logText(logs))
		}
	}
	for _, url := range []string{
		"https://github.com/o/r/pull/9",
		"https://github.com/O/R/pull/9",
		"https://GITHUB.com/o/R/pull/9",
	} {
		if newReviewCheckpoint(recs, 7, url, "b", discardLogger()) == nil {
			t.Errorf("no checkpoint for %s", url)
		}
	}

	// A whole review of another repository's PR 9 leaves no record behind.
	gh := &fakeGH{}
	l := newTestLoop(t, 3, &fakeReviewer{results: []*runner.ReviewResult{approve()}}, successCoder(), gh)
	l.repo, l.prURL = "other/r", "https://github.com/other/r/pull/9"
	followPR(t, l)
	l.checkpoint = newReviewCheckpoint(recs, 7, l.prURL, l.branch, discardLogger())
	if got := l.run(context.Background()); got != reviewApproved {
		t.Fatalf("outcome = %v, want approved", got)
	}
	if ids, err := recs.List(); err != nil || len(ids) != 0 {
		t.Fatalf("records = %v, %v; want none", ids, err)
	}
}

// TestReviewCheckpointNeverRetiresAChangedRecord checks that a record another
// writer replaced, or that is no longer the revision this run saved, stays
// after Ready, merge or closure.
func TestReviewCheckpointNeverRetiresAChangedRecord(t *testing.T) {
	takeOver := func(t *testing.T, rl *recordedLoop) store.ReviewRecord {
		t.Helper()
		cur := rl.load(t)
		cur.Interim = false
		cur.Effects = append(cur.Effects, store.ReviewEffect{Key: "k", Kind: store.ReviewEffectComment, State: store.ReviewEffectConfirmed, Round: cur.Round, HeadSHA: cur.HeadSHA, CommentID: "IC_9"})
		saved, err := rl.recs.Save(cur)
		if err != nil {
			t.Fatalf("other writer: %v", err)
		}
		return saved
	}
	t.Run("changed before the next save", func(t *testing.T) {
		rev := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
		rl := newRecordedLoop(t, 3, rev, successCoder(), &fakeGH{})
		var other store.ReviewRecord
		rev.onCall = func() { other = takeOver(t, rl) }

		if got := rl.run(context.Background()); got != reviewApproved {
			t.Fatalf("outcome = %v, want approved", got)
		}
		if n := rl.warnings(); n != 1 {
			t.Fatalf("warnings = %d, want one\n%s", n, logText(rl.logs))
		}
		if got := rl.load(t); !reflect.DeepEqual(got, other) {
			t.Fatalf("other writer's record was changed or retired:\n got %+v\nwant %+v", got, other)
		}
	})
	t.Run("changed during the Ready confirmation", func(t *testing.T) {
		gh := &fakeGH{}
		rl := newRecordedLoop(t, 3, &fakeReviewer{results: []*runner.ReviewResult{approve()}}, successCoder(), gh)
		var other store.ReviewRecord
		rl.ready = func(ctx context.Context, repo, prURL string) error {
			other = takeOver(t, rl)
			return gh.ready(ctx, repo, prURL)
		}

		if got := rl.run(context.Background()); got != reviewApproved {
			t.Fatalf("outcome = %v, want approved", got)
		}
		if got := rl.load(t); !reflect.DeepEqual(got, other) {
			t.Fatalf("other writer's record was changed or retired:\n got %+v\nwant %+v", got, other)
		}
		if n := rl.warnings(); n != 1 || gh.readies != 1 {
			t.Fatalf("warnings = %d, readies = %d, want one each\n%s", n, gh.readies, logText(rl.logs))
		}
	})
	// The cases below change the record after the last save of the run, the
	// Ready confirmation, and before the record would be retired.
	afterLastSave := func(t *testing.T, change func(t *testing.T, rl *recordedLoop, gh *fakeGH)) *recordedLoop {
		t.Helper()
		gh := &fakeGH{}
		rl := newRecordedLoop(t, 3, &fakeReviewer{results: []*runner.ReviewResult{approve()}}, successCoder(), gh)
		got := rl.rounds(context.Background())
		if got != reviewApproved {
			t.Fatalf("outcome = %v, want approved", got)
		}
		change(t, rl, gh)
		rl.checkpoint.finish(got)
		return rl
	}
	t.Run("changed after the last save", func(t *testing.T) {
		var other store.ReviewRecord
		rl := afterLastSave(t, func(t *testing.T, rl *recordedLoop, _ *fakeGH) { other = takeOver(t, rl) })
		if got := rl.load(t); !reflect.DeepEqual(got, other) {
			t.Fatalf("other writer's record was retired:\n got %+v\nwant %+v", got, other)
		}
		if rl.warnings() != 0 || !strings.Contains(logText(rl.logs), "stays in place") {
			t.Fatalf("want a warning that the record stays:\n%s", logText(rl.logs))
		}
	})
	t.Run("record already gone", func(t *testing.T) {
		rl := afterLastSave(t, func(t *testing.T, rl *recordedLoop, _ *fakeGH) {
			if err := os.Remove(rl.recordPath()); err != nil {
				t.Fatal(err)
			}
		})
		rl.assertRetired(t)
		if logText(rl.logs) != "" {
			t.Fatalf("a record that is already retired must not warn:\n%s", logText(rl.logs))
		}
	})
	t.Run("record damaged", func(t *testing.T) {
		rl := afterLastSave(t, func(t *testing.T, rl *recordedLoop, _ *fakeGH) { writeRecordFile(t, rl, []byte("{ damaged")) })
		if data, err := os.ReadFile(rl.recordPath()); err != nil || string(data) != "{ damaged" {
			t.Fatalf("damaged record was removed or replaced: %q, %v", data, err)
		}
		if out := logText(rl.logs); strings.Count(out, "stays in place") != 1 || strings.Contains(out, "stored") {
			t.Fatalf("want one warning that the record stays, without a misleading reason:\n%s", out)
		}
	})
	t.Run("record is not a file", func(t *testing.T) {
		rl := afterLastSave(t, func(t *testing.T, rl *recordedLoop, _ *fakeGH) {
			if err := os.Remove(rl.recordPath()); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(rl.recordPath(), 0o700); err != nil {
				t.Fatal(err)
			}
		})
		if fi, err := os.Lstat(rl.recordPath()); err != nil || !fi.IsDir() {
			t.Fatalf("unsafe path was touched: %v", err)
		}
		if out := logText(rl.logs); strings.Count(out, "stays in place") != 1 || strings.Contains(out, "stored") {
			t.Fatalf("want one warning that the record stays:\n%s", out)
		}
	})
}

// TestReviewCheckpointReasonsNeverQuoteErrors checks that warnings carry fixed
// text for every kind of error, including unclassified ones that name paths
// or content.
func TestReviewCheckpointReasonsNeverQuoteErrors(t *testing.T) {
	c := &reviewCheckpoint{}
	for _, err := range []error{
		errors.New("open /home/someone/SECRET-PATH: permission denied"),
		fmt.Errorf("write review record: %w", errors.New("SECRET-CONTENT")),
		fmt.Errorf("%w: SECRET-CONTENT", store.ErrReviewRecordInvalid),
		fmt.Errorf("%w: unknown field SECRET-CONTENT", store.ErrReviewRecordCorrupt),
		fmt.Errorf("%w: SECRET-CONTENT", store.ErrReviewRecordVersion),
		fmt.Errorf("%w: SECRET-CONTENT", store.ErrReviewRecordUnsafe),
		fmt.Errorf("%w: SECRET-CONTENT", store.ErrReviewRecordStale),
		fmt.Errorf("%w: SECRET-CONTENT", store.ErrReviewRecordIdentity),
		fmt.Errorf("%w: SECRET-CONTENT", store.ErrReviewRecordTooLarge),
		fmt.Errorf("%w: SECRET-CONTENT", store.ErrReviewRecordLimit),
		fmt.Errorf("%w: SECRET-CONTENT", store.ErrRepoNotOwned),
		nil,
	} {
		if got := c.reason(err); got == "" || strings.Contains(got, "SECRET") || strings.Contains(got, "/home") {
			t.Errorf("reason(%v) = %q", err, got)
		}
	}
}
