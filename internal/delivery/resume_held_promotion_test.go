package delivery

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/store"
)

func recordedHandoffReview(t *testing.T, interrupt bool) *ckEnv {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	k := newResumePushFixture(t, inputAt(store.ReviewPhaseVerdict, store.ReviewVerdictRequestChanges, fixFailed))
	pushes := 0
	k.push.Git = func(ctx context.Context, dir string, args ...string) (string, error) {
		out, err := hostcmd.Git(ctx, dir, args...)
		if err == nil && isFixturePush(args) {
			pushes++
			k.reportLanded()
			if interrupt {
				cancel()
				return out, context.Canceled
			}
		}
		return out, err
	}
	next, err := k.push.Run(ctx, k.a, k.az)
	gitFixture(t, k.f.clone, "remote", "set-url", "origin", k.f.remote)
	k.f.head = k.result.FixSHA
	if interrupt {
		if !errors.Is(err, context.Canceled) || k.record().Effects[3].State != store.ReviewEffectPending {
			t.Fatalf("interrupted push: %+v, %v", next.Decision, err)
		}
		reopenLegacyRecords(t, k.e)
		k.confirmFixturePush()
	} else if err != nil {
		t.Fatal(err)
	}
	if pushes != 1 || k.record().Effects[3].State != store.ReviewEffectConfirmed || k.f.remoteHead() != k.f.head {
		t.Fatalf("push count = %d, record = %+v", pushes, k.record())
	}
	k.authorize()
	return k.ckEnv
}

func recordedHandoffApproval(t *testing.T, k *ckEnv) *resumeReviewFixture {
	t.Helper()
	f := finishResumeReview(t, k, approve())
	f.post = func(_ context.Context, body string) error {
		f.land(body)
		f.gh.set(func(g *authGH) {
			g.comments[2].CreatedAt = g.events[0].CreatedAt.Add(time.Second)
		})
		return nil
	}
	return f
}

func recordedPromotion(t *testing.T, k *ckEnv, f *resumeReviewFixture) *heldPromotionFixture {
	t.Helper()
	p := &heldPromotionFixture{resumeReviewFixture: f, k: k, label: automationStoppedLabel}
	p.remove = func() error { p.landRemoval(handoffBy); return nil }
	p.promote = func() error { p.landReady(handoffBy); return nil }
	p.usePromotionClient(t)
	return p
}

func TestRecordedHandoffPromotesAfterPreservedFix(t *testing.T) {
	for _, restart := range []bool{false, true} {
		name := "success"
		if restart {
			name = "restart after each write"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			k := recordedHandoffReview(t, restart)
			f := recordedHandoffApproval(t, k)
			f.gh.labels = append(f.gh.labels, "keep-me")
			before := f.authorize(t, ResumeActionPublishReview)
			landed := before.Record.ResumeHandoff.LandedFix
			if before.Decision.Legacy || before.Decision.MaxRounds != 2 || before.Decision.RecordedMax != 3 ||
				!landed.Preserved || landed.FixSHA != f.target.Head || !before.Record.HasRecordedHandoffApprovalIntent() {
				t.Fatalf("publication = %+v, provenance = %+v", before.Decision, landed)
			}
			attempt, cancel := context.WithCancel(ctx)
			defer cancel()
			if restart {
				land := f.post
				f.post = func(ctx context.Context, body string) error {
					err := land(ctx, body)
					cancel()
					return errors.Join(err, context.Canceled)
				}
			}
			next, err := f.auth.PublishReview(attempt, before)
			if restart {
				if !errors.Is(err, context.Canceled) || k.record().Effects[0].State != store.ReviewEffectPending {
					t.Fatalf("interrupted comment = %+v, %v", next.Decision, err)
				}
				p := recordedPromotion(t, k, f)
				if err := p.auth.PromoteRecordedHandoff(ctx); !errors.Is(err, ErrResumeRecordUnsupported) || p.removals.Load() != 0 {
					t.Fatalf("pending comment allowed promotion: %v", err)
				}
				f.reopen(t)
				next, err = f.auth.PublishReview(ctx, f.authorize(t, ResumeActionPromote))
			}
			if err != nil || next.Decision.Action != ResumeActionPromote || next.Record.Effects[0].CommentID != "IC_3" ||
				!sameResumeHandoff(next.Decision.Handoff, before.Decision.Handoff) ||
				!reflect.DeepEqual(next.Record.ResumeHandoff, before.Record.ResumeHandoff) {
				t.Fatalf("publication = %+v, %v", next, err)
			}
			comments := slices.Clone(f.gh.comments)
			p := recordedPromotion(t, k, f)
			if err := p.auth.PromoteLegacy(ctx); !errors.Is(err, ErrResumeRecordUnsupported) {
				t.Fatalf("legacy promotion accepted the record-backed handoff: %v", err)
			}
			if restart {
				removeCtx, cancelRemove := context.WithCancel(ctx)
				defer cancelRemove()
				p.remove = func() error { p.landRemoval(handoffBy); cancelRemove(); return errors.New("lost removal reply") }
				if err := p.auth.PromoteRecordedHandoff(removeCtx); !errors.Is(err, context.Canceled) {
					t.Fatalf("interrupted removal = %v", err)
				}
				if pending := k.record().LegacyPromotion; pending == nil || pending.RemovalEventID != "" || pending.ReadyAt != nil {
					t.Fatalf("pending removal = %+v", pending)
				}
				p.restart(t)
				readyCtx, cancelReady := context.WithCancel(ctx)
				defer cancelReady()
				p.promote = func() error { p.landReady(handoffBy); cancelReady(); return errors.New("lost Ready reply") }
				if err := p.auth.PromoteRecordedHandoff(readyCtx); !errors.Is(err, context.Canceled) {
					t.Fatalf("interrupted Ready = %v", err)
				}
				if pending := k.record().LegacyPromotion; pending == nil || pending.RemovalEventID != "LE_removed" || pending.ReadyAt == nil {
					t.Fatalf("pending Ready = %+v", pending)
				}
				p.restart(t)
			}
			if err := p.auth.PromoteRecordedHandoff(ctx); err != nil {
				t.Fatal(err)
			}
			if err := p.auth.PromoteRecordedHandoff(ctx); !errors.Is(err, store.ErrReviewRecordMissing) {
				t.Fatalf("repeat promotion = %v", err)
			}
			if p.posts.Load() != 1 || p.removals.Load() != 1 || p.ready.Load() != 1 || p.gh.draft ||
				k.f.coder.calls() != 1 || k.f.reviewer.calls != 1 || !slices.Equal(p.gh.comments, comments) ||
				!slices.Equal(p.gh.labels, []string{"agent:claude", "keep-me"}) {
				t.Fatal("duplicate work or unexpected changes to the PR")
			}
		})
	}
}

func TestRecordedHandoffRefusesChangedEvidenceBeforeWrites(t *testing.T) {
	ctx := context.Background()
	k := recordedHandoffReview(t, false)
	f := recordedHandoffApproval(t, k)
	before := f.authorize(t, ResumeActionPublishReview)
	type edit func(*authGH) func()
	assertRejected := func(t *testing.T, run func() error, changes map[string]edit) {
		t.Helper()
		saved := k.record()
		for name, change := range changes {
			t.Run(name, func(t *testing.T) {
				restore := change(f.gh)
				defer restore()
				if err := run(); err == nil || !reflect.DeepEqual(k.record(), saved) {
					t.Fatalf("changed evidence allowed a write: %v", err)
				}
			})
		}
	}
	changes := map[string]edit{
		"original review changed": func(g *authGH) func() {
			comment := g.comments[0]
			g.comments[0].Body += " altered"
			return func() { g.comments[0] = comment }
		},
		"escalation edited": func(g *authGH) func() {
			comment := g.comments[1]
			g.comments[1].Edited, g.comments[1].LastEditedAt = true, promotionEventTime()
			return func() { g.comments[1] = comment }
		},
		"reapplied hold": func(g *authGH) func() {
			n := len(g.events)
			g.events = append(g.events,
				github.PRLabelEvent{ID: "LE_other_remove", Label: automationStoppedLabel, Removed: true, Actor: handoffBy, CreatedAt: promotionEventTime()},
				github.PRLabelEvent{ID: "LE_other_add", Label: automationStoppedLabel, Actor: handoffBy, CreatedAt: promotionEventTime()})
			return func() { g.events = g.events[:n] }
		},
		"human hold": func(g *authGH) func() {
			g.labels = append(g.labels, needsHumanReviewLabel)
			return func() { g.labels = g.labels[:len(g.labels)-1] }
		},
		"competing issue claim": func(g *authGH) func() {
			g.contenders = []int{56}
			return func() { g.contenders = nil }
		},
		"head moved": func(g *authGH) func() {
			g.head = decF
			return func() { g.head = f.target.Head }
		},
		"budget reduced": func(*authGH) func() {
			f.cfg.Reviewer.MaxRounds = 1
			return func() { f.cfg.Reviewer.MaxRounds = 2 }
		},
		"external Draft transitions": func(g *authGH) func() {
			at := promotionEventTime()
			g.promotionEvents = []github.PRPromotionEvent{
				{ID: "Ready_human", Type: "ReadyForReviewEvent", Actor: mallory, At: at},
				{ID: "Draft_human", Type: "ConvertToDraftEvent", At: at},
			}
			return func() { g.promotionEvents = nil }
		},
		"review intervention strictly before escalation": func(g *authGH) func() {
			g.promotionEvents = []github.PRPromotionEvent{
				{ID: "RR_earlier", Type: "ReviewRequestedEvent", At: g.comments[1].CreatedAt.Add(-2 * time.Second)},
				{ID: "RRM_earlier", Type: "ReviewRequestRemovedEvent", At: g.comments[1].CreatedAt.Add(-time.Second)},
			}
			return func() { g.promotionEvents = nil }
		},
	}
	assertRejected(t, func() error { _, err := f.auth.PublishReview(ctx, before); return err }, changes)
	if f.posts.Load() != 0 {
		t.Fatal("stale authorization posted a comment")
	}
	if _, err := f.auth.PublishReview(ctx, before); err != nil {
		t.Fatal(err)
	}
	p := recordedPromotion(t, k, f)
	changes["competing later comment"] = func(g *authGH) func() {
		c := legacyComment(4, mallory, "Please wait for manual review.")
		c.CreatedAt = promotionEventTime()
		g.comments = append(g.comments, c)
		return func() { g.comments = g.comments[:3] }
	}
	changes["approval reposted"] = func(g *authGH) func() {
		g.comments[2].ID = "IC_replacement"
		return func() { g.comments[2].ID = "IC_3" }
	}
	changes["duplicate marked approval"] = func(g *authGH) func() {
		c := g.comments[2]
		c.ID, c.CreatedAt = "IC_duplicate", c.CreatedAt.Add(time.Second)
		g.comments = append(g.comments, c)
		return func() { g.comments = g.comments[:3] }
	}
	assertRejected(t, func() error { return p.auth.PromoteRecordedHandoff(ctx) }, changes)
	if p.removals.Load() != 0 || p.ready.Load() != 0 {
		t.Fatal("stale evidence permitted cleanup or Ready")
	}
	p.remove = func() error {
		p.landRemoval(handoffBy)
		p.gh.set(func(g *authGH) {
			g.labels = append(g.labels, automationStoppedLabel)
			g.events = append(g.events, github.PRLabelEvent{
				ID: "LE_human", Label: automationStoppedLabel, Actor: mallory, CreatedAt: promotionEventTime(),
			})
		})
		return nil
	}
	if err := p.auth.PromoteRecordedHandoff(ctx); err == nil {
		t.Fatal("the reapplied label allowed Ready")
	}
	p.restart(t)
	if err := p.auth.PromoteRecordedHandoff(ctx); err == nil || p.removals.Load() != 1 || p.ready.Load() != 0 {
		t.Fatalf("the reapplied label allowed retry: %v", err)
	}
}

func TestRecordedHandoffFollowupRequestChangesRemainsLocal(t *testing.T) {
	k := recordedHandoffReview(t, false)
	k.e.cfg.Reviewer.MaxRounds = 3
	k.authorize()
	k.f.reviewer.results = append(k.f.reviewer.results, requestChanges())
	wantOutcome(t, k.f.run(context.Background()), ResumeStepDone, "")
	reopenLegacyRecords(t, k.e)
	if rec := k.record(); !rec.RecordedPreservedHandoff() || rec.Verdict.Verdict != store.ReviewVerdictRequestChanges || len(rec.Effects) != 0 {
		t.Fatalf("follow-up request for changes = %+v", rec)
	}
	_, err := k.tryDecide()
	wantAuthRefusal(t, err, ResumeRefusedUnsettled)
	k.f.assertNothingPublished()
}

func TestRecordedHandoffInheritedApprovalRemainsLocal(t *testing.T) {
	k := recordedHandoffReview(t, false)
	push := k.record()
	m := ReviewMarker{Repo: push.Repository, PR: push.PR, HeadSHA: push.HeadSHA, Round: push.Round, Kind: ReviewMarkerReview}
	body, err := recordedReviewBody(push, m)
	if err != nil {
		t.Fatal(err)
	}
	// The prior checkpoint format carried the fix and comments into the
	// next round without reserving any external approval effect.
	start := push
	start.ResumeHandoff.LandedFix = &store.ReviewResumeLandedFix{
		ReviewedSHA: push.HeadSHA, FixSHA: push.FixSHA, ReviewCommentID: push.Effects[0].CommentID,
		ReviewBodySHA256: reviewBodyDigest(body), EscalationReason: push.Escalation.Reason,
	}
	start.HeadSHA, start.Round, start.Phase = push.FixSHA, push.Round+1, store.ReviewPhaseReview
	start.Verdict, start.FixSHA, start.PreservedFixRef, start.Effects, start.Escalation = nil, "", "", nil, nil
	start, err = k.e.recs.Save(start)
	if err != nil {
		t.Fatal(err)
	}
	start.Phase, start.Verdict = store.ReviewPhaseVerdict, storedResumeVerdict(approve(), "codex", "m1")
	if _, err := k.e.recs.Save(start); err != nil {
		t.Fatal(err)
	}
	reopenLegacyRecords(t, k.e)
	a, err := NewResumeEvidenceAuthorizer(k.e.cfg, k.e.gh.client(), k.e.recs,
		ResumeTarget{Repo: push.Repository, PR: push.PR, Head: push.FixSHA})
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.Authorize(context.Background())
	wantAuthRefusal(t, err, ResumeRefusedUnsettled)
	if err := a.PromoteRecordedHandoff(context.Background()); !errors.Is(err, ErrResumeRecordUnsupported) {
		t.Fatalf("inherited approval authorized promotion: %v", err)
	}
	k.f.assertNothingPublished()
}
