package delivery

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

func legacyApprovalFixture(t *testing.T) (*ckEnv, *resumeReviewFixture) {
	t.Helper()
	k := landedLegacy116(t)
	k.f.reviewer.results = []*runner.ReviewResult{approve()}
	wantOutcome(t, k.f.run(context.Background()), ResumeStepDone, "")
	k.f.assertNothingPublished()
	f := &resumeReviewFixture{
		authEnv: k.e,
		target:  ResumeTarget{Repo: "o/r", PR: handoffPR, Head: k.f.head},
		body: markedVisible(t, formatReviewComment(2, 3, "codex", "m1", k.f.head, runner.VerdictApprove, approve().Summary, nil),
			ReviewMarker{Repo: "o/r", PR: handoffPR, HeadSHA: k.f.head, Round: 2, Kind: ReviewMarkerReview}),
	}
	f.post = func(_ context.Context, body string) error {
		f.land(body)
		f.gh.set(func(g *authGH) {
			g.comments[2].CreatedAt = g.events[0].CreatedAt.Add(time.Second)
		})
		return nil
	}
	f.reopen(t)
	return k, f
}

func TestResumeLegacyApprovalPublishesAndReconcilesOnce(t *testing.T) {
	for _, mode := range []string{"success", "lost reply", "restart"} {
		t.Run(mode, func(t *testing.T) {
			k, f := legacyApprovalFixture(t)
			ctx := context.Background()
			az := f.authorize(t, ResumeActionPublishReview)
			if !az.Record.HasLegacyApprovalIntent() || az.Record.Effects[0].State != store.ReviewEffectAbsent ||
				!sameResumeHandoff(k.az.Decision.Handoff, az.Decision.Handoff) ||
				az.Decision.Round != 2 || az.Decision.RecordedMax != 3 || az.Decision.MaxRounds != 2 {
				t.Fatalf("publication authorization = %+v", az)
			}
			land := f.post
			attempt, cancel := context.WithCancel(ctx)
			defer cancel()
			reply := errors.New("comment response lost")
			f.post = func(ctx context.Context, body string) error {
				if mode == "restart" {
					cancel()
					return reply
				}
				if err := land(ctx, body); err != nil {
					return err
				}
				if mode == "lost reply" {
					return reply
				}
				return nil
			}
			next, err := f.auth.PublishReview(attempt, az)
			if mode == "restart" {
				if !errors.Is(err, ErrResumeReviewCommentUnconfirmed) || !errors.Is(err, context.Canceled) ||
					next.Decision.Action != "" || k.record().Effects[0].State != store.ReviewEffectPending {
					t.Fatalf("interrupted publication = %+v, %v", next, err)
				}
				f.reopen(t)
				_, err = f.auth.Authorize(ctx)
				wantAuthRefusal(t, err, ResumeRefusedUnsettled)
				if err := land(ctx, f.body); err != nil {
					t.Fatal(err)
				}
				next, err = f.auth.PublishReview(ctx, f.authorize(t, ResumeActionPromote))
			}
			if err != nil || next.Decision.Action != ResumeActionPromote || next.Decision.reviewCommentID != "IC_3" ||
				!sameResumeHandoff(az.Decision.Handoff, next.Decision.Handoff) || next.Decision.MaxRounds != az.Decision.MaxRounds {
				t.Fatalf("next = %+v, %v", next, err)
			}
			rec := k.record()
			if !reflect.DeepEqual(rec, next.Record) || rec.Effects[0].State != store.ReviewEffectConfirmed ||
				rec.Effects[0].CommentID != "IC_3" || rec.Revision != az.Record.Revision+2 ||
				!reflect.DeepEqual(rec.ResumeHandoff, az.Record.ResumeHandoff) {
				t.Fatalf("durable confirmation = %+v", rec)
			}
			f.reopen(t)
			confirmed := f.authorize(t, ResumeActionPromote)
			if !sameResumeStep(next.Decision, confirmed.Decision) {
				t.Fatalf("restart after confirmation = %+v", confirmed.Decision)
			}
			if _, err := f.auth.PublishReview(ctx, confirmed); !errors.Is(err, ErrResumeRecordUnsupported) {
				t.Fatalf("repeat with confirmed approval = %v", err)
			}
			original := legacy116Row(t, az.Record.ResumeHandoff.LandedFix.ReviewedSHA)
			if f.posts.Load() != 1 || k.f.coder.calls() != 1 || k.f.reviewer.calls != 1 ||
				!f.gh.draft || !slices.Equal(f.gh.labels, original.Candidate.Evidence.Labels) || len(f.gh.comments) != 3 ||
				!slices.Equal(f.gh.comments[:2], original.History.Comments) || !slices.Equal(f.gh.events, original.History.LabelEvents) {
				t.Fatal("publication repeated work or changed the Draft or hold")
			}
			f.gh.set(func(g *authGH) { g.comments[2].ID = "IC_reposted" })
			_, err = f.auth.Authorize(ctx)
			wantAuthRefusal(t, err, ResumeRefusedUnsettled)
		})
	}
}

func TestResumeLegacyApprovalRevalidatesBeforeDispatch(t *testing.T) {
	k, f := legacyApprovalFixture(t)
	ctx := context.Background()
	az := f.authorize(t, ResumeActionPublishReview)
	for _, tc := range []struct {
		name string
		edit func(*authGH) func()
	}{
		{"original pair differs", func(g *authGH) func() {
			body := g.comments[0].Body
			g.comments[0].Body += "\n"
			return func() { g.comments[0].Body = body }
		}},
		{"label event replaced", func(g *authGH) func() {
			id := g.events[0].ID
			g.events[0].ID = "LE_replaced"
			return func() { g.events[0].ID = id }
		}},
		{"account changes", func(g *authGH) func() {
			g.viewer = mallory
			return func() { g.viewer = handoffBy }
		}},
		{"issue closed", func(g *authGH) func() {
			g.issueState = "CLOSED"
			return func() { g.issueState = "OPEN" }
		}},
		{"foreign head", func(g *authGH) func() {
			g.head = decB
			return func() { g.head = f.target.Head }
		}},
		{"budget lowered", func(*authGH) func() {
			f.cfg.Reviewer.MaxRounds = 1
			return func() { f.cfg.Reviewer.MaxRounds = 2 }
		}},
		{"already shows the exact approval", func(g *authGH) func() {
			c := legacyComment(3, g.viewer, f.body)
			c.CreatedAt = g.events[0].CreatedAt.Add(time.Second)
			g.comments = append(g.comments, c)
			return func() { g.comments = g.comments[:2] }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			restore := tc.edit(f.gh)
			defer restore()
			next, err := f.auth.PublishReview(ctx, az)
			if err == nil || next.Decision.Action != "" || f.posts.Load() != 0 || !reflect.DeepEqual(k.record(), az.Record) {
				t.Fatalf("stale authorization = %+v, %v, posts = %d", next, err, f.posts.Load())
			}
		})
	}
}

func TestResumeLegacyApprovalReadbackKeepsOtherEvidenceVisible(t *testing.T) {
	k, f := legacyApprovalFixture(t)
	ctx := context.Background()
	az := f.authorize(t, ResumeActionPublishReview)
	land := f.post
	f.post = func(ctx context.Context, body string) error {
		if err := land(ctx, body); err != nil {
			return err
		}
		f.gh.set(func(g *authGH) {
			g.comments = append(g.comments, legacyComment(4, mallory, "Please wait for manual review."))
		})
		return errors.New("response lost")
	}
	next, err := f.auth.PublishReview(ctx, az)
	if !errors.Is(err, ErrResumeReviewCommentUnconfirmed) || next.Decision.Action != "" {
		t.Fatalf("publication with intervening comment = %+v, %v", next, err)
	}
	pending := k.record()
	if pending.Effects[0].State != store.ReviewEffectPending {
		t.Fatalf("uncertain approval = %+v", pending)
	}
	f.gh.comments = f.gh.comments[:3]
	comments, events := slices.Clone(f.gh.comments), slices.Clone(f.gh.events)
	f.reopen(t)
	readback := f.authorize(t, ResumeActionPromote)
	for name, change := range map[string]func(*authGH){
		"edited approval": func(g *authGH) {
			g.comments[2].Edited, g.comments[2].LastEditedAt = true, g.comments[2].CreatedAt.Add(time.Second)
		},
		"edited earlier human evidence": func(g *authGH) {
			c := legacyComment(9, mallory, "manual intervention")
			c.CreatedAt, c.Edited, c.LastEditedAt = g.comments[0].CreatedAt.Add(-time.Second), true, g.comments[2].CreatedAt
			g.comments = append([]github.PRComment{c}, g.comments...)
		},
		"changed approval body": func(g *authGH) { g.comments[2].Body += "\n" },
		"spoofed author":        func(g *authGH) { g.comments[2].Author = mallory },
		"approval before hold":  func(g *authGH) { g.comments[2].CreatedAt = g.events[0].CreatedAt },
		"duplicate marker": func(g *authGH) {
			c := g.comments[2]
			c.ID, c.CreatedAt = "IC_4", c.CreatedAt.Add(time.Second)
			g.comments = append(g.comments, c)
		},
		"changed legacy evidence": func(g *authGH) {
			g.comments[1].Edited, g.comments[1].LastEditedAt = true, g.comments[2].CreatedAt
		},
		"relabel": func(g *authGH) {
			e := g.events[0]
			e.ID, e.CreatedAt, e.Removed = "LE_removed", e.CreatedAt.Add(time.Second), true
			g.events = append(g.events, e)
			e.ID, e.CreatedAt, e.Removed = "LE_added", e.CreatedAt.Add(time.Second), false
			g.events = append(g.events, e)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f.gh.set(change)
			defer f.gh.set(func(g *authGH) { g.comments, g.events = slices.Clone(comments), slices.Clone(events) })
			next, err := f.auth.PublishReview(ctx, readback)
			if err == nil || next.Decision.Action != "" || f.posts.Load() != 1 || !reflect.DeepEqual(k.record(), pending) {
				t.Fatalf("readback with stale evidence = %+v, %v, posts = %d", next, err, f.posts.Load())
			}
		})
	}
}

func TestResumeLegacyRequestChangesStillNeedsManualHandling(t *testing.T) {
	k := landedLegacy116(t)
	k.e.cfg.Reviewer.MaxRounds = 3
	k.authorize()
	k.f.reviewer.results = []*runner.ReviewResult{requestChanges()}
	wantOutcome(t, k.f.run(context.Background()), ResumeStepDone, "")
	reopenLegacyRecords(t, k.e)
	if rec := k.record(); rec.Verdict.Verdict != store.ReviewVerdictRequestChanges || len(rec.Effects) != 0 {
		t.Fatalf("legacy request for changes = %+v", rec)
	}
	_, err := k.tryDecide()
	wantAuthRefusal(t, err, ResumeRefusedUnsettled)
	k.f.assertNothingPublished()
}
