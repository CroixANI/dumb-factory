package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

type resumeReviewFixture struct {
	*authEnv
	body  string
	posts atomic.Int32
	post  func(context.Context, string) error
}

func newResumeReviewFixture(t *testing.T, res *runner.ReviewResult) *resumeReviewFixture {
	t.Helper()
	root := t.TempDir()
	rl, w := newMarkedLoopAt(t, root, 3, &fakeReviewer{results: []*runner.ReviewResult{res}}, successCoder(), &fakeGH{})
	ctx, cancel := newTriggerCtx(commentIntentSaved(rl), nil)
	defer cancel()
	if got := rl.run(ctx); got != reviewCanceled || len(w.posts) != 0 {
		t.Fatalf("ordinary writer outcome = %v, posts = %d", got, len(w.posts))
	}
	in := loopResume(t, rl, w, "")
	f := &resumeReviewFixture{
		authEnv: &authEnv{t: t, gh: newAuthGH(t, in), cfg: authConfig(2), lock: rl.lock, recs: rl.recs},
		body:    markedVisible(t, visibleReview(1, 3, 0, res), roundMarker(ReviewMarkerReview, 1, 0)),
	}
	// The current reviewer settings differ from those in the stored verdict.
	f.cfg.Reviewer.Model = "replacement-model"
	f.post = func(_ context.Context, body string) error { f.land(body); return nil }
	f.reopen(t)
	return f
}

func (f *resumeReviewFixture) reopen(t *testing.T) {
	t.Helper()
	reopenLegacyRecords(t, f.authEnv)
	client := github.NewClient(func(ctx context.Context, args ...string) (string, error) {
		if !slices.Equal(args[:min(2, len(args))], []string{"pr", "comment"}) {
			return f.gh.run(ctx, args...)
		}
		f.posts.Add(1)
		if !slices.Equal(args, []string{"pr", "comment", testPRURL, "--repo", "o/r", "--body", f.body}) {
			f.t.Errorf("unexpected comment command: %v", args)
		}
		return "", f.post(ctx, args[len(args)-1])
	})
	var err error
	f.auth, err = NewResumeEvidenceAuthorizer(f.cfg, client, f.recs, ResumeTarget{Repo: "o/r", PR: 9, Head: publishedSHA(0)})
	if err != nil {
		t.Fatal(err)
	}
}

func (f *resumeReviewFixture) land(body string) {
	f.gh.set(func(g *authGH) {
		g.comments = append(g.comments, legacyComment(len(g.comments)+1, g.viewer, body))
	})
}

func (f *resumeReviewFixture) authorize(t *testing.T, want ResumeAction) ResumeAuthorization {
	t.Helper()
	az, err := f.auth.Authorize(context.Background())
	if err != nil || az.Decision.Action != want {
		t.Fatalf("authorize = %+v, %v, want %s", az.Decision, err, want)
	}
	return az
}

func (f *resumeReviewFixture) record(t *testing.T, state store.ReviewEffectState, id string) store.ReviewRecord {
	t.Helper()
	rec, err := f.recs.Load(9)
	if err != nil {
		t.Fatal(err)
	}
	wantEffects(t, string(state), rec, commentEffect(t, roundMarker(ReviewMarkerReview, 1, 0), state, id))
	return rec
}

func TestResumeReviewCommentPublishesStoredVerdict(t *testing.T) {
	for _, tc := range []struct {
		result *runner.ReviewResult
		want   ResumeAction
		reply  error
	}{
		{requestChanges(), ResumeActionFix, errors.New("lost response")},
		{approve(), ResumeActionPromote, nil},
	} {
		t.Run(tc.result.Verdict, func(t *testing.T) {
			f := newResumeReviewFixture(t, tc.result)
			az := f.authorize(t, ResumeActionPublishReview)
			f.post = func(_ context.Context, body string) error {
				// The actual file is already pending when gh receives the post.
				path := filepath.Join(filepath.Dir(f.lock.Path()), store.ReviewRecordsDirName, "pr-9.json")
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var pending store.ReviewRecord
				if err := json.Unmarshal(data, &pending); err != nil {
					t.Fatal(err)
				}
				wantEffects(t, "at gh dispatch", pending, commentEffect(t, roundMarker(ReviewMarkerReview, 1, 0), store.ReviewEffectPending, ""))
				if pending.Revision != az.Record.Revision+1 {
					t.Errorf("dispatch revision = %d, want %d", pending.Revision, az.Record.Revision+1)
				}
				f.land(body)
				return tc.reply
			}
			ctx := context.Background()
			next, err := f.auth.PublishReview(ctx, az)
			if err != nil || next.Decision.Action != tc.want || next.Decision.reviewCommentID != "IC_1" ||
				next.Decision.MaxRounds != 2 || next.Decision.RecordedMax != 3 || next.Decision.Model != "m1" {
				t.Fatalf("next = %+v, %v", next.Decision, err)
			}
			rec := f.record(t, store.ReviewEffectConfirmed, "IC_1")
			if !reflect.DeepEqual(rec, next.Record) || rec.Revision != az.Record.Revision+2 || !reflect.DeepEqual(rec.Verdict, az.Record.Verdict) {
				t.Fatalf("unexpected durable confirmation: %+v", rec)
			}
			for _, stale := range []ResumeAuthorization{az, next} {
				if got, err := f.auth.PublishReview(ctx, stale); err == nil || got.Decision.Action != "" {
					t.Fatalf("duplicate = %+v, %v", got.Decision, err)
				}
			}
			if f.posts.Load() != 1 {
				t.Fatalf("post count = %d", f.posts.Load())
			}
		})
	}
}

func TestResumeReviewCommentRestartAfterUncertainCall(t *testing.T) {
	for _, res := range []*runner.ReviewResult{requestChanges(), approve()} {
		t.Run(res.Verdict, func(t *testing.T) {
			f := newResumeReviewFixture(t, res)
			az := f.authorize(t, ResumeActionPublishReview)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			f.post = func(context.Context, string) error { cancel(); return errors.New("connection lost") }
			next, err := f.auth.PublishReview(ctx, az)
			if !errors.Is(err, context.Canceled) || next.Decision.Action != "" {
				t.Fatalf("canceled dispatch = %+v, %v", next.Decision, err)
			}
			f.record(t, store.ReviewEffectPending, "")
			f.reopen(t)
			_, err = f.auth.Authorize(context.Background())
			wantAuthRefusal(t, err, ResumeRefusedUnsettled)
			f.land(f.body) // The original post becomes visible after the restart.
			want := ResumeActionFix
			if res.Verdict == runner.VerdictApprove {
				want = ResumeActionPromote
			}
			readback := f.authorize(t, want)
			next, err = f.auth.PublishReview(context.Background(), readback)
			if err != nil || next.Decision.Action != want || f.posts.Load() != 1 {
				t.Fatalf("restart = %+v, %v, posts = %d", next.Decision, err, f.posts.Load())
			}
			f.record(t, store.ReviewEffectConfirmed, "IC_1")
		})
	}
}

func TestResumeReviewCommentRefusesStaleDispatch(t *testing.T) {
	for name, change := range map[string]func(*authGH){
		"head":     func(g *authGH) { g.head = decF },
		"hold":     func(g *authGH) { g.labels = append(g.labels, needsHumanReviewLabel) },
		"identity": func(g *authGH) { g.viewer, g.author = mallory, mallory },
		"claim":    func(g *authGH) { g.contenders = []int{99} },
		"superseded": func(g *authGH) {
			g.comments = []github.PRComment{legacyComment(1, g.viewer, visibleReview(1, 3, 1, approve()))}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newResumeReviewFixture(t, approve())
			az := f.authorize(t, ResumeActionPublishReview)
			f.gh.hook = func(kind string, n int) {
				if kind == "history" && n == 2 {
					f.gh.set(change)
				}
			}
			next, err := f.auth.PublishReview(context.Background(), az)
			var refusal *ResumeRefusal
			if !errors.As(err, &refusal) || next.Decision.Action != "" || f.posts.Load() != 0 {
				t.Fatalf("stale dispatch = %+v, %v, posts = %d", next.Decision, err, f.posts.Load())
			}
			if rec := f.record(t, store.ReviewEffectAbsent, ""); rec.Revision != az.Record.Revision {
				t.Fatalf("dispatch changed a refused record: %+v", rec)
			}
		})
	}
}

func TestResumeReviewCommentRequiresPositiveReadback(t *testing.T) {
	for name, change := range map[string]func(*authGH){
		"missing":   func(g *authGH) { g.comments = nil },
		"duplicate": func(g *authGH) { g.comments = append(g.comments, legacyComment(2, g.viewer, g.comments[0].Body)) },
		"edited": func(g *authGH) {
			g.comments[0].Edited = true
			g.comments[0].LastEditedAt = g.comments[0].CreatedAt.Add(time.Second)
		},
		"other author":   func(g *authGH) { g.comments[0].Author = mallory },
		"different body": func(g *authGH) { g.comments[0].Body = "extra text\n" + g.comments[0].Body },
		"new hold":       func(g *authGH) { g.labels = append(g.labels, needsHumanReviewLabel) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newResumeReviewFixture(t, requestChanges())
			az := f.authorize(t, ResumeActionPublishReview)
			f.post = func(_ context.Context, body string) error { f.land(body); f.gh.set(change); return nil }
			for i := 0; i < 2; i++ {
				next, err := f.auth.PublishReview(context.Background(), az)
				if err == nil || next.Decision.Action != "" || (i == 0 && !errors.Is(err, ErrResumeReviewCommentUnconfirmed)) {
					t.Fatalf("unproven post = %+v, %v", next.Decision, err)
				}
			}
			f.record(t, store.ReviewEffectPending, "")
			if f.posts.Load() != 1 {
				t.Fatalf("post count = %d", f.posts.Load())
			}
		})
	}
}

func TestResumeReviewCommentConcurrentCalls(t *testing.T) {
	f := newResumeReviewFixture(t, approve())
	az := f.authorize(t, ResumeActionPublishReview)
	start := make(chan struct{})
	done := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			_, err := f.auth.PublishReview(context.Background(), az)
			done <- err
		}()
	}
	close(start)
	var successes, stale int
	for i := 0; i < 2; i++ {
		err := <-done
		switch {
		case err == nil:
			successes++
		case errors.Is(err, store.ErrReviewRecordStale):
			stale++
		default:
			t.Errorf("unexpected concurrent outcome: %v", err)
		}
	}
	if successes != 1 || stale != 1 || f.posts.Load() != 1 {
		t.Fatalf("successes = %d, stale = %d, posts = %d", successes, stale, f.posts.Load())
	}
	f.record(t, store.ReviewEffectConfirmed, "IC_1")
}

func TestResumeReviewCommentRejectsChangedRecordOrOwner(t *testing.T) {
	t.Run("changed verdict", func(t *testing.T) {
		f := newResumeReviewFixture(t, approve())
		az := f.authorize(t, ResumeActionPublishReview)
		rec := f.record(t, store.ReviewEffectAbsent, "")
		rec.Verdict.Summary = "a different verdict"
		if _, err := f.recs.Save(rec); err != nil {
			t.Fatal(err)
		}
		if next, err := f.auth.PublishReview(context.Background(), az); !errors.Is(err, store.ErrReviewRecordStale) || next.Decision.Action != "" || f.posts.Load() != 0 {
			t.Fatalf("changed record = %+v, %v, posts = %d", next.Decision, err, f.posts.Load())
		}
	})
	t.Run("released ownership", func(t *testing.T) {
		f := newResumeReviewFixture(t, approve())
		az := f.authorize(t, ResumeActionPublishReview)
		old := f.auth
		f.reopen(t)
		if next, err := old.PublishReview(context.Background(), az); !errors.Is(err, store.ErrRepoNotOwned) || next.Decision.Action != "" || f.posts.Load() != 0 {
			t.Fatalf("old owner = %+v, %v, posts = %d", next.Decision, err, f.posts.Load())
		}
		f.record(t, store.ReviewEffectAbsent, "")
	})
}

func TestResumeReviewCommentAuthorizesAgainAfterConfirmation(t *testing.T) {
	f := newResumeReviewFixture(t, approve())
	az := f.authorize(t, ResumeActionPublishReview)
	f.gh.hook = func(kind string, n int) {
		if kind == "history" && n == 4 {
			f.record(t, store.ReviewEffectConfirmed, "IC_1")
			f.gh.set(func(g *authGH) { g.comments[0].ID = "IC_2" })
		}
	}
	next, err := f.auth.PublishReview(context.Background(), az)
	wantAuthRefusal(t, err, ResumeRefusedUnsettled)
	if next.Decision.Action != "" || f.posts.Load() != 1 {
		t.Fatalf("changed comment ID = %+v, posts = %d", next.Decision, f.posts.Load())
	}
}

func TestResumeReviewCommentSaveFailures(t *testing.T) {
	for _, tc := range []struct {
		name  string
		read  int
		posts int32
		state store.ReviewEffectState
	}{
		{"pending", 2, 0, store.ReviewEffectAbsent},
		{"confirmation", 3, 1, store.ReviewEffectPending},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newResumeReviewFixture(t, approve())
			az := f.authorize(t, ResumeActionPublishReview)
			dir := filepath.Join(filepath.Dir(f.lock.Path()), store.ReviewRecordsDirName)
			f.gh.hook = func(kind string, n int) {
				if kind == "closing" && n == tc.read {
					if err := os.Rename(dir, dir+"-moved"); err != nil {
						t.Fatal(err)
					}
				}
			}
			next, err := f.auth.PublishReview(context.Background(), az)
			if !errors.Is(err, store.ErrReviewRecordUnsafe) || next.Decision.Action != "" || f.posts.Load() != tc.posts {
				t.Fatalf("save failure = %+v, %v, posts = %d", next.Decision, err, f.posts.Load())
			}
			if err := os.Rename(dir+"-moved", dir); err != nil {
				t.Fatal(err)
			}
			f.record(t, tc.state, "")
		})
	}
}

func TestResumeReviewCommentRefusesMissingIntentAndLegacy(t *testing.T) {
	for name, in := range map[string]ResumeInput{
		"legacy": legacyResume(handoff116()),
		"verdict without intent": func() ResumeInput {
			in := atVerdict(t)
			in.Record.Effects = nil
			return in
		}(),
	} {
		t.Run(name, func(t *testing.T) {
			e := newAuthEnv(t, in)
			ctx := context.Background()
			az, err := e.auth.Authorize(ctx)
			if err != nil || az.Decision.Action != ResumeActionFix {
				t.Fatalf("authorize = %+v, %v", az.Decision, err)
			}
			if next, err := e.auth.PublishReview(ctx, az); !errors.Is(err, ErrResumeRecordUnsupported) || next.Decision.Action != "" {
				t.Fatalf("unsupported path = %+v, %v", next.Decision, err)
			}
		})
	}
}
