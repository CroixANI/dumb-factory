package delivery

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/store"
)

type heldPromotionFixture struct {
	*resumeReviewFixture
	k               *ckEnv
	label           string
	removals, ready atomic.Int32
	remove, promote func() error
}

func newLegacyPromotionFixture(t *testing.T, confirm bool) *heldPromotionFixture {
	t.Helper()
	k, f := legacyApprovalFixture(t)
	if confirm {
		if _, err := f.auth.PublishReview(context.Background(), f.authorize(t, ResumeActionPublishReview)); err != nil {
			t.Fatal(err)
		}
	}
	p := &heldPromotionFixture{resumeReviewFixture: f, k: k, label: needsHumanReviewLabel}
	p.remove = func() error { p.landRemoval(handoffBy); return nil }
	p.promote = func() error { p.landReady(handoffBy); return nil }
	p.usePromotionClient(t)
	return p
}

func (p *heldPromotionFixture) usePromotionClient(t *testing.T) {
	t.Helper()
	prURL := fmt.Sprintf("https://github.com/o/r/pull/%d", p.target.PR)
	endpoint := fmt.Sprintf("repos/o/r/issues/%d/labels/%s", p.target.PR, p.label)
	client := github.NewClient(func(ctx context.Context, args ...string) (string, error) {
		switch {
		case slices.Contains(args, "DELETE"):
			if !slices.Equal(args, []string{"api", "--hostname", "github.com", "--method", "DELETE", endpoint}) {
				t.Errorf("unexpected label removal: %v", args)
			}
			p.removals.Add(1)
			return "", p.remove()
		case len(args) > 1 && args[0] == "pr":
			if !slices.Equal(args, []string{"pr", "ready", prURL, "--repo", "o/r"}) {
				t.Errorf("unexpected PR mutation: %v", args)
			}
			p.ready.Add(1)
			return "", p.promote()
		default:
			return p.gh.run(ctx, args...)
		}
	})
	var err error
	p.auth, err = NewResumeEvidenceAuthorizer(p.cfg, client, p.recs, p.target)
	if err != nil {
		t.Fatal(err)
	}
}

func (p *heldPromotionFixture) restart(t *testing.T) {
	t.Helper()
	reopenLegacyRecords(t, p.authEnv)
	p.usePromotionClient(t)
}

func promotionEventTime() time.Time { return time.Now().UTC().Truncate(time.Second) }

func removeLegacyTestLabel(g *authGH) {
	g.labels = slices.DeleteFunc(g.labels, func(l string) bool { return l == needsHumanReviewLabel })
}

func (p *heldPromotionFixture) landRemoval(actor github.PRActor) {
	p.landRemovalAt(actor, promotionEventTime())
}

func (p *heldPromotionFixture) landRemovalAt(actor github.PRActor, at time.Time) {
	p.gh.set(func(g *authGH) {
		g.labels = slices.DeleteFunc(g.labels, func(l string) bool { return l == p.label })
		g.events = append(g.events, github.PRLabelEvent{
			ID: "LE_removed", Label: p.label, Removed: true, Actor: actor, CreatedAt: at,
		})
	})
}

func (p *heldPromotionFixture) landReady(actor github.PRActor) {
	p.landReadyAt(actor, promotionEventTime())
}

func (p *heldPromotionFixture) landReadyAt(actor github.PRActor, at time.Time) {
	p.gh.set(func(g *authGH) {
		g.draft = false
		g.promotionEvents = append(g.promotionEvents, github.PRPromotionEvent{
			ID: "Ready_1", Type: "ReadyForReviewEvent", Actor: actor, At: at,
		})
	})
}

func TestPromoteLegacyReconcilesBothSkewedWritesOnRestart(t *testing.T) {
	p := newLegacyPromotionFixture(t, true)
	removeCtx, cancelRemove := context.WithCancel(context.Background())
	defer cancelRemove()
	p.remove = func() error { cancelRemove(); return removeCtx.Err() }
	if err := p.auth.PromoteLegacy(removeCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted removal = %v", err)
	}
	pending := p.k.record().LegacyPromotion
	if pending == nil || pending.RemovalEventID != "" || pending.ReadyAt != nil {
		t.Fatalf("pending removal = %+v", pending)
	}
	p.landRemovalAt(handoffBy, pending.RemoveAt.Add(-5*time.Second).Truncate(time.Second))
	p.restart(t)

	readyCtx, cancelReady := context.WithCancel(context.Background())
	defer cancelReady()
	p.promote = func() error { cancelReady(); return readyCtx.Err() }
	if err := p.auth.PromoteLegacy(readyCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted Ready = %v", err)
	}
	pending = p.k.record().LegacyPromotion
	if pending == nil || pending.RemovalEventID != "LE_removed" || pending.ReadyAt == nil {
		t.Fatalf("pending Ready = %+v", pending)
	}
	p.landReadyAt(handoffBy, pending.ReadyAt.Add(hostcmd.DefaultTimeout+5*time.Second).Truncate(time.Second))
	p.restart(t)

	if err := p.auth.PromoteLegacy(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := p.recs.Load(p.target.PR); !errors.Is(err, store.ErrReviewRecordMissing) {
		t.Fatalf("record after Ready: %v", err)
	}
	if p.removals.Load() != 1 || p.ready.Load() != 1 {
		t.Fatalf("replayed a write: removals = %d, Ready = %d", p.removals.Load(), p.ready.Load())
	}
}

func TestLegacyPromotionTimelineBoundsAttemptsByServerTime(t *testing.T) {
	// Use independent local intent times with a fractional part. GitHub dates
	// every event at whole seconds on its own clock.
	removalIntent := time.Date(2026, 12, 20, 12, 0, 0, 750_000_000, time.UTC)
	readyIntent := time.Date(2026, 12, 20, 12, 3, 0, 125_000_000, time.UTC)
	removalFloor := time.Date(2026, 12, 20, 11, 59, 55, 0, time.UTC)
	removalCeiling := time.Date(2026, 12, 20, 12, 2, 5, 0, time.UTC)
	readyFloor := time.Date(2026, 12, 20, 12, 2, 55, 0, time.UTC)
	readyCeiling := time.Date(2026, 12, 20, 12, 5, 5, 0, time.UTC)
	for _, tc := range []struct {
		name        string
		removeAt    time.Time
		readyAt     time.Time
		intervene   func(*ResumeInput, []github.PRPromotionEvent)
		wantRefusal bool
	}{
		{name: "fast Ready clock and slow removal clock", removeAt: removalFloor, readyAt: readyCeiling},
		{name: "slow Ready clock and fast removal clock", removeAt: removalCeiling, readyAt: readyFloor},
		{name: "removal before the window", removeAt: removalFloor.Add(-time.Second), readyAt: readyFloor, wantRefusal: true},
		{name: "removal after the window", removeAt: removalCeiling.Add(time.Second), readyAt: readyFloor, wantRefusal: true},
		{name: "Ready before the window", removeAt: removalCeiling, readyAt: readyFloor.Add(-time.Second), wantRefusal: true},
		{name: "Ready after the window", removeAt: removalCeiling, readyAt: readyCeiling.Add(time.Second), wantRefusal: true},
		{name: "removal predates approval", removeAt: removalFloor, readyAt: readyFloor, wantRefusal: true,
			intervene: func(in *ResumeInput, events []github.PRPromotionEvent) {
				in.History.Comments[1].CreatedAt = events[1].At.Add(time.Second)
			}},
		{name: "Ready precedes removal in the same second", removeAt: removalCeiling, readyAt: removalCeiling, wantRefusal: true,
			intervene: func(in *ResumeInput, events []github.PRPromotionEvent) {
				in.Record.LegacyPromotion.ReadyAt = &removalIntent
				events[1], events[2] = events[2], events[1]
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := ResumeInput{
				Candidate: ResumeCandidate{Evidence: github.PREligibilityEvidence{Viewer: handoffBy}},
				History: github.PRHistory{Comments: []github.PRComment{
					{ID: "IC_escalation", CreatedAt: removalFloor.Add(-20 * time.Second)},
					{ID: "IC_approval", CreatedAt: removalFloor.Add(-10 * time.Second)},
				}},
				Record: store.ReviewRecord{
					Effects: []store.ReviewEffect{{CommentID: "IC_approval"}},
					ResumeHandoff: &store.ReviewResumeHandoff{EscalationCommentID: "IC_escalation", LabelEventID: "LE_original",
						LegacyFix: &store.ReviewResumeLegacyFix{Label: needsHumanReviewLabel}},
					LegacyPromotion: &store.ReviewLegacyPromotion{RemoveAt: removalIntent, RemovalEventID: "LE_removed", ReadyAt: &readyIntent},
				},
			}
			events := []github.PRPromotionEvent{
				{ID: "LE_original", Type: "LabeledEvent", Label: needsHumanReviewLabel, Actor: handoffBy, At: removalFloor.Add(-18 * time.Second)},
				{ID: "LE_removed", Type: "UnlabeledEvent", Label: needsHumanReviewLabel, Actor: handoffBy, At: tc.removeAt},
				{ID: "Ready_1", Type: "ReadyForReviewEvent", Actor: handoffBy, At: tc.readyAt},
			}
			if tc.intervene != nil {
				tc.intervene(&in, events)
			}
			timeline, err := heldPromotionEvents(in, events, in.Record.Effects[0].CommentID)
			if tc.wantRefusal {
				wantAuthRefusal(t, err, ResumeRefusedHandoff)
			} else if err != nil || timeline.removalID != "LE_removed" || !timeline.ready {
				t.Fatalf("timeline = %+v, %v", timeline, err)
			}
		})
	}
}

func addCodeownersRequest(g *authGH, at time.Time) {
	g.reviewRequests = []github.PRReviewer{{Type: "Team", Name: "code-owners"}}
	g.promotionEvents = append(g.promotionEvents, github.PRPromotionEvent{
		ID: "RR_codeowners", Type: "ReviewRequestedEvent", At: at,
	})
}

func TestPromoteLegacyCompletesWithoutRepeatingWork(t *testing.T) {
	replyLost := errors.New("response lost")
	for _, mode := range []string{"success", "lost responses", "restart after removal", "restart after removal confirmation", "restart after Ready"} {
		t.Run(mode, func(t *testing.T) {
			p := newLegacyPromotionFixture(t, true)
			p.gh.labels = append(p.gh.labels, "keep-me")
			comments := slices.Clone(p.gh.comments)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			p.remove = func() error {
				p.landRemoval(handoffBy)
				if mode == "restart after removal" {
					cancel()
				}
				if mode == "lost responses" || mode == "restart after removal" {
					return replyLost
				}
				return nil
			}
			p.promote = func() error {
				p.landReady(handoffBy)
				if mode == "restart after Ready" {
					cancel()
				}
				if mode == "lost responses" || mode == "restart after Ready" {
					return replyLost
				}
				return nil
			}
			if mode == "restart after removal confirmation" {
				p.gh.hook = func(kind string, n int) {
					if kind == "promotion-closing" && n == 4 {
						cancel()
					}
				}
			}
			err := p.auth.PromoteLegacy(ctx)
			if ctx.Err() != nil {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("interrupted promotion: %v", err)
				}
				saved := p.k.record().LegacyPromotion
				if saved == nil || (saved.RemovalEventID != "") != (mode != "restart after removal") ||
					(saved.ReadyAt != nil) != (mode == "restart after Ready") {
					t.Fatalf("unexpected checkpoint at restart: %+v", saved)
				}
				p.restart(t)
				if mode == "restart after removal confirmation" {
					_, err := p.auth.Authorize(context.Background())
					wantAuthRefusal(t, err, ResumeRefusedUnsettled)
				}
				err = p.auth.PromoteLegacy(context.Background())
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.recs.Load(p.target.PR); !errors.Is(err, store.ErrReviewRecordMissing) {
				t.Fatalf("checkpoint after Ready: %v", err)
			}
			if err := p.auth.PromoteLegacy(context.Background()); err == nil {
				t.Fatal("completed handoff was authorized again")
			}
			if p.removals.Load() != 1 || p.ready.Load() != 1 || p.posts.Load() != 1 ||
				p.k.f.coder.calls() != 1 || p.k.f.reviewer.calls != 1 ||
				p.gh.draft || !slices.Equal(p.gh.labels, []string{"agent:claude", "keep-me"}) ||
				!slices.Equal(p.gh.comments, comments) {
				t.Fatalf("unexpected work or state: removals=%d Ready=%d comments=%d labels=%v",
					p.removals.Load(), p.ready.Load(), p.posts.Load(), p.gh.labels)
			}
		})
	}
}

func TestPromoteLegacyConfirmsReadyWithCodeownersRequest(t *testing.T) {
	for _, mode := range []string{"immediate", "restart"} {
		t.Run(mode, func(t *testing.T) {
			p := newLegacyPromotionFixture(t, true)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			p.promote = func() error {
				p.landReady(handoffBy)
				p.gh.set(func(g *authGH) {
					addCodeownersRequest(g, g.promotionEvents[0].At)
				})
				if mode == "restart" {
					cancel()
					return ctx.Err()
				}
				return nil
			}
			err := p.auth.PromoteLegacy(ctx)
			if mode == "restart" {
				if !errors.Is(err, context.Canceled) || p.k.record().LegacyPromotion.ReadyAt == nil {
					t.Fatalf("interrupted Ready = %v", err)
				}
				p.restart(t)
				err = p.auth.PromoteLegacy(context.Background())
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.recs.Load(p.target.PR); !errors.Is(err, store.ErrReviewRecordMissing) {
				t.Fatalf("record after Ready: %v", err)
			}
			if p.removals.Load() != 1 || p.ready.Load() != 1 || p.gh.draft || len(p.gh.reviewRequests) != 1 {
				t.Fatal("completion replayed a write or changed the new review request")
			}
		})
	}
}

func TestPromoteLegacyRequiresDurablyConfirmedApproval(t *testing.T) {
	p := newLegacyPromotionFixture(t, false)
	rec := p.k.record()
	rec, err := p.recs.DispatchReviewComment(context.Background(), rec, rec.Effects[0].Key, func() error { return nil }, func() {
		if err := p.post(context.Background(), p.body); err != nil {
			t.Fatal(err)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	p.restart(t)
	p.authorize(t, ResumeActionPromote) // Exact Pending readback permits confirming the comment only.
	if err := p.auth.PromoteLegacy(context.Background()); !errors.Is(err, ErrResumeRecordUnsupported) ||
		p.removals.Load() != 0 || p.ready.Load() != 0 || !reflect.DeepEqual(p.k.record(), rec) {
		t.Fatalf("promotion from pending approval: %v", err)
	}
}

func TestPromoteLegacyRefusesInterventionBeforeRemoval(t *testing.T) {
	requireFullSuite(t)
	for name, edit := range map[string]func(*authGH){
		"hold replaced": func(g *authGH) { g.events[0].ID = "LE_replaced" },
		"same label reapplied": func(g *authGH) {
			e := g.events[0]
			e.Removed, e.ID, e.CreatedAt = true, "LE_human_remove", promotionEventTime()
			g.events = append(g.events, e)
			e.Removed, e.ID = false, "LE_human_reapply"
			g.events = append(g.events, e)
		},
		"another hold present":        func(g *authGH) { g.labels = append(g.labels, automationStoppedLabel) },
		"original label disappeared":  removeLegacyTestLabel,
		"approval edited":             func(g *authGH) { g.comments[2].Body += "\n" },
		"original review changed":     func(g *authGH) { g.comments[0].Body += "\n" },
		"original escalation changed": func(g *authGH) { g.comments[1].Body += "\n" },
		"head moved":                  func(g *authGH) { g.head = decB },
		"branch changed":              func(g *authGH) { g.branch = "someone-elses-branch" },
		"claim changed":               func(g *authGH) { g.refs = []int{999} },
		"claim contested":             func(g *authGH) { g.contenders = []int{999} },
		"issue closed":                func(g *authGH) { g.issueState = "CLOSED" },
		"account changed":             func(g *authGH) { g.viewer, g.author = mallory, mallory },
		"conflict":                    func(g *authGH) { g.mergeable = github.MergeableConflicting },
		"unknown mergeability":        func(g *authGH) { g.mergeable = github.MergeableUnknown },
		"partial timeline":            func(g *authGH) { g.partialPromotion = true },
		"Ready then Draft": func(g *authGH) {
			g.promotionEvents = []github.PRPromotionEvent{
				{ID: "Ready_human", Type: "ReadyForReviewEvent", Actor: handoffBy, At: promotionEventTime()},
				{ID: "Draft_human", Type: "ConvertToDraftEvent", At: promotionEventTime()},
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := newLegacyPromotionFixture(t, true)
			before := p.k.record()
			// Introduce the change after initial authorization, under the
			// pre-write guard's fresh read.
			p.gh.hook = func(kind string, _ int) {
				if kind == "eligibility" && p.gh.count("promotion-closing") == 1 {
					p.gh.set(edit)
				}
			}
			if err := p.auth.PromoteLegacy(context.Background()); err == nil ||
				p.removals.Load() != 0 || p.ready.Load() != 0 || !reflect.DeepEqual(p.k.record(), before) {
				t.Fatalf("stale removal authorization: %v", err)
			}
		})
	}
}

func TestPromoteLegacyRefusesReviewSubmittedAfterEscalation(t *testing.T) {
	p := newLegacyPromotionFixture(t, true)
	p.gh.promotionEvents = []github.PRPromotionEvent{{
		ID: "R_late", Type: "PullRequestReview", At: promotionEventTime(),
	}}
	err := p.auth.PromoteLegacy(context.Background())
	wantAuthRefusal(t, err, ResumeRefusedHandoff)
	if p.removals.Load() != 0 || p.ready.Load() != 0 || p.k.record().LegacyPromotion != nil {
		t.Fatal("late review did not block the label removal")
	}
}

func TestPromoteLegacyChecksEditsOfEarlierReviews(t *testing.T) {
	for name, offset := range map[string]time.Duration{
		"before escalation": -time.Second,
		"at escalation":     0,
		"after escalation":  time.Second,
	} {
		t.Run(name, func(t *testing.T) {
			p := newLegacyPromotionFixture(t, true)
			p.gh.promotionEvents = []github.PRPromotionEvent{{
				ID: "R_earlier", Type: "PullRequestReview", At: p.gh.comments[0].CreatedAt,
				LastEditedAt: p.gh.comments[1].CreatedAt.Add(offset),
			}}
			err := p.auth.PromoteLegacy(context.Background())
			if offset < 0 {
				if err != nil || p.ready.Load() != 1 {
					t.Fatalf("older edit blocked promotion: %v", err)
				}
				return
			}
			wantAuthRefusal(t, err, ResumeRefusedHandoff)
			if p.removals.Load() != 0 || p.ready.Load() != 0 || p.k.record().LegacyPromotion != nil {
				t.Fatal("edit at or after escalation did not block the label removal")
			}
		})
	}
}

func TestPromoteLegacyPreservesRecordReadErrors(t *testing.T) {
	p := newLegacyPromotionFixture(t, true)
	for _, want := range []error{
		store.ErrRepoNotOwned, store.ErrReviewRecordUnsafe, store.ErrReviewRecordCorrupt,
		store.ErrReviewRecordVersion, store.ErrReviewRecordMissing,
	} {
		t.Run(want.Error(), func(t *testing.T) {
			_, err := p.auth.readHeldPromotion(context.Background(), func(int) (store.ReviewRecord, error) {
				return store.ReviewRecord{}, fmt.Errorf("load failed: %w", want)
			}, p.gh.client().FetchPRPromotionClosingEvidence, true)
			if !errors.Is(err, want) ||
				errors.Is(err, ErrResumeRecordUnsupported) != errors.Is(want, store.ErrReviewRecordMissing) {
				t.Fatalf("load error = %v, want %v", err, want)
			}
		})
	}
}

func TestPromoteLegacyRequiresExactRemovalEvidence(t *testing.T) {
	requireFullSuite(t)
	for _, mode := range []string{"no effect", "bare absence", "human removal", "stale removal", "reapplied", "replaced after confirmation"} {
		t.Run(mode, func(t *testing.T) {
			p := newLegacyPromotionFixture(t, true)
			p.remove = func() error {
				switch mode {
				case "no effect":
				case "bare absence":
					p.gh.set(removeLegacyTestLabel)
				case "human removal":
					p.landRemoval(mallory)
				default:
					p.landRemoval(handoffBy)
					p.gh.set(func(g *authGH) {
						switch mode {
						case "stale removal":
							g.events[1].CreatedAt = g.comments[2].CreatedAt.Add(time.Second)
						case "reapplied":
							g.labels = append(g.labels, needsHumanReviewLabel)
							e := g.events[1]
							e.ID, e.Removed = "LE_reapplied", false
							g.events = append(g.events, e)
						}
					})
				}
				return errors.New("uncertain removal")
			}
			if mode == "replaced after confirmation" {
				p.gh.hook = func(kind string, _ int) {
					if kind == "eligibility" && p.gh.count("promotion-closing") == 3 {
						p.gh.set(func(g *authGH) { g.events[1].ID = "LE_replaced_removal" })
					}
				}
			}
			for i := 0; i < 2; i++ {
				if err := p.auth.PromoteLegacy(context.Background()); err == nil || p.removals.Load() != 1 || p.ready.Load() != 0 {
					t.Fatalf("unproven removal attempt %d: %v", i+1, err)
				}
				p.restart(t)
			}
			if rec := p.k.record().LegacyPromotion; rec == nil || (rec.RemovalEventID != "") != (mode == "replaced after confirmation") || rec.ReadyAt != nil {
				t.Fatalf("unexpected checkpoint: %+v", rec)
			}
			if mode == "no effect" {
				// Even with the original label still attached, deciding the
				// ordinary next step cannot offer Promote on this journal.
				_, err := p.auth.Authorize(context.Background())
				wantAuthRefusal(t, err, ResumeRefusedUnsettled)
			}
		})
	}
}

func TestPromoteLegacyRefusesChangedStateAfterRemoval(t *testing.T) {
	requireFullSuite(t)
	for name, change := range map[string]func(*authGH){
		"new human hold": func(g *authGH) { g.labels = append(g.labels, needsHumanReviewLabel) },
		"late intervention": func(g *authGH) {
			c := legacyComment(4, mallory, "Please wait for manual review.")
			c.CreatedAt = promotionEventTime()
			g.comments = append(g.comments, c)
		},
		"newly unknown mergeability": func(g *authGH) { g.mergeable = github.MergeableUnknown },
		"pending review request": func(g *authGH) {
			g.reviewRequests = []github.PRReviewer{{Type: "User", Name: mallory.Login}}
		},
		"edited original comment": func(g *authGH) {
			g.comments[0].Edited, g.comments[0].LastEditedAt = true, promotionEventTime()
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := newLegacyPromotionFixture(t, true)
			p.gh.hook = func(kind string, _ int) {
				if kind == "eligibility" && p.gh.count("promotion-closing") == 3 {
					p.gh.set(change)
				}
			}
			if err := p.auth.PromoteLegacy(context.Background()); err == nil || p.removals.Load() != 1 || p.ready.Load() != 0 {
				t.Fatalf("promotion despite changed state: %v", err)
			}
		})
	}
}

func TestPromoteLegacyRequiresExactReadyReadback(t *testing.T) {
	requireFullSuite(t)
	for _, mode := range []string{"still Draft", "Ready without event", "human Ready", "returned to Draft",
		"request before Ready in the same second", "request without an event", "new hold with subsequent request"} {
		t.Run(mode, func(t *testing.T) {
			p := newLegacyPromotionFixture(t, true)
			p.promote = func() error {
				switch mode {
				case "still Draft":
				case "Ready without event":
					p.gh.set(func(g *authGH) { g.draft = false })
				case "human Ready":
					p.landReady(mallory)
				case "request before Ready in the same second":
					p.landReady(handoffBy)
					p.gh.set(func(g *authGH) {
						addCodeownersRequest(g, g.promotionEvents[0].At)
						g.promotionEvents[0], g.promotionEvents[1] = g.promotionEvents[1], g.promotionEvents[0]
					})
				case "request without an event":
					p.landReady(handoffBy)
					p.gh.set(func(g *authGH) {
						g.reviewRequests = []github.PRReviewer{{Type: "Team", Name: "code-owners"}}
					})
				case "new hold with subsequent request":
					p.landReady(handoffBy)
					p.gh.set(func(g *authGH) {
						addCodeownersRequest(g, g.promotionEvents[0].At)
						g.labels = append(g.labels, automationStoppedLabel)
					})
				case "returned to Draft":
					p.landReady(handoffBy)
					p.gh.set(func(g *authGH) {
						g.draft = true
						g.promotionEvents = append(g.promotionEvents, github.PRPromotionEvent{
							ID: "Draft_1", Type: "ConvertToDraftEvent", At: promotionEventTime(),
						})
					})
				}
				return nil // Success of the command alone never confirms Ready.
			}
			for i := 0; i < 2; i++ {
				if err := p.auth.PromoteLegacy(context.Background()); err == nil || p.removals.Load() != 1 || p.ready.Load() != 1 {
					t.Fatalf("unproven Ready attempt %d: %v", i+1, err)
				}
				p.restart(t)
			}
			if rec := p.k.record().LegacyPromotion; rec == nil || rec.RemovalEventID != "LE_removed" || rec.ReadyAt == nil {
				t.Fatalf("unexpected checkpoint: %+v", rec)
			}
		})
	}
}

func TestPromoteLegacySerializesStaleRecord(t *testing.T) {
	p := newLegacyPromotionFixture(t, true)
	rec := p.k.record()
	p.gh.hook = func(kind string, n int) {
		if kind == "promotion-closing" && n == 1 {
			if _, err := p.recs.Save(rec); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := p.auth.PromoteLegacy(context.Background()); !errors.Is(err, store.ErrReviewRecordStale) ||
		p.removals.Load() != 0 || p.ready.Load() != 0 || p.k.record().LegacyPromotion != nil {
		t.Fatalf("stale revision dispatched: %v", err)
	}
}

func TestPromoteLegacyConcurrentAttemptsPublishOnlyOnce(t *testing.T) {
	p := newLegacyPromotionFixture(t, true)
	started, release := make(chan struct{}), make(chan struct{})
	var removing sync.Once
	remove := p.remove
	p.remove = func() error {
		removing.Do(func() { close(started) })
		<-release
		return remove()
	}
	first, second := make(chan error, 1), make(chan error, 1)
	go func() { first <- p.auth.PromoteLegacy(context.Background()) }()
	select {
	case err := <-first:
		t.Fatalf("first attempt failed before removing the label: %v", err)
	case <-started:
	}
	go func() { second <- p.auth.PromoteLegacy(context.Background()) }()
	close(release)
	firstErr, secondErr := <-first, <-second
	if firstErr != nil && secondErr != nil || p.removals.Load() != 1 || p.ready.Load() != 1 {
		t.Fatalf("concurrent promotion: first=%v, second=%v, removals=%d, Ready=%d",
			firstErr, secondErr, p.removals.Load(), p.ready.Load())
	}
}
