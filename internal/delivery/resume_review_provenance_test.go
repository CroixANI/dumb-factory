package delivery

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

func landResumedDeveloperFix(t *testing.T, k *ckEnv) {
	t.Helper()
	k.f.coderDoes(func(n int, _, dir string) (*runner.CoderResult, error) {
		commitFix(t, dir, fmt.Sprintf("fix-%d.txt", n))
		return fixSuccess()
	})
	ctx := context.Background()
	res := k.f.run(ctx)
	wantOutcome(t, res, ResumeStepDone, "")
	a, az := resumePushAuthorization(t, k.e, handoffPR, k.f.head)
	useResumePushTransport(t, k.f)
	push := ResumeFixPush{Worktrees: k.f.wm, Git: func(ctx context.Context, dir string, args ...string) (string, error) {
		out, err := hostcmd.Git(ctx, dir, args...)
		if err == nil && isFixturePush(args) {
			k.e.gh.set(func(g *authGH) { g.head = res.FixSHA })
		}
		return out, err
	}}
	next, err := push.Run(ctx, a, az)
	if err != nil || next.Decision.Action != ResumeActionReview || len(next.Decision.resumeFixes) != next.Decision.Round-1 ||
		k.f.remoteHead() != res.FixSHA {
		t.Fatalf("landed fix = %+v, %v", next.Decision, err)
	}
	gitFixture(t, k.f.clone, "remote", "set-url", "origin", k.f.remote)
	k.f.head = res.FixSHA
	k.authorize()
}

func finishResumeReview(t *testing.T, k *ckEnv, verdict *runner.ReviewResult) *resumeReviewFixture {
	t.Helper()
	k.f.reviewer.results = append(k.f.reviewer.results[:k.f.reviewer.calls], verdict)
	v := k.f.run(context.Background())
	wantOutcome(t, v, ResumeStepDone, "")
	rec := k.record()
	m := ReviewMarker{Repo: rec.Repository, PR: rec.PR, HeadSHA: rec.HeadSHA, Round: rec.Round, Kind: ReviewMarkerReview}
	wantEffects(t, "verdict and absence", rec, commentEffect(t, m, store.ReviewEffectAbsent, ""))
	body, err := recordedReviewBody(rec, m)
	if err != nil {
		t.Fatal(err)
	}
	f := &resumeReviewFixture{authEnv: k.e, target: ResumeTarget{Repo: rec.Repository, PR: rec.PR, Head: rec.HeadSHA}, body: body}
	f.post = func(_ context.Context, body string) error { f.land(body); return nil }
	f.reopen(t)
	return f
}

func TestResumeReviewAfterPreservedFixPublishesAcrossRestarts(t *testing.T) {
	for _, v := range []*runner.ReviewResult{approve(), requestChanges()} {
		t.Run(v.Verdict, func(t *testing.T) {
			ctx := context.Background()
			k := newCkEnv(t, fixRow, 3)
			landResumedDeveloperFix(t, k)
			source := k.record()
			if err := k.cp.StepStarted(ctx, k.az.Decision); err != nil {
				t.Fatal(err)
			}
			start := k.record()
			if start.Phase != store.ReviewPhaseReview || start.Verdict != nil || len(start.Effects) != 0 ||
				len(start.ResumeFixes) != 1 || start.ResumeFixes[0].Review != source.Effects[0] ||
				start.ResumeFixes[0].Push != source.Effects[1] {
				t.Fatalf("started review = %+v", start)
			}
			reopenLegacyRecords(t, k.e)
			k.authorize()
			if !slices.Equal(k.az.Decision.resumeFixes, start.ResumeFixes) {
				t.Fatalf("restart lost proof: %+v", k.az.Decision)
			}
			f := finishResumeReview(t, k, v)
			az := f.authorize(t, ResumeActionPublishReview)
			f.post = func(_ context.Context, body string) error {
				f.land(body)
				f.gh.set(func(g *authGH) { g.comments[1].CreatedAt = g.comments[0].CreatedAt })
				return errors.New("lost response")
			}
			want := ResumeActionPromote
			if v.Verdict == runner.VerdictRequestChanges {
				want = ResumeActionFix
			}
			next, err := f.auth.PublishReview(ctx, az)
			if err != nil || next.Decision.Action != want || next.Decision.reviewCommentID != "IC_2" ||
				next.Record.Effects[0].State != store.ReviewEffectConfirmed || next.Record.Effects[0].CommentID != "IC_2" ||
				!slices.Equal(next.Record.ResumeFixes, start.ResumeFixes) || f.posts.Load() != 1 {
				t.Fatalf("publish = %+v, %v, %d posts", next, err, f.posts.Load())
			}
			if _, err := f.auth.PublishReview(ctx, az); err == nil {
				t.Fatal("duplicate publication succeeded")
			}
			if want == ResumeActionFix {
				// A later Developer and its review keep the entire proven chain.
				k.authorize()
				landResumedDeveloperFix(t, k)
				last := finishResumeReview(t, k, approve())
				next, err := last.auth.PublishReview(ctx, last.authorize(t, ResumeActionPublishReview))
				if err != nil || next.Decision.Action != ResumeActionPromote || next.Decision.reviewCommentID != "IC_3" ||
					len(next.Record.ResumeFixes) != 2 || last.posts.Load() != 1 {
					t.Fatalf("third round = %+v, %v", next, err)
				}
			}
		})
	}
}

func TestResumeReviewAfterPreservedFixRechecksBeforeSaving(t *testing.T) {
	ctx := context.Background()
	k := newCkEnv(t, fixRow, 3)
	landResumedDeveloperFix(t, k)
	old := k.e.gh.comments[0]
	replace := func(g *authGH) { g.comments[0].ID = "IC_replacement" }
	k.e.gh.set(replace)
	if err := k.cp.StepStarted(ctx, k.az.Decision); err == nil || k.record().Phase != store.ReviewPhasePush {
		t.Fatalf("changed predecessor at start: %v", err)
	}
	k.e.gh.set(func(g *authGH) { g.comments[0] = old })
	k.authorize()
	k.f.reviewer.results = []*runner.ReviewResult{approve()}
	k.f.reviewer.onCall = func() {
		resultRead := k.e.gh.count("history") + 2
		k.e.gh.hook = func(kind string, n int) {
			if kind == "history" && n == resultRead {
				k.e.gh.set(replace)
			}
		}
	}
	res := k.f.run(ctx)
	wantOutcome(t, res, ResumeStepFailed, ResumeStepCheckpoint)
	if rec := k.record(); rec.Phase != store.ReviewPhaseReview || rec.Verdict != nil || len(rec.Effects) != 0 {
		t.Fatalf("saved a verdict after losing the preceding review: %+v", rec)
	}
}

func TestResumeReviewAfterOrdinaryPushSavesEvidenceOnly(t *testing.T) {
	k := newCkEnv(t, func(t *testing.T, landed string) ResumeInput {
		in := atPush(t)
		in.Record.FixSHA = landed
		in.Record.Effects[1] = pushEffect(1, in.Record.HeadSHA, landed, store.ReviewEffectConfirmed)
		moveHead(&in, landed)
		return retarget(in)
	}, 3)
	k.f.reviewer.results = []*runner.ReviewResult{approve()}
	wantOutcome(t, k.f.run(context.Background()), ResumeStepDone, "")
	if rec := k.record(); rec.Phase != store.ReviewPhaseVerdict || len(rec.Effects) != 0 || len(rec.ResumeFixes) != 0 {
		t.Fatalf("ordinary push conferred resume publication provenance: %+v", rec)
	}
	_, err := k.tryDecide()
	wantAuthRefusal(t, err, ResumeRefusedUnsettled)
}

func TestResumePushConfirmsWithHistoryThatCannotStartPublicationProof(t *testing.T) {
	for _, tc := range []struct {
		name       string
		round      int
		interrupt  bool
		addHistory func(*testing.T, *ResumeInput)
	}{
		{"inherited second round", 2, false, func(t *testing.T, in *ResumeInput) {
			earlier := atFix(t).History.Comments[0]
			current := in.History.Comments[0]
			current.ID, current.CreatedAt = "IC_2", earlier.CreatedAt.Add(time.Second)
			in.History.Comments = []github.PRComment{earlier, current}
			in.Record.Effects[0].CommentID = current.ID
		}},
		{"unrelated edited comment", 1, true, func(_ *testing.T, in *ResumeInput) {
			note := legacyComment(2, in.Candidate.Evidence.Viewer, "Status update")
			note.Edited, note.LastEditedAt = true, note.CreatedAt.Add(time.Second)
			in.History.Comments = append(in.History.Comments, note)
		}},
		{"quoted heading without SHA", 1, false, func(_ *testing.T, in *ResumeInput) {
			in.History.Comments = append(in.History.Comments, legacyComment(2, mallory, "> ## Automated review"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := newCkEnv(t, func(t *testing.T, head string) ResumeInput {
				in := retarget(decisionInputAt(t, store.ReviewPhaseFix, store.ReviewVerdictRequestChanges, tc.round, head))
				tc.addHistory(t, &in)
				return in
			}, 3)
			ctx := context.Background()
			commitFixOnce(t, k.f)
			res := k.f.run(ctx)
			wantOutcome(t, res, ResumeStepDone, "")
			a, az := resumePushAuthorization(t, k.e, handoffPR, k.f.head)
			useResumePushTransport(t, k.f)
			dispatchCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			pushes := 0
			push := ResumeFixPush{Worktrees: k.f.wm, Git: func(ctx context.Context, dir string, args ...string) (string, error) {
				out, err := hostcmd.Git(ctx, dir, args...)
				if isFixturePush(args) {
					pushes++
					if err == nil {
						k.e.gh.set(func(g *authGH) { g.head = res.FixSHA })
						if tc.interrupt {
							cancel()
						}
					}
				}
				return out, err
			}}
			next, err := push.Run(dispatchCtx, a, az)
			if tc.interrupt {
				if !errors.Is(err, ErrResumeFixPushUnconfirmed) || k.record().Effects[1].State != store.ReviewEffectPending {
					t.Fatalf("interrupted push = %+v, %v", next, err)
				}
			} else if err != nil || next.Record.Effects[1].State != store.ReviewEffectConfirmed {
				t.Fatalf("confirmed push = %+v, %v", next, err)
			}
			reopenLegacyRecords(t, k.e)
			a, landed := resumePushAuthorization(t, k.e, handoffPR, res.FixSHA)
			next, err = push.Run(ctx, a, landed)
			if err != nil || next.Decision.Action != ResumeActionReview || len(next.Decision.resumeFixes) != 0 ||
				next.Record.Effects[1].State != store.ReviewEffectConfirmed || k.f.remoteHead() != res.FixSHA || pushes != 1 {
				t.Fatalf("restart = %+v, %v, pushes = %d", next, err, pushes)
			}
			gitFixture(t, k.f.clone, "remote", "set-url", "origin", k.f.remote)
			k.f.head = res.FixSHA
			if tc.round == 2 {
				// An inherited later round still lacks provenance even if the
				// older review stops appearing in GitHub reads.
				k.e.gh.set(func(g *authGH) { g.comments = g.comments[1:] })
			}
			k.authorize()
			k.f.reviewer.results = []*runner.ReviewResult{approve()}
			wantOutcome(t, k.f.run(ctx), ResumeStepDone, "")
			if rec := k.record(); rec.Round != tc.round+1 || rec.Phase != store.ReviewPhaseVerdict ||
				len(rec.Effects) != 0 || len(rec.ResumeFixes) != 0 {
				t.Fatalf("review saved more than evidence: %+v", rec)
			}
			_, err = k.tryDecide()
			wantAuthRefusal(t, err, ResumeRefusedUnsettled)
		})
	}
}

func TestResumeReviewAfterPreservedFixRejectsChangedPublicationEvidence(t *testing.T) {
	requireFullSuite(t)
	for _, tc := range []struct {
		name   string
		change func(*authGH, *ckEnv)
	}{
		{"deleted predecessor", func(g *authGH, _ *ckEnv) { g.comments = nil }},
		{"edited predecessor", func(g *authGH, _ *ckEnv) {
			g.comments[0].Edited = true
			g.comments[0].LastEditedAt = g.comments[0].CreatedAt.Add(time.Second)
		}},
		{"changed body", func(g *authGH, _ *ckEnv) { g.comments[0].Body = "replacement\n" + g.comments[0].Body }},
		{"duplicated predecessor", func(g *authGH, _ *ckEnv) {
			g.comments = append(g.comments, legacyComment(2, mallory, g.comments[0].Body))
		}},
		{"ABA with an earlier-dated review of a different head", func(g *authGH, _ *ckEnv) {
			m := ReviewMarker{Repo: "o/r", PR: handoffPR, HeadSHA: handoffHead, Round: 1, Kind: ReviewMarkerReview}
			body := markedVisible(g.t, legacyReviewTitle+"1/3", m)
			c := legacyComment(2, g.viewer, body)
			c.CreatedAt = g.comments[0].CreatedAt.Add(-time.Second)
			g.comments = append([]github.PRComment{c}, g.comments...)
		}},
		{"changed ownership", func(g *authGH, _ *ckEnv) {
			g.viewer, g.author, g.comments[0].Author = mallory, mallory, mallory
		}},
		{"competing claim", func(g *authGH, _ *ckEnv) { g.contenders = []int{120} }},
		{"hold", func(g *authGH, _ *ckEnv) { g.labels = []string{needsHumanReviewLabel} }},
		{"moved head", func(g *authGH, _ *ckEnv) { g.head = handoffHead }},
		{"reduced budget", func(_ *authGH, k *ckEnv) { k.e.cfg.Reviewer.MaxRounds = 1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			k := newCkEnv(t, fixRow, 3)
			landResumedDeveloperFix(t, k)
			f := finishResumeReview(t, k, approve())
			az := f.authorize(t, ResumeActionPublishReview)
			f.gh.set(func(g *authGH) { tc.change(g, k) })
			if next, err := f.auth.PublishReview(ctx, az); err == nil || next.Decision.Action != "" {
				t.Fatalf("dispatch with changed evidence = %+v, %v", next, err)
			}
			if rec := k.record(); !reflect.DeepEqual(rec, az.Record) || f.posts.Load() != 0 {
				t.Fatalf("changed checkpoint or sent comment: %+v, posts = %d", rec, f.posts.Load())
			}
		})
	}
}

func TestResumeReviewAfterPreservedFixRechecksPendingReadback(t *testing.T) {
	ctx := context.Background()
	k := newCkEnv(t, fixRow, 3)
	landResumedDeveloperFix(t, k)
	f := finishResumeReview(t, k, approve())
	az := f.authorize(t, ResumeActionPublishReview)
	startBudget := k.e.cfg.Reviewer.MaxRounds
	f.post = func(_ context.Context, body string) error {
		f.land(body)
		k.e.cfg.Reviewer.MaxRounds = 2 // Still enough to approve, but not the dispatched budget.
		return errors.New("lost response")
	}
	if next, err := f.auth.PublishReview(ctx, az); !errors.Is(err, ErrResumeRecordChanged) || next.Decision.Action != "" {
		t.Fatalf("unknown result = %+v, %v", next, err)
	}
	post := f.gh.comments[1]
	f.gh.set(func(g *authGH) { g.comments = g.comments[:1] })
	k.e.cfg.Reviewer.MaxRounds = startBudget
	f.reopen(t)
	if _, err := f.auth.Authorize(ctx); err == nil {
		t.Fatal("missing pending comment was treated as absent")
	}
	f.gh.set(func(g *authGH) { g.comments = append(g.comments, post) })
	az = f.authorize(t, ResumeActionPromote)
	old := f.gh.comments[0]
	f.gh.set(func(g *authGH) { g.comments = g.comments[1:] })
	if next, err := f.auth.PublishReview(ctx, az); !errors.Is(err, ErrResumeReviewCommentUnconfirmed) || next.Decision.Action != "" {
		t.Fatalf("readback with missing predecessor = %+v, %v", next, err)
	}
	rec := k.record()
	if rec.Effects[0].State != store.ReviewEffectPending {
		t.Fatalf("lost pending state: %+v", rec)
	}
	rec.Effects[0].State = store.ReviewEffectAbsent
	if _, err := f.recs.Save(rec); !errors.Is(err, store.ErrReviewRecordInvalid) {
		t.Fatalf("store allowed a dispatched comment to become absent: %v", err)
	}
	f.gh.set(func(g *authGH) { g.comments = append([]github.PRComment{old}, g.comments...) })
	f.reopen(t)
	next, err := f.auth.PublishReview(ctx, f.authorize(t, ResumeActionPromote))
	if err != nil || next.Record.Effects[0].State != store.ReviewEffectConfirmed ||
		next.Decision.reviewCommentID != "IC_2" || f.posts.Load() != 1 {
		t.Fatalf("restart readback = %+v, %v, %d posts", next, err, f.posts.Load())
	}
}
