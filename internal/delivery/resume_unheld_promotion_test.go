package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

type unheldPromotionFixture struct {
	*resumeReviewFixture
	ready atomic.Int32
	write func(context.Context) error
}

func newUnheldPromotionFixture(t *testing.T, f *resumeReviewFixture) *unheldPromotionFixture {
	t.Helper()
	p := &unheldPromotionFixture{resumeReviewFixture: f}
	p.write = func(context.Context) error {
		p.gh.set(func(g *authGH) { unheldReadyEvent(g, g.viewer, promotionEventTime()) })
		return nil
	}
	p.useReadyClient(t)
	return p
}

func (p *unheldPromotionFixture) useReadyClient(t *testing.T) {
	t.Helper()
	url := fmt.Sprintf("https://github.com/%s/pull/%d", p.target.Repo, p.target.PR)
	client := github.NewClient(func(ctx context.Context, args ...string) (string, error) {
		if args[0] == "pr" || slices.Contains(args, "DELETE") {
			if !slices.Equal(args, []string{"pr", "ready", url, "--repo", p.target.Repo}) {
				t.Errorf("unexpected write: %v", args)
				return "", errors.New("unexpected write")
			}
			p.ready.Add(1)
			return "", p.write(ctx)
		}
		return p.gh.run(ctx, args...)
	})
	var err error
	p.auth, err = NewResumeEvidenceAuthorizer(p.cfg, client, p.recs, p.target)
	if err != nil {
		t.Fatal(err)
	}
}

func (p *unheldPromotionFixture) restart(t *testing.T) {
	t.Helper()
	reopenLegacyRecords(t, p.authEnv)
	p.useReadyClient(t)
}

func (p *unheldPromotionFixture) current(t *testing.T) store.ReviewRecord {
	t.Helper()
	r, err := p.recs.Load(p.target.PR)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (p *unheldPromotionFixture) path() string {
	return filepath.Join(filepath.Dir(p.lock.Path()), store.ReviewRecordsDirName, fmt.Sprintf("pr-%d.json", p.target.PR))
}

func (p *unheldPromotionFixture) assertRetired(t *testing.T) {
	t.Helper()
	if _, err := p.recs.Load(p.target.PR); !errors.Is(err, store.ErrReviewRecordMissing) || p.ready.Load() != 1 {
		t.Fatalf("record after promotion: %v, Ready calls: %d", err, p.ready.Load())
	}
}

func confirmUnheldApproval(t *testing.T, f *resumeReviewFixture) {
	t.Helper()
	next, err := f.auth.PublishReview(context.Background(), f.authorize(t, ResumeActionPublishReview))
	if err != nil || next.Decision.Action != ResumeActionPromote || !next.Record.HasConfirmedUnheldApproval() {
		t.Fatalf("publish approval = %+v, %v", next.Decision, err)
	}
}

func unheldReadyEvent(g *authGH, actor github.PRActor, at time.Time) {
	g.draft = false
	g.promotionEvents = append(g.promotionEvents, github.PRPromotionEvent{
		ID: "Ready_1", Type: "ReadyForReviewEvent", Actor: actor, At: at,
	})
}

func TestPromoteUnheldComposesWithPublishedApproval(t *testing.T) {
	for _, path := range []string{"absent ordinary comment", "carried repair", "resume-owned follow-up"} {
		t.Run(path, func(t *testing.T) {
			var f *resumeReviewFixture
			switch path {
			case "absent ordinary comment":
				f = newResumeReviewFixture(t, approve())
			case "carried repair":
				rl, w := ordinaryRepairedApprovalBeforeComment(t, "")
				f = resumeReviewFromOrdinary(t, rl, w, approve(), 1)
			case "resume-owned follow-up":
				k := newCkEnv(t, fixRow, 3)
				landResumedDeveloperFix(t, k)
				f = finishResumeReview(t, k, approve())
			}
			if path == "absent ordinary comment" {
				attempt, cancel := context.WithCancel(context.Background())
				defer cancel()
				f.post = func(_ context.Context, body string) error { f.land(body); cancel(); return context.Canceled }
				if _, err := f.auth.PublishReview(attempt, f.authorize(t, ResumeActionPublishReview)); !errors.Is(err, context.Canceled) {
					t.Fatalf("interrupted comment write: %v", err)
				}
				f.reopen(t)
				if err := newUnheldPromotionFixture(t, f).auth.PromoteUnheld(context.Background()); !errors.Is(err, ErrResumeRecordUnsupported) {
					t.Fatalf("pending comment eligible for Ready: %v", err)
				}
				f.reopen(t)
				if _, err := f.auth.PublishReview(context.Background(), f.authorize(t, ResumeActionPromote)); err != nil {
					t.Fatalf("confirm original comment on restart: %v", err)
				}
			} else {
				confirmUnheldApproval(t, f)
			}
			p := newUnheldPromotionFixture(t, f)
			rec := p.current(t)
			p.restart(t)
			p.write = func(ctx context.Context) error {
				data, err := os.ReadFile(p.path())
				var pending store.ReviewRecord
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(data, &pending); err != nil || pending.UnheldReadyAt == nil ||
					pending.Revision != rec.Revision+1 || !slices.Equal(pending.Effects, rec.Effects) {
					t.Fatalf("Ready ran without the exact durable intent: %+v, %v", pending, err)
				}
				if _, ok := ctx.Deadline(); !ok || ctx.Err() != nil {
					t.Fatalf("Ready needs its own active deadline: %v", ctx.Err())
				}
				p.gh.set(func(g *authGH) {
					at := promotionEventTime()
					unheldReadyEvent(g, g.viewer, at)
					addCodeownersRequest(g, at)
				})
				return errors.New("lost Ready response")
			}
			if err := p.auth.PromoteUnheld(context.Background()); err != nil {
				t.Fatal(err)
			}
			p.assertRetired(t)
			if p.posts.Load() != 1 {
				t.Fatalf("posted %d review comments", p.posts.Load())
			}
		})
	}
}

func TestPromoteUnheldRefusesInheritedApprovalAfterFailedReadySaves(t *testing.T) {
	p := newPromotionLoop(t, true, 3, &fakeReviewer{results: []*runner.ReviewResult{approve()}})
	dir := filepath.Dir(p.recordPath())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	checkout := p.checkoutHead
	p.checkoutHead = func(ctx context.Context, repo, workDir, branch string) (string, error) {
		if p.gh.verifies == 2 {
			if err := os.Rename(dir, dir+"-moved"); err != nil {
				t.Fatal(err)
			}
		}
		return checkout(ctx, repo, workDir, branch)
	}
	p.ready = func(context.Context, string, string) error {
		p.gh.readies++
		if err := os.Rename(dir+"-moved", dir); err != nil {
			t.Fatal(err)
		}
		cancel()
		return context.Canceled
	}
	if got := p.run(ctx); got != reviewCanceled || p.gh.readies != 1 {
		t.Fatalf("ordinary review = %v, Ready calls: %d", got, p.gh.readies)
	}
	f := resumeReviewFromOrdinary(t, p.recordedLoop, p.world, approve(), 0)
	az := f.authorize(t, ResumeActionPromote)
	if az.Record.Phase != store.ReviewPhaseVerdict || !az.Record.ReconciliationCandidate() ||
		len(az.Record.Effects) != 1 || az.Record.Effects[0].State != store.ReviewEffectConfirmed {
		t.Fatalf("the surviving ordinary record should look covered: %+v", az.Record)
	}
	r := newUnheldPromotionFixture(t, f)
	if err := r.auth.PromoteUnheld(context.Background()); !errors.Is(err, ErrResumeRecordUnsupported) ||
		r.ready.Load() != 0 || !reflect.DeepEqual(r.current(t), az.Record) {
		t.Fatalf("inherited approval could authorize another Ready command: %v", err)
	}
	az.Record.ResumedApproval = true
	if _, err := r.recs.Save(az.Record); !errors.Is(err, store.ErrReviewRecordInvalid) {
		t.Fatalf("an ordinary save could grant approval provenance: %v", err)
	}
}

func TestPromoteUnheldReconcilesPendingReadyOnRestart(t *testing.T) {
	for _, applied := range []bool{false, true} {
		t.Run(fmt.Sprint(applied), func(t *testing.T) {
			f := newResumeReviewFixture(t, approve())
			confirmUnheldApproval(t, f)
			p := newUnheldPromotionFixture(t, f)
			cancelCtx, cancel := context.WithCancel(context.Background())
			defer cancel()
			p.write = func(context.Context) error { cancel(); return context.Canceled }
			if err := p.auth.PromoteUnheld(cancelCtx); !errors.Is(err, context.Canceled) {
				t.Fatalf("interrupted Ready = %v", err)
			}
			pending := p.current(t)
			if pending.UnheldReadyAt == nil || p.ready.Load() != 1 {
				t.Fatalf("lost Ready intent: %+v", pending)
			}
			p.restart(t)
			snap, err := p.auth.snapshot(context.Background(), p.recs.Load, p.gh.client().FetchPRClosingEvidence)
			if err != nil {
				t.Fatal(err)
			}
			d, err := DecideResume(snap.input(p.target, p.cfg.Reviewer.EffectiveMaxRounds()))
			wantAuthRefusal(t, err, ResumeRefusedUnsettled)
			az, err := p.auth.Authorize(context.Background())
			wantAuthRefusal(t, err, ResumeRefusedUnsettled)
			if d.Action != "" || az.Decision.Action != "" {
				t.Fatalf("ordinary decision paths exposed a step for the pending Ready intent: %+v, %+v", d, az.Decision)
			}
			if err := p.auth.PromoteUnheld(context.Background()); err == nil || !reflect.DeepEqual(p.current(t), pending) {
				t.Fatalf("Draft without positive readback settled a pending attempt: %v", err)
			}
			if applied {
				p.gh.set(func(g *authGH) {
					at := pending.UnheldReadyAt.Add(-github.PRWriteTimeTolerance).Truncate(time.Second)
					unheldReadyEvent(g, g.viewer, at)
					addCodeownersRequest(g, at)
				})
				if err := p.auth.PromoteUnheld(context.Background()); err != nil {
					t.Fatalf("restart readback: %v", err)
				}
				p.assertRetired(t)
			} else if p.ready.Load() != 1 {
				t.Fatal("replayed a pending Ready")
			}
		})
	}
}

func TestPromoteUnheldRejectsInterventionBeforeApprovalPublication(t *testing.T) {
	for _, kind := range []string{
		"PullRequestReview", "ReviewDismissedEvent", "ReviewRequestedEvent", "ReviewRequestRemovedEvent", "CommentDeletedEvent",
		"human comment", "human comment edit", "unaccounted label",
	} {
		t.Run(kind, func(t *testing.T) {
			f := newResumeReviewFixture(t, approve())
			az := f.authorize(t, ResumeActionPublishReview)
			f.post = func(_ context.Context, body string) error {
				// The verdict is already durable. Record the intervention
				// before publishing the approval and give it an earlier
				// server timestamp than the posted comment.
				f.gh.set(func(g *authGH) {
					at := promotionEventTime()
					switch kind {
					case "human comment", "human comment edit":
						c := legacyComment(1, mallory, "Please wait for my review")
						c.CreatedAt = at.Add(-time.Second)
						if kind == "human comment edit" {
							c.Edited, c.LastEditedAt = true, at
						}
						g.comments = append(g.comments, c)
					case "unaccounted label":
						g.labels = append(g.labels, "triage")
						g.events = append(g.events, labelEvent("LE_triage", "triage", mallory, at))
					default:
						g.promotionEvents = append(g.promotionEvents, github.PRPromotionEvent{
							ID: "Intervention_1", Type: kind, At: at,
						})
					}
					approval := legacyComment(len(g.comments)+1, g.viewer, body)
					approval.CreatedAt = at.Add(time.Second)
					g.comments = append(g.comments, approval)
				})
				return nil
			}
			next, err := f.auth.PublishReview(context.Background(), az)
			if err != nil || next.Decision.Action != ResumeActionPromote || !next.Record.HasConfirmedUnheldApproval() {
				t.Fatalf("publish approval = %+v, %v", next.Decision, err)
			}
			p := newUnheldPromotionFixture(t, f)
			wantAuthRefusal(t, p.auth.PromoteUnheld(context.Background()), ResumeRefusedUnsettled)
			if p.ready.Load() != 0 || !reflect.DeepEqual(p.current(t), next.Record) {
				t.Fatal("intervention before publication permitted a Ready intent or call")
			}
		})
	}
}

func TestPromoteUnheldAccountsForInitialFactoryLabels(t *testing.T) {
	for name, extra := range map[string]func(*authGH, time.Time){
		"initial labels only": nil,
		"duplicate addition": func(g *authGH, at time.Time) {
			g.events = append(g.events, labelEvent("LE_double", "agent:claude", g.viewer, at))
		},
		"removed attribution": func(g *authGH, at time.Time) {
			remove := labelEvent("LE_removed", "effort:high", g.viewer, at)
			remove.Removed = true
			g.events = append(g.events, remove)
			g.labels = slices.DeleteFunc(g.labels, func(label string) bool { return label == "effort:high" })
		},
		"human attribution": func(g *authGH, _ time.Time) { g.events[1].Actor = mallory },
		"late attribution": func(g *authGH, at time.Time) {
			g.events[2].CreatedAt = at.Add(time.Second)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newResumeReviewFixture(t, approve())
			confirmUnheldApproval(t, f)
			p := newUnheldPromotionFixture(t, f)
			p.gh.set(func(g *authGH) {
				at := g.comments[0].CreatedAt
				g.labels = append(g.labels, "model:claude-opus-4-7", "effort:high")
				g.events = append(g.events,
					labelEvent("LE_agent", "agent:claude", g.viewer, at.Add(-time.Second)),
					labelEvent("LE_model", "model:claude-opus-4-7", g.viewer, at.Add(-time.Second)),
					labelEvent("LE_effort", "effort:high", g.viewer, at))
				if extra != nil {
					extra(g, at)
				}
			})
			err := p.auth.PromoteUnheld(context.Background())
			if extra == nil {
				if err != nil {
					t.Fatal(err)
				}
				p.assertRetired(t)
			} else {
				wantAuthRefusal(t, err, ResumeRefusedUnsettled)
				if p.ready.Load() != 0 || p.current(t).UnheldReadyAt != nil {
					t.Fatal("unexpected label timeline permitted Ready")
				}
			}
		})
	}
}

func TestPromoteUnheldRefusesInterventionAtFinalRead(t *testing.T) {
	for name, change := range map[string]func(*authGH){
		"head moved": func(g *authGH) { g.head = decF },
		"branch":     func(g *authGH) { g.branch = "other-branch" },
		"account":    func(g *authGH) { g.viewer, g.author = mallory, mallory },
		"claim":      func(g *authGH) { g.contenders = []int{99} },
		"closed issue": func(g *authGH) {
			g.issueState = "CLOSED"
		},
		"unknown mergeability": func(g *authGH) { g.mergeable = github.MergeableUnknown },
		"hold":                 func(g *authGH) { g.labels = append(g.labels, needsHumanReviewLabel) },
		"label ABA": func(g *authGH) {
			at := g.comments[0].CreatedAt
			add, remove := labelEvent("LE_added", automationStoppedLabel, mallory, at), labelEvent("LE_removed", automationStoppedLabel, mallory, at)
			remove.Removed = true
			g.events = append(g.events, add, remove)
		},
		"force push ABA predating approval": func(g *authGH) {
			g.promotionEvents = append(g.promotionEvents, github.PRPromotionEvent{
				ID: "FP_1", Type: "HeadRefForcePushedEvent", At: g.comments[0].CreatedAt.Add(-time.Second),
			})
		},
		"manual Ready and Draft": func(g *authGH) {
			at := g.comments[0].CreatedAt
			unheldReadyEvent(g, mallory, at)
			g.draft = true
			g.promotionEvents = append(g.promotionEvents, github.PRPromotionEvent{ID: "Draft_1", Type: "ConvertToDraftEvent", At: at})
		},
		"review": func(g *authGH) {
			g.promotionEvents = append(g.promotionEvents, github.PRPromotionEvent{
				ID: "Review_1", Type: "PullRequestReview", At: g.comments[0].CreatedAt,
			})
		},
		"edited earlier review": func(g *authGH) {
			at := g.comments[0].CreatedAt
			g.promotionEvents = append(g.promotionEvents, github.PRPromotionEvent{
				ID: "Review_1", Type: "PullRequestReview", At: at.Add(-time.Second), LastEditedAt: at,
			})
		},
		"edited approval": func(g *authGH) {
			g.comments[0].Edited, g.comments[0].LastEditedAt = true, g.comments[0].CreatedAt.Add(time.Second)
		},
		"replacement ID":   func(g *authGH) { g.comments[0].ID = "IC_replaced" },
		"replacement body": func(g *authGH) { g.comments[0].Body = "extra\n" + g.comments[0].Body },
		"partial timeline": func(g *authGH) { g.partialPromotion = true },
	} {
		t.Run(name, func(t *testing.T) {
			f := newResumeReviewFixture(t, approve())
			confirmUnheldApproval(t, f)
			p := newUnheldPromotionFixture(t, f)
			rec := p.current(t)
			beforeDispatch := p.gh.count("eligibility") + 2
			p.gh.hook = func(kind string, n int) {
				// Mutate after the initial proof. Identity and claim
				// mutations also have to be visible to the second claim read.
				if kind == "eligibility" && n == beforeDispatch {
					p.gh.set(change)
				}
			}
			if err := p.auth.PromoteUnheld(context.Background()); err == nil ||
				p.ready.Load() != 0 || !reflect.DeepEqual(p.current(t), rec) {
				t.Fatalf("intervention allowed Ready: %v, writes: %d", err, p.ready.Load())
			}
		})
	}
}

func TestPromoteUnheldRejectsUnprovenReadyReadback(t *testing.T) {
	for name, intervene := range map[string]func(*authGH){
		"wrong actor": func(g *authGH) { g.promotionEvents[0].Actor = mallory },
		"outside window": func(g *authGH) {
			g.promotionEvents[0].At = g.promotionEvents[0].At.Add(10 * time.Minute)
		},
		"no event": func(g *authGH) { g.promotionEvents = nil },
		"turned back to Draft": func(g *authGH) {
			g.draft = true
			g.promotionEvents = append(g.promotionEvents, github.PRPromotionEvent{
				ID: "Draft_1", Type: "ConvertToDraftEvent", At: g.promotionEvents[0].At,
			})
		},
		"review request before Ready in the same second": func(g *authGH) {
			addCodeownersRequest(g, g.promotionEvents[0].At)
			g.promotionEvents[0], g.promotionEvents[1] = g.promotionEvents[1], g.promotionEvents[0]
		},
		"review request without an event": func(g *authGH) {
			g.reviewRequests = []github.PRReviewer{{Type: "User", Name: "reviewer"}}
		},
		"human hold after Ready": func(g *authGH) { g.labels = append(g.labels, needsHumanReviewLabel) },
		"head moved after Ready": func(g *authGH) { g.head = decF },
	} {
		t.Run(name, func(t *testing.T) {
			f := newResumeReviewFixture(t, approve())
			confirmUnheldApproval(t, f)
			p := newUnheldPromotionFixture(t, f)
			p.write = func(context.Context) error {
				p.gh.set(func(g *authGH) { unheldReadyEvent(g, g.viewer, promotionEventTime()); intervene(g) })
				return nil
			}
			if err := p.auth.PromoteUnheld(context.Background()); err == nil {
				t.Fatal("accepted uncertain Ready")
			}
			rec := p.current(t)
			p.restart(t)
			if err := p.auth.PromoteUnheld(context.Background()); err == nil || rec.UnheldReadyAt == nil ||
				p.ready.Load() != 1 || !reflect.DeepEqual(p.current(t), rec) {
				t.Fatalf("restart dispatched or retired with uncertain evidence: %v", err)
			}
		})
	}
}

func TestPromoteUnheldGuardsRevisionAndJournal(t *testing.T) {
	for _, mode := range []string{"stale revision", "failed intent save", "failed retirement", "canceled after intent save"} {
		t.Run(mode, func(t *testing.T) {
			f := newResumeReviewFixture(t, approve())
			confirmUnheldApproval(t, f)
			p := newUnheldPromotionFixture(t, f)
			rec := p.current(t)
			dir := filepath.Dir(p.path())
			moved := false
			ctx := context.Background()
			want := store.ErrReviewRecordUnsafe
			var sent int32
			switch mode {
			case "stale revision":
				want = store.ErrReviewRecordStale
			case "failed retirement":
				sent = 1
			case "canceled after intent save":
				var cancel context.CancelFunc
				ctx, cancel = newTriggerCtx(func() bool {
					data, err := os.ReadFile(p.path())
					var r store.ReviewRecord
					return err == nil && json.Unmarshal(data, &r) == nil && r.UnheldReadyAt != nil
				}, nil)
				defer cancel()
				want = context.Canceled
			}
			p.gh.hook = func(kind string, n int) {
				if kind != "promotion-closing" {
					return
				}
				switch {
				case mode == "stale revision" && n == 1:
					if _, err := p.recs.Save(rec); err != nil {
						t.Fatal(err)
					}
				case mode == "failed intent save" && n == 2, mode == "failed retirement" && n == 3:
					if err := os.Rename(dir, dir+"-moved"); err != nil {
						t.Fatal(err)
					}
					moved = true
				}
			}
			if err := p.auth.PromoteUnheld(ctx); !errors.Is(err, want) || p.ready.Load() != sent {
				t.Fatalf("%s = %v, Ready calls: %d", mode, err, p.ready.Load())
			}
			if moved {
				if err := os.Rename(dir+"-moved", dir); err != nil {
					t.Fatal(err)
				}
			}
			p.restart(t)
			switch mode {
			case "canceled after intent save":
				if err := p.auth.PromoteUnheld(context.Background()); err == nil ||
					p.current(t).UnheldReadyAt == nil || p.ready.Load() != 0 {
					t.Fatalf("intent saved before cancellation permitted Ready: %v", err)
				}
			default:
				if err := p.auth.PromoteUnheld(context.Background()); err != nil {
					t.Fatal(err)
				}
				p.assertRetired(t)
			}
		})
	}
}

func TestPromoteUnheldConcurrentCallsSendOnce(t *testing.T) {
	f := newResumeReviewFixture(t, approve())
	confirmUnheldApproval(t, f)
	p := newUnheldPromotionFixture(t, f)
	start, result := make(chan struct{}), make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			result <- p.auth.PromoteUnheld(context.Background())
		}()
	}
	close(start)
	err1, err2 := <-result, <-result
	if err1 != nil && err2 != nil {
		t.Fatalf("neither attempt completed: %v, %v", err1, err2)
	}
	p.assertRetired(t)
}

type advancedReadyRevision struct{ *store.ReviewRecords }

func (r advancedReadyRevision) RetireUnheldReady(ctx context.Context, want store.ReviewRecord, revalidate func() error) error {
	if _, err := r.Save(want); err != nil {
		return err
	}
	return r.ReviewRecords.RetireUnheldReady(ctx, want, revalidate)
}

func TestPromoteUnheldRefusesToRetireChangedRevision(t *testing.T) {
	f := newResumeReviewFixture(t, approve())
	confirmUnheldApproval(t, f)
	p := newUnheldPromotionFixture(t, f)
	p.auth.records = advancedReadyRevision{p.recs}
	if err := p.auth.PromoteUnheld(context.Background()); !errors.Is(err, store.ErrReviewRecordStale) ||
		p.current(t).UnheldReadyAt == nil || p.ready.Load() != 1 {
		t.Fatalf("retirement of a changed record = %v", err)
	}
	p.restart(t)
	if err := p.auth.PromoteUnheld(context.Background()); err != nil {
		t.Fatal(err)
	}
	p.assertRetired(t)
}

func TestPromoteUnheldRechecksBudgetAndPredecessor(t *testing.T) {
	k := newCkEnv(t, fixRow, 3)
	landResumedDeveloperFix(t, k)
	f := finishResumeReview(t, k, approve())
	confirmUnheldApproval(t, f)
	p := newUnheldPromotionFixture(t, f)
	p.cfg.Reviewer.MaxRounds = 1
	wantAuthRefusal(t, p.auth.PromoteUnheld(context.Background()), ResumeRefusedRounds)
	p.cfg.Reviewer.MaxRounds = 3
	p.gh.set(func(g *authGH) { g.comments[0].Body += "changed findings" })
	wantAuthRefusal(t, p.auth.PromoteUnheld(context.Background()), ResumeRefusedUnsettled)
	if p.current(t).UnheldReadyAt != nil || p.ready.Load() != 0 {
		t.Fatal("invalid budget or predecessor authorized Ready")
	}
}
