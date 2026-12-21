package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

// exhaustedNote is the escalation comment of a review that used its last round.
const exhaustedNote = "## Automated review — automation stopped (round 2/2)\n\n" +
	"Automated review could not approve this pull request: the reviewer still requests changes after the final round.\n\n" +
	"The PR remains a **Draft**. Resolve the cause before resuming automation (`automation-stopped`).\n"

// runOrdinary runs a two-round review that ends in an escalation and returns the
// fake GitHub it wrote to. withRecords adds a checkpoint without any comment
// reads, which is what every loop had before comments were marked.
func runOrdinary(t *testing.T, withRecords bool) *fakeGH {
	t.Helper()
	gh := &fakeGH{}
	rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), requestChanges()}}
	if withRecords {
		rl := newRecordedLoop(t, 2, rev, successCoder(), gh)
		if got := rl.run(context.Background()); got != reviewEscalated {
			t.Fatalf("outcome = %v, want escalated", got)
		}
		return gh
	}
	l := newTestLoop(t, 2, rev, successCoder(), gh)
	if got := l.run(context.Background()); got != reviewEscalated {
		t.Fatalf("outcome = %v, want escalated", got)
	}
	return gh
}

// TestReviewCommentsKeepTheirVisibleFormatWithoutCommentReads pins the
// comments and the order of writes of an ordinary review. A loop without a
// checkpoint, and one with a checkpoint but no comment reads, post exactly the
// visible text and write in the same order.
func TestReviewCommentsKeepTheirVisibleFormatWithoutCommentReads(t *testing.T) {
	var want []string
	for round := 1; round <= 2; round++ {
		want = append(want, formatReviewComment(round, 2, "codex", "m1", publishedSHA(round-1), "request_changes", "missing tests",
			requestChanges().Comments))
	}
	want = append(want, exhaustedNote)

	plain, recorded := runOrdinary(t, false), runOrdinary(t, true)
	for name, gh := range map[string]*fakeGH{"no checkpoint": plain, "checkpoint without reads": recorded} {
		if strings.Join(gh.comments, "\x00") != strings.Join(want, "\x00") {
			t.Errorf("%s: comments = %q, want %q", name, gh.comments, want)
		}
		for _, c := range gh.comments {
			if strings.Contains(c, "dumb-factory:review-effect") || strings.Contains(c, "df:v1:") {
				t.Errorf("%s: unmarked review comment holds a marker: %q", name, c)
			}
		}
	}
	// A checkpoint reads the local fix commit once before each push.
	if got := strings.Replace(strings.Join(recorded.actionLog, ","), "verify,push", "push", 1); got != strings.Join(plain.actionLog, ",") {
		t.Errorf("writes differ:\nno checkpoint: %v\ncheckpoint:    %v", plain.actionLog, recorded.actionLog)
	}
}

// TestReviewCheckpointWithoutCommentReadsRecordsNoCommentEffects pins the
// records of a checkpoint that has no comment reads: no comment effect is ever
// added, pending or confirmed. Only the label of the escalation is recorded.
func TestReviewCheckpointWithoutCommentReadsRecordsNoCommentEffects(t *testing.T) {
	rl := newRecordedLoop(t, 2, &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), requestChanges()}}, successCoder(), &fakeGH{})
	if got := rl.run(context.Background()); got != reviewEscalated {
		t.Fatalf("outcome = %v, want escalated", got)
	}
	wantInterim(t, rl.load(t), store.ReviewPhaseVerdict, 2, 2, publishedSHA(1), labelEffect(2, publishedSHA(1), store.ReviewEffectConfirmed))
}

// commentWorld simulates the comments of pull request 9 and the two reads that
// confirm them, on top of the fake GitHub of the review loop tests.
type commentWorld struct {
	gh     *fakeGH
	viewer github.PRActor
	// onPost runs for the n-th post before it is applied. It may add other
	// comments to the history, and reports whether the post lands and which
	// error the caller sees.
	onPost func(w *commentWorld, n int, body string) (apply bool, err error)
	// evidenceHook and historyHook run at the start of the matching read.
	evidenceHook, historyHook func(ctx context.Context) error

	posts                       []string
	comments                    []github.PRComment
	evidenceReads, historyReads int
	evidenceDeadline            time.Time
	historyDeadline             time.Time
	postHadDeadline             bool
}

var mallory = github.PRActor{Login: "mallory", Type: "User"}

func (w *commentWorld) add(author github.PRActor, body string) {
	w.comments = append(w.comments, github.PRComment{
		ID: fmt.Sprintf("IC_%d", len(w.comments)+1), Author: author, Body: body,
		CreatedAt: time.Date(2026, 12, 19, 12, 0, len(w.comments), 0, time.UTC),
	})
}

func (w *commentWorld) post(ctx context.Context, repo, prURL, body string) error {
	_, w.postHadDeadline = ctx.Deadline()
	w.posts = append(w.posts, body)
	_ = w.gh.comment(ctx, repo, prURL, body)
	apply, err := true, error(nil)
	if w.onPost != nil {
		apply, err = w.onPost(w, len(w.posts), body)
	}
	if apply {
		w.add(w.viewer, body)
	}
	return err
}

func (w *commentWorld) evidence(ctx context.Context, repo string, number int) (github.PREligibilityEvidence, error) {
	w.evidenceReads++
	w.evidenceDeadline, _ = ctx.Deadline()
	if w.evidenceHook != nil {
		if err := w.evidenceHook(ctx); err != nil {
			return github.PREligibilityEvidence{}, err
		}
	}
	return github.PREligibilityEvidence{
		Repo: repo, URL: testPRURL, Number: number, Viewer: w.viewer, State: "OPEN", Draft: true, HeadSHA: w.gh.publishedHead(),
	}, nil
}

func (w *commentWorld) history(ctx context.Context, repo string, number int, head string) (github.PRHistory, error) {
	w.historyReads++
	w.historyDeadline, _ = ctx.Deadline()
	if w.historyHook != nil {
		if err := w.historyHook(ctx); err != nil {
			return github.PRHistory{}, err
		}
	}
	if head != w.gh.publishedHead() {
		return github.PRHistory{}, &github.HeadMismatchError{URL: testPRURL, Published: w.gh.publishedHead(), Local: head}
	}
	return github.PRHistory{
		Repo: repo, URL: testPRURL, Number: number, HeadSHA: head, Viewer: w.viewer.Login,
		Comments: append([]github.PRComment(nil), w.comments...),
	}, nil
}

// newMarkedLoop is a recorded loop whose checkpoint confirms its comments
// against a commentWorld.
func newMarkedLoop(t *testing.T, maxRounds int, rev *fakeReviewer, coder *fakeCoder) (*recordedLoop, *commentWorld) {
	t.Helper()
	return newMarkedLoopOn(t, maxRounds, rev, coder, &fakeGH{})
}

// newMarkedLoopOn is newMarkedLoop on a caller-owned fake GitHub.
func newMarkedLoopOn(t *testing.T, maxRounds int, rev *fakeReviewer, coder *fakeCoder, gh *fakeGH) (*recordedLoop, *commentWorld) {
	t.Helper()
	rl := newRecordedLoop(t, maxRounds, rev, coder, gh)
	w := &commentWorld{gh: gh, viewer: github.PRActor{Login: "factory-bot", Type: "User"}}
	rl.comment = w.post
	rl.checkpoint.reads = commentReads{evidence: w.evidence, history: w.history}
	return rl, w
}

func roundMarker(kind ReviewMarkerKind, round int, headIndex int) ReviewMarker {
	return ReviewMarker{Repo: "o/r", PR: 9, HeadSHA: publishedSHA(headIndex), Round: round, Kind: kind}
}

func markedVisible(t *testing.T, visible string, m ReviewMarker) string {
	t.Helper()
	body, err := MarkReviewBody(visible, m)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func commentEffect(t *testing.T, m ReviewMarker, state store.ReviewEffectState, id string) store.ReviewEffect {
	t.Helper()
	key, err := m.Key()
	if err != nil {
		t.Fatal(err)
	}
	return store.ReviewEffect{Key: key, Kind: store.ReviewEffectComment, State: state, Round: m.Round, HeadSHA: m.HeadSHA, CommentID: id}
}

func wantEffects(t *testing.T, when string, rec store.ReviewRecord, want ...store.ReviewEffect) {
	t.Helper()
	if !rec.Interim {
		t.Errorf("%s: record must stay interim: %+v", when, rec)
	}
	if len(rec.Effects) != len(want) || (len(want) > 0 && !reflect.DeepEqual(rec.Effects, want)) {
		t.Errorf("%s: effects = %+v, want %+v", when, rec.Effects, want)
	}
}

func visibleReview(round, maxRounds, headIndex int, res *runner.ReviewResult) string {
	return formatReviewComment(round, maxRounds, "codex", "m1", publishedSHA(headIndex), res.Verdict, res.Summary, res.Comments)
}

// TestReviewCommentsAreRecordedPendingThenConfirmed follows two rounds that end
// in an escalation: every comment carries its marker after the unchanged
// visible text, its intent is stored before the post, its comment ID after one
// read of the account and one of the history, and a new round starts clean.
func TestReviewCommentsAreRecordedPendingThenConfirmed(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), requestChanges()}}
	rl, w := newMarkedLoop(t, 2, rev, successCoder())
	post := rl.comment
	var atPost []store.ReviewRecord
	rl.comment = func(ctx context.Context, repo, prURL, body string) error {
		atPost = append(atPost, rl.load(t))
		return post(ctx, repo, prURL, body)
	}
	var roundTwo store.ReviewRecord
	rev.onCall = func() {
		if rev.calls == 2 {
			roundTwo = rl.load(t)
		}
	}

	if got := rl.run(context.Background()); got != reviewEscalated {
		t.Fatalf("outcome = %v, want escalated", got)
	}
	m1, m2, m3 := roundMarker(ReviewMarkerReview, 1, 0), roundMarker(ReviewMarkerReview, 2, 1), roundMarker(ReviewMarkerEscalation, 2, 1)
	visible := []string{visibleReview(1, 2, 0, requestChanges()), visibleReview(2, 2, 1, requestChanges()), exhaustedNote}
	var want []string
	for i, m := range []ReviewMarker{m1, m2, m3} {
		want = append(want, markedVisible(t, visible[i], m))
		key, _ := m.Key()
		if got, ok := strings.CutSuffix(w.posts[i], reviewMarkerSuffix(key)); !ok || got != strings.TrimRight(visible[i], "\n") {
			t.Errorf("post %d changed the visible text: %q", i+1, w.posts[i])
		}
	}
	if !reflect.DeepEqual(w.posts, want) {
		t.Fatalf("posts = %q, want %q", w.posts, want)
	}

	if len(atPost) != 3 {
		t.Fatalf("records seen at the posts = %d, want 3", len(atPost))
	}
	wantEffects(t, "before the first post", atPost[0], commentEffect(t, m1, store.ReviewEffectPending, ""))
	wantEffects(t, "before the review comment of round 2", atPost[1], commentEffect(t, m2, store.ReviewEffectPending, ""))
	wantEffects(t, "before the escalation", atPost[2], commentEffect(t, m2, store.ReviewEffectConfirmed, "IC_2"), commentEffect(t, m3, store.ReviewEffectPending, ""))
	wantEffects(t, "start of round 2", roundTwo)
	final := rl.load(t)
	wantEffects(t, "final", final, commentEffect(t, m2, store.ReviewEffectConfirmed, "IC_2"), commentEffect(t, m3, store.ReviewEffectConfirmed, "IC_3"),
		labelEffect(2, publishedSHA(1), store.ReviewEffectConfirmed))
	if final.Round != 2 || final.Phase != store.ReviewPhaseVerdict || final.HeadSHA != publishedSHA(1) {
		t.Errorf("final record = round %d phase %s head %s", final.Round, final.Phase, final.HeadSHA)
	}
	if w.evidenceReads != 3 || w.historyReads != 3 || rl.warnings() != 0 || len(w.gh.labels) != 1 {
		t.Errorf("reads = %d/%d, warnings = %d, labels = %v; want one pair of reads per comment, no warning and one label",
			w.evidenceReads, w.historyReads, rl.warnings(), w.gh.labels)
	}
}

// TestReviewCommentIsConfirmedBeforeReadyAndRecordRetired checks the approval
// path: the confirmation exists when the PR is promoted, and Ready still
// retires the record.
func TestReviewCommentIsConfirmedBeforeReadyAndRecordRetired(t *testing.T) {
	rl, w := newMarkedLoop(t, 3, &fakeReviewer{results: []*runner.ReviewResult{approve()}}, successCoder())
	var atReady store.ReviewRecord
	ready := rl.ready
	rl.ready = func(ctx context.Context, repo, prURL string) error {
		atReady = rl.load(t)
		return ready(ctx, repo, prURL)
	}
	if got := rl.run(context.Background()); got != reviewApproved {
		t.Fatalf("outcome = %v, want approved", got)
	}
	wantEffects(t, "at Ready", atReady, commentEffect(t, roundMarker(ReviewMarkerReview, 1, 0), store.ReviewEffectConfirmed, "IC_1"),
		readyEffect(1, publishedSHA(0), store.ReviewEffectPending))
	rl.assertRetired(t)
	if len(w.posts) != 1 || w.gh.readies != 1 {
		t.Errorf("posts = %d, readies = %d, want one each", len(w.posts), w.gh.readies)
	}
}

// TestReviewCommentThatCannotBeProvenStaysPendingAndStopsRecording covers
// duplicate, spoofed, edited and invisible markers. The review continues as it
// would without records, the comment is posted once, the intent stays pending,
// no later comment is marked or read, and the first failure warns once without
// quoting any comment.
func TestReviewCommentThatCannotBeProvenStaysPendingAndStopsRecording(t *testing.T) {
	bot := github.PRActor{Login: "factory-bot", Type: "Bot"}
	for _, tc := range []struct {
		name   string
		reason string
		onPost func(w *commentWorld, n int, body string) (bool, error)
	}{
		{"copy of another account", reasonAmbiguous, func(w *commentWorld, _ int, body string) (bool, error) {
			w.add(mallory, body)
			return true, nil
		}},
		{"only a copy of another account is visible", reasonAmbiguous, func(w *commentWorld, _ int, body string) (bool, error) {
			w.add(mallory, body)
			return false, nil
		}},
		{"same login but another account type", reasonAmbiguous, func(w *commentWorld, _ int, body string) (bool, error) {
			w.add(bot, body)
			return false, nil
		}},
		{"quoted by another account", reasonAmbiguous, func(w *commentWorld, _ int, body string) (bool, error) {
			w.add(mallory, "> "+strings.ReplaceAll(body, "\n", "\n> "))
			return true, nil
		}},
		{"two copies of the trusted account", reasonAmbiguous, func(w *commentWorld, _ int, body string) (bool, error) {
			w.add(w.viewer, body)
			return true, nil
		}},
		{"edited after posting", reasonAmbiguous, func(w *commentWorld, _ int, body string) (bool, error) {
			w.add(w.viewer, body)
			w.comments[len(w.comments)-1].Edited = true
			return false, nil
		}},
		{"not visible yet", reasonAbsent, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rl, w := newMarkedLoop(t, 1, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}, successCoder())
			w.onPost = tc.onPost
			if tc.name == "not visible yet" {
				w.onPost = func(*commentWorld, int, string) (bool, error) { return false, nil }
			}

			if got := rl.run(context.Background()); got != reviewEscalated {
				t.Fatalf("outcome = %v, want escalated", got)
			}
			m := roundMarker(ReviewMarkerReview, 1, 0)
			if len(w.posts) != 2 || w.posts[0] != markedVisible(t, visibleReview(1, 1, 0, requestChanges()), m) {
				t.Fatalf("posts = %q; want the marked review comment once and then the escalation", w.posts)
			}
			if strings.Contains(w.posts[1], "dumb-factory:review-effect") || !strings.Contains(w.posts[1], "automation stopped") {
				t.Errorf("a comment after the failure must be posted plain: %q", w.posts[1])
			}
			wantEffects(t, "after the failure", rl.load(t), commentEffect(t, m, store.ReviewEffectPending, ""))
			if w.evidenceReads != 1 || w.historyReads != 1 || len(w.gh.labels) != 1 {
				t.Errorf("reads = %d/%d, labels = %v; want one pair of reads and the ordinary label", w.evidenceReads, w.historyReads, w.gh.labels)
			}
			logs := logText(rl.logs)
			if rl.warnings() != 1 || !strings.Contains(logs, tc.reason) {
				t.Errorf("want one warning with reason %q:\n%s", tc.reason, logs)
			}
			for _, leaked := range []string{"mallory", "IC_", "df:v1:", "missing tests", "add a test for X", "dumb-factory:review-effect"} {
				if strings.Contains(logs, leaked) {
					t.Errorf("warning exposes %q:\n%s", leaked, logs)
				}
			}
		})
	}
}

// TestReviewCommentCancellationKeepsIntentAndReadsNothing covers a shutdown
// during the post, right after it and during the read: the review is canceled
// as before, the intent stays pending and no warning reports the shutdown.
func TestReviewCommentCancellationKeepsIntentAndReadsNothing(t *testing.T) {
	for _, tc := range []struct {
		name       string
		setup      func(w *commentWorld, cancel context.CancelFunc)
		wantReads  int
		wantPosted int
	}{
		{"while posting", func(w *commentWorld, cancel context.CancelFunc) {
			w.onPost = func(*commentWorld, int, string) (bool, error) { cancel(); return true, context.Canceled }
		}, 0, 1},
		{"right after posting", func(w *commentWorld, cancel context.CancelFunc) {
			w.onPost = func(*commentWorld, int, string) (bool, error) { cancel(); return true, nil }
		}, 0, 1},
		{"while reading", func(w *commentWorld, cancel context.CancelFunc) {
			w.evidenceHook = func(ctx context.Context) error { cancel(); return ctx.Err() }
		}, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			rl, w := newMarkedLoop(t, 3, &fakeReviewer{results: []*runner.ReviewResult{approve()}}, successCoder())
			tc.setup(w, cancel)

			if got := rl.run(ctx); got != reviewCanceled {
				t.Fatalf("outcome = %v, want canceled", got)
			}
			wantEffects(t, "after the shutdown", rl.load(t), commentEffect(t, roundMarker(ReviewMarkerReview, 1, 0), store.ReviewEffectPending, ""))
			if w.evidenceReads != tc.wantReads || w.historyReads != 0 || len(w.posts) != tc.wantPosted || w.gh.readies != 0 || rl.warnings() != 0 {
				t.Errorf("reads = %d/%d posts = %d readies = %d warnings = %d", w.evidenceReads, w.historyReads, len(w.posts), w.gh.readies, rl.warnings())
			}
		})
	}
}

// TestReviewCommentLostResponseIsNeverRetried checks a write that landed while
// its response was lost and not confirmed by CommentPR: one post, no read, the
// intent stays pending, the review ends as it did before and later comments are
// plain.
func TestReviewCommentLostResponseIsNeverRetried(t *testing.T) {
	rl, w := newMarkedLoop(t, 1, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}, successCoder())
	w.onPost = func(_ *commentWorld, n int, _ string) (bool, error) {
		return n == 1, errors.New("gh pr comment: connection reset")
	}

	if got := rl.run(context.Background()); got != reviewEscalated {
		t.Fatalf("outcome = %v, want escalated", got)
	}
	if !rl.writeFailed || len(w.posts) != 2 || strings.Count(strings.Join(w.posts, "\n"), "Automated review — round 1/1") != 1 {
		t.Errorf("writeFailed = %v, posts = %q; want the review comment once, then the escalation", rl.writeFailed, w.posts)
	}
	wantEffects(t, "after the lost response", rl.load(t), commentEffect(t, roundMarker(ReviewMarkerReview, 1, 0), store.ReviewEffectPending, ""))
	if w.evidenceReads != 0 || w.historyReads != 0 || rl.warnings() != 1 || !strings.Contains(logText(rl.logs), reasonPostFailed) {
		t.Errorf("reads = %d/%d, warnings = %d:\n%s", w.evidenceReads, w.historyReads, rl.warnings(), logText(rl.logs))
	}
}

// TestReviewCommentStorageFailureWarnsOnceAndPostsOnce injects failures at the
// intent, at the confirmation and before any intent.
func TestReviewCommentStorageFailureWarnsOnceAndPostsOnce(t *testing.T) {
	const lockLost = "the repository ownership lock is no longer held"
	t.Run("intent cannot be saved", func(t *testing.T) {
		rl, w := newMarkedLoop(t, 1, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}, successCoder())
		snapshot := rl.snapshot
		released := false
		rl.snapshot = func(ctx context.Context, repo, prURL string) (github.PRSnapshot, error) {
			// The escalation check runs right before its intent is saved.
			if len(w.posts) == 1 && !released {
				released = true
				if err := rl.lock.Release(); err != nil {
					t.Fatal(err)
				}
			}
			return snapshot(ctx, repo, prURL)
		}
		if got := rl.run(context.Background()); got != reviewEscalated {
			t.Fatalf("outcome = %v, want escalated", got)
		}
		if len(w.posts) != 2 || !strings.HasSuffix(w.posts[1], reviewMarkerSuffix(mustKey(t, roundMarker(ReviewMarkerEscalation, 1, 0)))) {
			t.Fatalf("posts = %q; want the escalation posted once with its marker", w.posts)
		}
		if w.evidenceReads != 1 || w.historyReads != 1 || rl.warnings() != 1 || !strings.Contains(logText(rl.logs), lockLost) || len(w.gh.labels) != 1 {
			t.Errorf("reads = %d/%d, warnings = %d, labels = %v:\n%s", w.evidenceReads, w.historyReads, rl.warnings(), w.gh.labels, logText(rl.logs))
		}
	})
	t.Run("confirmation cannot be saved", func(t *testing.T) {
		rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}
		rl, w := newMarkedLoop(t, 3, rev, successCoder())
		w.historyHook = func(context.Context) error { return rl.lock.Release() }

		if got := rl.run(context.Background()); got != reviewApproved {
			t.Fatalf("outcome = %v, want approved: storage must not change the result", got)
		}
		if len(w.posts) != 2 || strings.Contains(w.posts[1], "dumb-factory:review-effect") || w.evidenceReads != 1 || w.historyReads != 1 {
			t.Errorf("posts = %q, reads = %d/%d; want one marked comment, one plain comment and no further read", w.posts, w.evidenceReads, w.historyReads)
		}
		if rl.warnings() != 1 || !strings.Contains(logText(rl.logs), lockLost) || w.gh.readies != 1 {
			t.Errorf("warnings = %d, readies = %d:\n%s", rl.warnings(), w.gh.readies, logText(rl.logs))
		}
	})
	t.Run("verdict cannot be saved", func(t *testing.T) {
		res := requestChanges()
		res.Comments[0].Comment = strings.Repeat("x", store.MaxReviewFindingBytes+1)
		rl, w := newMarkedLoop(t, 1, &fakeReviewer{results: []*runner.ReviewResult{res}}, successCoder())

		if got := rl.run(context.Background()); got != reviewEscalated {
			t.Fatalf("outcome = %v, want escalated", got)
		}
		for _, post := range w.posts {
			if strings.Contains(post, "dumb-factory:review-effect") {
				t.Errorf("a comment was marked without a recorded verdict: %q", post)
			}
		}
		if len(w.posts) != 2 || w.evidenceReads != 0 || w.historyReads != 0 || rl.warnings() != 1 {
			t.Errorf("posts = %d, reads = %d/%d, warnings = %d; want plain comments and no read", len(w.posts), w.evidenceReads, w.historyReads, rl.warnings())
		}
		wantEffects(t, "after the failure", rl.load(t))
	})
}

func mustKey(t *testing.T, m ReviewMarker) string {
	t.Helper()
	key, err := m.Key()
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// TestReviewCommentWithMarkerTextIsPostedPlain checks that reviewer text that
// could forge or embed a marker is never marked or tracked: the comment is
// posted once as before and the checkpoint stops.
func TestReviewCommentWithMarkerTextIsPostedPlain(t *testing.T) {
	res := requestChanges()
	res.Summary = "see <!-- dumb-factory:review-effect df:v1:review:" + strings.Repeat("0", 64) + " -->"
	rl, w := newMarkedLoop(t, 1, &fakeReviewer{results: []*runner.ReviewResult{res}}, successCoder())

	if got := rl.run(context.Background()); got != reviewEscalated {
		t.Fatalf("outcome = %v, want escalated", got)
	}
	if want := visibleReview(1, 1, 0, res); len(w.posts) != 2 || w.posts[0] != want {
		t.Fatalf("posts = %q; want the visible review text unchanged", w.posts)
	}
	wantEffects(t, "after the refusal", rl.load(t))
	if w.evidenceReads != 0 || rl.warnings() != 1 || !strings.Contains(logText(rl.logs), reasonUnmarkable) {
		t.Errorf("reads = %d, warnings = %d:\n%s", w.evidenceReads, rl.warnings(), logText(rl.logs))
	}
}

// TestReviewCommentRepeatedRoundKeepsEffectsAndAddsNewHead checks a conflict
// repair after approval: the same round restarts on the new head, the
// confirmed comment of the old head stays in the record and the new head gets
// its own comment.
func TestReviewCommentRepeatedRoundKeepsEffectsAndAddsNewHead(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{approve(), approve()}}
	rl, w := newMarkedLoop(t, 3, rev, successCoder())
	e := newRepairEnv(publishedSHA(0))
	r := e.repairer(rl.prURL)
	r.push = func(ctx context.Context, repo, workDir, branch, head string, logger *slog.Logger) (string, error) {
		return w.gh.push(ctx, repo, workDir, branch, head, logger)
	}
	checks := 0
	r.check = func(_ context.Context, _, _, head string) (git.MergeCheck, error) {
		checks++
		return git.MergeCheck{BaseSHA: testBaseSHA, HeadSHA: head, Conflict: checks == 2}, nil
	}
	e.draft, r.draft = true, true
	rl.conflicts = r
	var starts []store.ReviewRecord
	rev.onCall = func() { starts = append(starts, rl.load(t)) }
	var atReady store.ReviewRecord
	ready := rl.ready
	rl.ready = func(ctx context.Context, repo, prURL string) error {
		atReady = rl.load(t)
		return ready(ctx, repo, prURL)
	}

	if got := rl.run(context.Background()); got != reviewApproved {
		t.Fatalf("outcome = %v, want approved", got)
	}
	m1, m2 := roundMarker(ReviewMarkerReview, 1, 0), roundMarker(ReviewMarkerReview, 1, 1)
	if len(starts) != 2 {
		t.Fatalf("reviewer ran %d times, want 2", len(starts))
	}
	repair := repairEffect(1, publishedSHA(0), publishedSHA(1), store.ReviewEffectConfirmed)
	wantEffects(t, "second start", starts[1], commentEffect(t, m1, store.ReviewEffectConfirmed, "IC_1"), repair)
	if starts[1].Phase != store.ReviewPhaseReview || starts[1].Verdict != nil || starts[1].HeadSHA != publishedSHA(1) {
		t.Errorf("repeated start = %+v", starts[1])
	}
	wantEffects(t, "at Ready", atReady, commentEffect(t, m1, store.ReviewEffectConfirmed, "IC_1"), repair, commentEffect(t, m2, store.ReviewEffectConfirmed, "IC_2"),
		readyEffect(1, publishedSHA(1), store.ReviewEffectPending))
	if len(w.posts) != 2 || w.evidenceReads != 2 || w.historyReads != 2 || rl.warnings() != 0 {
		t.Errorf("posts = %d, reads = %d/%d, warnings = %d", len(w.posts), w.evidenceReads, w.historyReads, rl.warnings())
	}
	rl.assertRetired(t)
}

// TestReviewCommentQuotaPauseKeepsOneIntent checks that a provider pause inside
// a round neither adds nor repeats a comment effect.
func TestReviewCommentQuotaPauseKeepsOneIntent(t *testing.T) {
	rev := &fakeReviewer{
		results: []*runner.ReviewResult{nil, nil, approve()},
		errs:    []error{reviewQuota(), skipped("codex", nil)},
	}
	rl, w := newMarkedLoop(t, 3, rev, successCoder())
	enablePause(rl.reviewLoop, openDraftAt(publishedSHA(0)))
	var atReady store.ReviewRecord
	ready := rl.ready
	rl.ready = func(ctx context.Context, repo, prURL string) error {
		atReady = rl.load(t)
		return ready(ctx, repo, prURL)
	}
	if got := rl.run(context.Background()); got != reviewApproved {
		t.Fatalf("outcome = %v, want approved", got)
	}
	wantEffects(t, "at Ready", atReady, commentEffect(t, roundMarker(ReviewMarkerReview, 1, 0), store.ReviewEffectConfirmed, "IC_1"),
		readyEffect(1, publishedSHA(0), store.ReviewEffectPending))
	if len(w.posts) != 1 || w.evidenceReads != 1 || w.historyReads != 1 {
		t.Errorf("posts = %d, reads = %d/%d, want one comment and one pair of reads", len(w.posts), w.evidenceReads, w.historyReads)
	}
}

// TestReviewEscalationWithoutVerifiedHeadIsPostedPlain checks escalations for a
// round whose head was never verified: before the first round start and for a
// round the record has not reached. Neither is marked, read or recorded, and
// the earlier confirmation stays untouched.
func TestReviewEscalationWithoutVerifiedHeadIsPostedPlain(t *testing.T) {
	t.Run("before any round start", func(t *testing.T) {
		rl, w := newMarkedLoop(t, 3, &fakeReviewer{results: []*runner.ReviewResult{approve()}}, successCoder())
		w.gh.headFn = func(int) (string, error) { return "", errors.New("dirty checkout") }
		if got := rl.run(context.Background()); got != reviewEscalated {
			t.Fatalf("outcome = %v, want escalated", got)
		}
		if len(w.posts) != 1 || strings.Contains(w.posts[0], "dumb-factory:review-effect") || !strings.Contains(w.posts[0], "automation stopped (round 1/3)") {
			t.Errorf("posts = %q, want the plain escalation", w.posts)
		}
		if _, err := rl.recs.Load(9); !errors.Is(err, store.ErrReviewRecordMissing) || w.evidenceReads != 0 || rl.warnings() != 0 {
			t.Errorf("record error = %v, reads = %d, warnings = %d", err, w.evidenceReads, rl.warnings())
		}
	})
	t.Run("for a round the record has not reached", func(t *testing.T) {
		rl, w := newMarkedLoop(t, 3, &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}, successCoder())
		// Round 1 verifies the head twice and reads the fix commit once; the
		// head of round 2 cannot be read.
		w.gh.headFn = func(call int) (string, error) {
			switch {
			case call >= 3:
				return "", errors.New("dirty checkout")
			case call == 2:
				return publishedSHA(1), nil
			}
			return publishedSHA(0), nil
		}
		w.gh.pushHead = publishedSHA(1)
		if got := rl.run(context.Background()); got != reviewEscalated {
			t.Fatalf("outcome = %v, want escalated", got)
		}
		if len(w.posts) != 2 || strings.Contains(w.posts[1], "dumb-factory:review-effect") || !strings.Contains(w.posts[1], "automation stopped (round 2/3)") {
			t.Fatalf("posts = %q, want the review comment and a plain escalation", w.posts)
		}
		rec := rl.load(t)
		wantEffects(t, "after the escalation", rec, commentEffect(t, roundMarker(ReviewMarkerReview, 1, 0), store.ReviewEffectConfirmed, "IC_1"),
			pushEffect(1, publishedSHA(0), publishedSHA(1), store.ReviewEffectConfirmed))
		// The escalation is written without a record, so the run says so.
		if rec.Round != 1 || w.evidenceReads != 1 || w.historyReads != 1 || rl.warnings() != 1 {
			t.Errorf("round = %d, reads = %d/%d, warnings = %d", rec.Round, w.evidenceReads, w.historyReads, rl.warnings())
		}
		wantCoverage(t, "after the plain escalation", rec, store.ReviewCoverageLapsed)
	})
}

// TestReviewCommentConfirmationRunsUnderOneChildDeadline checks that both
// reads share one deadline derived from the host gh timeout (or the configured
// one), that the post and the parent have none, and that exceeding it stops
// tracking only: the review is not canceled and its result does not change.
func TestReviewCommentConfirmationRunsUnderOneChildDeadline(t *testing.T) {
	for _, tc := range []struct {
		name    string
		timeout time.Duration
		want    time.Duration
	}{
		{"default is the gh timeout", 0, hostcmd.DefaultTimeout},
		{"configured", 7 * time.Minute, 7 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rl, w := newMarkedLoop(t, 3, &fakeReviewer{results: []*runner.ReviewResult{approve()}}, successCoder())
			rl.checkpoint.confirmTimeout = tc.timeout
			before := time.Now()
			if got := rl.run(context.Background()); got != reviewApproved {
				t.Fatalf("outcome = %v, want approved", got)
			}
			after := time.Now()
			if w.postHadDeadline {
				t.Error("the post ran under the confirmation deadline")
			}
			if w.evidenceDeadline.IsZero() || !w.evidenceDeadline.Equal(w.historyDeadline) {
				t.Fatalf("deadlines = %v and %v, want one shared deadline", w.evidenceDeadline, w.historyDeadline)
			}
			if w.evidenceDeadline.Before(before.Add(tc.want)) || w.evidenceDeadline.After(after.Add(tc.want)) {
				t.Errorf("deadline %v is not %v after the read (between %v and %v)", w.evidenceDeadline, tc.want, before, after)
			}
		})
	}

	t.Run("expiry stops tracking only", func(t *testing.T) {
		rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}
		rl, w := newMarkedLoop(t, 3, rev, successCoder())
		rl.checkpoint.confirmTimeout = 5 * time.Millisecond
		w.evidenceHook = func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		if got := rl.run(ctx); got != reviewApproved {
			t.Fatalf("outcome = %v, want approved: the deadline must not cancel the review", got)
		}
		if ctx.Err() != nil || w.gh.readies != 1 || len(w.posts) != 2 {
			t.Errorf("parent error = %v, readies = %d, posts = %d", ctx.Err(), w.gh.readies, len(w.posts))
		}
		if strings.Contains(w.posts[1], "dumb-factory:review-effect") || w.evidenceReads != 1 || w.historyReads != 0 {
			t.Errorf("later comments must be plain and unread: posts = %q, reads = %d/%d", w.posts, w.evidenceReads, w.historyReads)
		}
		if rl.warnings() != 1 || !strings.Contains(logText(rl.logs), reasonTimedOut) {
			t.Errorf("want one timeout warning:\n%s", logText(rl.logs))
		}
	})
}

// TestReviewCheckpointNeverMarksTwiceWithTheSameKey checks the guard against a
// repeated identity: the second comment is plain and recording stops.
func TestReviewCheckpointNeverMarksTwiceWithTheSameKey(t *testing.T) {
	rl, w := newMarkedLoop(t, 3, &fakeReviewer{results: []*runner.ReviewResult{approve()}}, successCoder())
	cp := rl.checkpoint
	cp.roundStarted(1, 3, publishedSHA(0))
	cp.verdictReached(1, 3, publishedSHA(0), "codex", "m1", approve())

	body, pending := cp.commentIntent(ReviewMarkerReview, 1, "first")
	if pending == nil || !strings.HasPrefix(body, "first\n\n<!-- dumb-factory:review-effect df:v1:review:") {
		t.Fatalf("first intent = %q, %v", body, pending)
	}
	if err := w.post(context.Background(), "o/r", testPRURL, body); err != nil {
		t.Fatal(err)
	}
	cp.commentPosted(context.Background(), pending, nil)

	again, second := cp.commentIntent(ReviewMarkerReview, 1, "second")
	if again != "second" || second != nil || !cp.disabled || rl.warnings() != 1 {
		t.Errorf("second intent = %q, %v, disabled = %v, warnings = %d", again, second, cp.disabled, rl.warnings())
	}
	wantEffects(t, "after the repeat", rl.load(t), commentEffect(t, roundMarker(ReviewMarkerReview, 1, 0), store.ReviewEffectConfirmed, "IC_1"))
}

// TestReviewEscalationAfterConflictRepairBeforeNewStartIsPostedPlain follows
// the loop path where a conflict repair invalidates an approval and the same
// round escalates before its new verified start. The recorded head is the old,
// superseded one, so the escalation is posted plain, read and recorded nowhere,
// while the confirmation of the approval comment stays untouched.
func TestReviewEscalationAfterConflictRepairBeforeNewStartIsPostedPlain(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
	rl, w := newMarkedLoop(t, 3, rev, successCoder())
	e := newRepairEnv(publishedSHA(0))
	r := e.repairer(rl.prURL)
	r.push = func(ctx context.Context, repo, workDir, branch, head string, logger *slog.Logger) (string, error) {
		sha, err := w.gh.push(ctx, repo, workDir, branch, head, logger)
		// From here the new head can no longer be verified locally.
		w.gh.headFn = func(int) (string, error) { return "", errors.New("dirty checkout") }
		return sha, err
	}
	checks := 0
	r.check = func(_ context.Context, _, _, head string) (git.MergeCheck, error) {
		checks++
		return git.MergeCheck{BaseSHA: testBaseSHA, HeadSHA: head, Conflict: checks == 2}, nil
	}
	e.draft, r.draft = true, true
	rl.conflicts = r

	if got := rl.run(context.Background()); got != reviewEscalated {
		t.Fatalf("outcome = %v, want escalated", got)
	}
	if rev.calls != 1 || len(w.posts) != 2 {
		t.Fatalf("reviewer calls = %d, posts = %q; want the approval comment and one escalation", rev.calls, w.posts)
	}
	if strings.Contains(w.posts[1], "dumb-factory:review-effect") || !strings.Contains(w.posts[1], "automation stopped (round 1/3)") {
		t.Errorf("the escalation must be posted plain: %q", w.posts[1])
	}
	rec := rl.load(t)
	wantEffects(t, "after the escalation", rec, commentEffect(t, roundMarker(ReviewMarkerReview, 1, 0), store.ReviewEffectConfirmed, "IC_1"),
		repairEffect(1, publishedSHA(0), publishedSHA(1), store.ReviewEffectConfirmed))
	if rec.HeadSHA != publishedSHA(0) || w.evidenceReads != 1 || w.historyReads != 1 || rl.warnings() != 1 || w.gh.readies != 0 {
		t.Errorf("head = %s, reads = %d/%d, warnings = %d, readies = %d; want the old record, one pair of reads and no promotion",
			rec.HeadSHA, w.evidenceReads, w.historyReads, rl.warnings(), w.gh.readies)
	}
	wantCoverage(t, "after the plain escalation", rec, store.ReviewCoverageLapsed)
}

// TestReviewEscalationAfterRepairFailureInSameGateIsPostedPlain covers the path
// where one conflict gate pushes a repair (sha1) and then fails in the same
// call, so the loop escalates before it ever repeats the round: the approval of
// sha0 was confirmed, the factory head is now sha1 and the escalation must be
// posted plain, without a read, leaving the original confirmation untouched.
func TestReviewEscalationAfterRepairFailureInSameGateIsPostedPlain(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
	rl, w := newMarkedLoop(t, 3, rev, successCoder())
	e := newRepairEnv(publishedSHA(0))
	r := e.repairer(rl.prURL)
	r.maxRepairs = 1
	r.push = func(ctx context.Context, repo, workDir, branch, head string, logger *slog.Logger) (string, error) {
		sha, err := w.gh.push(ctx, repo, workDir, branch, head, logger)
		e.remoteHead = sha
		return sha, err
	}
	checks := 0
	r.check = func(_ context.Context, _, _, head string) (git.MergeCheck, error) {
		checks++
		// Clean before the review; conflicting after approval and again after the repair.
		return git.MergeCheck{BaseSHA: testBaseSHA, HeadSHA: head, Conflict: checks >= 2}, nil
	}
	e.draft, r.draft = true, true
	rl.conflicts = r

	if got := rl.run(context.Background()); got != reviewEscalated {
		t.Fatalf("outcome = %v, want escalated", got)
	}
	if r.expectedHead != publishedSHA(1) || len(w.gh.pushes) != 1 {
		t.Fatalf("factory head = %s, pushes = %v; the repair must have pushed sha1", r.expectedHead, w.gh.pushes)
	}
	if rev.calls != 1 || len(w.posts) != 2 {
		t.Fatalf("reviewer calls = %d, posts = %q; want the approval comment and one escalation", rev.calls, w.posts)
	}
	if strings.Contains(w.posts[1], "dumb-factory:review-effect") || !strings.Contains(w.posts[1], "automation stopped (round 1/3)") {
		t.Errorf("the escalation must be posted plain: %q", w.posts[1])
	}
	rec := rl.load(t)
	wantEffects(t, "after the escalation", rec, commentEffect(t, roundMarker(ReviewMarkerReview, 1, 0), store.ReviewEffectConfirmed, "IC_1"),
		repairEffect(1, publishedSHA(0), publishedSHA(1), store.ReviewEffectConfirmed))
	if rec.HeadSHA != publishedSHA(0) || w.evidenceReads != 1 || w.historyReads != 1 || rl.warnings() != 1 || w.gh.readies != 0 {
		t.Errorf("head = %s, reads = %d/%d, warnings = %d, readies = %d", rec.HeadSHA, w.evidenceReads, w.historyReads, rl.warnings(), w.gh.readies)
	}
	wantCoverage(t, "after the plain escalation", rec, store.ReviewCoverageLapsed)
}
