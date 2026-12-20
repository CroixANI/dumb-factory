package delivery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

func legacy116Row(_ *testing.T, head string) ResumeInput {
	in := legacyResume(handoff116())
	moveHead(&in, head)
	in.History.Comments[0].Body = strings.Replace(legacy116Review, legacySHA(0), head, 1)
	return retarget(in)
}

func TestResumeAdoptsLegacy116AndSavesTheExactFix(t *testing.T) {
	k := newCkEnv(t, legacy116Row, 2)
	if _, err := k.e.recs.Load(handoffPR); !errors.Is(err, store.ErrReviewRecordMissing) {
		t.Fatalf("record before StepStarted: %v", err)
	}
	var started store.ReviewRecord
	k.f.coderDoes(func(_ int, prompt, dir string) (*runner.CoderResult, error) {
		started = k.record()
		if !strings.Contains(prompt, "Close the response body on every path.") || !strings.Contains(prompt, "1/2") ||
			gitFixture(t, dir, "rev-parse", "HEAD") != k.f.head {
			t.Fatal("Developer received the wrong prompt or checked-out head")
		}
		d, err := k.e.auth.Revalidate(context.Background())
		if err != nil || !sameResumeStep(k.az.Decision, d) {
			t.Fatalf("revalidation after adoption = %+v, %v", d, err)
		}
		commitFix(t, dir, "fix.txt")
		return fixSuccess()
	})
	res := k.f.run(context.Background())
	wantOutcome(t, res, ResumeStepDone, "")
	original := legacy116Row(t, k.f.head)
	b := started.ResumeHandoff
	if started.Revision != 1 || started.Phase != store.ReviewPhaseFix || started.Repository != "o/r" ||
		started.PR != 116 || started.Issue != 97 || started.Branch != rsBranch || started.HeadSHA != k.f.head ||
		started.Round != 1 || started.MaxRounds != 3 || started.Coverage != store.ReviewCoverageNone ||
		started.Escalation != nil || len(started.Effects) != 0 || !reflect.DeepEqual(reviewResult(started.Verdict), k.az.Decision.Review) ||
		len(started.Verdict.Findings) != 5 || started.Verdict.Provider != "antigravity" ||
		b == nil || b.EscalationCommentID != "IC_2" || b.LabelEventID != "LE_1" || b.LegacyFix == nil ||
		*b.LegacyFix != (store.ReviewResumeLegacyFix{
			Label: needsHumanReviewLabel, ReviewCommentID: "IC_1",
			ReviewBodySHA256:     reviewBodyDigest(original.History.Comments[0].Body),
			EscalationBodySHA256: reviewBodyDigest(original.History.Comments[1].Body),
		}) {
		t.Fatalf("record at Developer dispatch = %+v, handoff = %+v", started, b)
	}
	after := k.record()
	wantKept(t, started, after)
	if after.Phase != store.ReviewPhasePush || after.FixSHA != res.FixSHA ||
		!reflect.DeepEqual(after.ResumeHandoff, b) || !reflect.DeepEqual(after.Verdict, started.Verdict) ||
		!reflect.DeepEqual(after.Effects, []store.ReviewEffect{pushEffect(1, k.f.head, res.FixSHA, store.ReviewEffectAbsent)}) {
		t.Fatalf("record after StepDone = %+v", after)
	}
	if got := gitFixture(t, k.f.clone, "rev-parse", res.PreservedRef); got != res.FixSHA {
		t.Fatalf("preserved ref = %s, want %s", got, res.FixSHA)
	}
	if got := gitFixture(t, k.f.clone, "show", res.FixSHA+":"+fixtureTasks); !strings.Contains(got, "- [x] 1.1 Done") {
		t.Fatal("the fix lost a completed OpenSpec task")
	}
	k.f.assertNothingPublished()
	if d := k.decideAgain(); d.Action != ResumeActionPushFix || d.FixSHA != res.FixSHA || d.HeadSHA != started.HeadSHA || d.Round != 1 || d.MaxRounds != 2 {
		t.Fatalf("original head decided %+v", d)
	}

	// Simulate remote heads in fake gh. Only the exact saved fix unlocks the
	// decision for the next round, and its selection leaves the push proof intact.
	for _, sha := range []string{decB, res.FixSHA} {
		k.f.head = sha
		k.e.gh.set(func(g *authGH) { g.head = sha })
		if sha != res.FixSHA {
			_, err := k.tryDecide()
			wantAuthRefusal(t, err, ResumeRefusedForeign)
			continue
		}
		a, err := NewResumeEvidenceAuthorizer(k.e.cfg, k.e.gh.client(), k.e.recs, ResumeTarget{Repo: "o/r", PR: handoffPR, Head: sha})
		if err != nil {
			t.Fatal(err)
		}
		az, err := a.Authorize(context.Background())
		d := az.Decision
		if err != nil || d.Action != ResumeActionReview || d.HeadSHA != res.FixSHA || d.Round != 2 || d.MaxRounds != 2 ||
			d.RecordedMax != 3 || d.Handoff == nil || d.Handoff.HeadSHA != started.HeadSHA || d.Handoff.LabelEventID != b.LabelEventID {
			t.Fatalf("exact landed fix decided %+v, %v", d, err)
		}
		if _, err := a.RecordCheckpoint(az); !errors.Is(err, ErrResumeRecordUnsupported) {
			t.Fatalf("legacy next round without Git readback = %v", err)
		}
	}
	k.e.cfg.Reviewer.MaxRounds = 1
	if d, err := k.tryDecide(); err == nil {
		t.Fatalf("exhausted budget decided %+v", d)
	}
	k.e.cfg.Reviewer.MaxRounds = 2
	k.e.gh.set(func(g *authGH) { g.events[0].ID = "LE_other" })
	_, err := k.tryDecide()
	wantAuthRefusal(t, err, ResumeRefusedHandoff)
	if !reflect.DeepEqual(k.record(), after) || k.f.coder.calls() != 1 || k.f.reviewer.calls != 0 {
		t.Fatal("selecting a continuation changed the record or ran a harness")
	}
}

func TestResumeLegacyFixRestartsAfterQuota(t *testing.T) {
	row := func(_ *testing.T, head string) ResumeInput { return authLegacy(head, rsBranch, 97) }
	k := newCkEnv(t, row, 0)
	k.f.step.WaitProvider = nil
	k.f.coderDoes(func(int, string, string) (*runner.CoderResult, error) { return nil, quotaErr(time.Time{}) })
	wantOutcome(t, k.f.run(context.Background()), ResumeStepPaused, ResumeStepQuota)
	started, first := k.record(), k.az.Decision
	reopenLegacyRecords(t, k.e)
	k.authorize()
	if !sameResumeStep(first, k.az.Decision) || !reflect.DeepEqual(k.az.Record, started) {
		t.Fatalf("restart decision = %+v, record = %+v", k.az.Decision, k.az.Record)
	}
	commitFixOnce(t, k.f)
	res := k.f.run(context.Background())
	wantOutcome(t, res, ResumeStepDone, "")
	if rec := k.record(); rec.Revision != 2 || rec.FixSHA != res.FixSHA {
		t.Fatalf("record after finishing the resumed fix = %+v", rec)
	}
	k.f.assertNothingPublished()
}

func reopenLegacyRecords(t *testing.T, e *authEnv) {
	t.Helper()
	state := filepath.Join(filepath.Dir(e.lock.Path()), "..", "..", "..")
	if err := e.lock.Release(); err != nil {
		t.Fatal(err)
	}
	lock, err := store.AcquireRepoLock(state, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Release() })
	e.lock = lock
	e.recs, err = lock.ReviewRecords()
	if err != nil {
		t.Fatal(err)
	}
}

func TestResumeLegacyAdoptionRevalidatesBeforeCreate(t *testing.T) {
	for name, tc := range map[string]struct {
		change  func(*authGH)
		cancel  bool
		outcome ResumeStepOutcome
		reason  ResumeStepReason
	}{
		"hold reapplied": {change: func(g *authGH) { g.events[0].ID = "LE_2" }, outcome: ResumeStepRefused, reason: ResumeStepCheckpoint},
		"exact bytes changed": {change: func(g *authGH) {
			g.comments[0].Body = strings.TrimSuffix(g.comments[0].Body, "\n")
		}, outcome: ResumeStepRefused, reason: ResumeStepCheckpoint},
		"canceled while checking": {cancel: true, outcome: ResumeStepCanceled, reason: ResumeStepStopRequested},
	} {
		t.Run(name, func(t *testing.T) {
			k := newCkEnv(t, legacy116Row, 0)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			// Initial authorization and Run's first revalidation both see the
			// original pair. Change the third read, inside StepStarted.
			k.e.gh.hook = func(kind string, n int) {
				if kind == "history" && n == 3 && tc.change != nil {
					k.e.gh.set(tc.change)
				}
				if kind == "closing" && n == 3 && tc.cancel {
					cancel()
				}
			}
			wantOutcome(t, k.f.run(ctx), tc.outcome, tc.reason)
			if _, err := k.e.recs.Load(handoffPR); !errors.Is(err, store.ErrReviewRecordMissing) || k.f.coder.calls() != 0 {
				t.Fatalf("record load = %v, coder calls = %d", err, k.f.coder.calls())
			}
		})
	}
}

func TestResumeLegacyAdoptionKeepsRacingRecord(t *testing.T) {
	for kind, wantErr := range map[string]error{
		"ordinary": store.ErrReviewRecordStale, "adopted": store.ErrReviewRecordStale,
		"corrupt": store.ErrReviewRecordCorrupt, "foreign": store.ErrReviewRecordIdentity,
	} {
		t.Run(kind, func(t *testing.T) {
			k := newCkEnv(t, legacy116Row, 0)
			other, err := k.e.auth.RecordCheckpoint(k.az)
			if err != nil {
				t.Fatal(err)
			}
			var winner []byte
			k.e.gh.hook = func(call string, n int) {
				if call != "closing" || n != 3 {
					return
				}
				// This is after the authorizer read the missing record.
				rec := reviewRow(t, k.f.head).Record
				switch kind {
				case "ordinary":
					rec.Revision = 0
					if _, err := k.e.recs.Save(rec); err != nil {
						t.Fatal(err)
					}
				case "adopted":
					if err := other.StepStarted(context.Background(), k.az.Decision); err != nil {
						t.Fatal(err)
					}
				case "corrupt":
					if err := os.WriteFile(recordPath(k.e), []byte("{"), 0o600); err != nil {
						t.Fatal(err)
					}
				case "foreign":
					rec.Repository, rec.SchemaVersion = "another/repo", store.ReviewRecordSchemaVersion
					data, err := json.Marshal(rec)
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(recordPath(k.e), data, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				winner = recordBytes(t, k.e)
			}
			res := k.f.run(context.Background())
			wantOutcome(t, res, ResumeStepRefused, ResumeStepCheckpoint)
			if !errors.Is(res.Err, wantErr) || k.f.coder.calls() != 0 || !bytes.Equal(winner, recordBytes(t, k.e)) {
				t.Fatalf("adoption modified %s record or ran the coder: %v", kind, res.Err)
			}
			if kind == "adopted" {
				if d := k.decideAgain(); !sameResumeStep(k.az.Decision, d) {
					t.Fatalf("the winning adoption changed the step: %+v", d)
				}
			} else {
				_, err := k.tryDecide()
				wantAuthRefusal(t, err, map[string]ResumeRefusalCode{"ordinary": ResumeRefusedHandoff, "corrupt": ResumeRefusedRecord, "foreign": ResumeRefusedRecord}[kind])
			}
		})
	}
}

func TestResumeLegacyFixCanceledBeforeStepDoneKeepsTheCommit(t *testing.T) {
	k := newCkEnv(t, legacy116Row, 0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	commitFixOnce(t, k.f)
	k.e.gh.hook = func(kind string, n int) {
		if kind == "closing" && n == 6 { // StepDone, after the fix ref is saved
			cancel()
		}
	}
	res := k.f.run(ctx)
	wantOutcome(t, res, ResumeStepCanceled, ResumeStepStopRequested)
	if rec := k.record(); rec.Revision != 1 || rec.Phase != store.ReviewPhaseFix || len(rec.Effects) != 0 {
		t.Fatalf("cancellation saved a result: %+v", rec)
	}
	if res.PreservedRef == "" || gitFixture(t, k.f.clone, "rev-parse", res.PreservedRef) != res.FixSHA {
		t.Fatal("cancellation lost the exact preserved fix")
	}
	k.authorize()
	wantOutcome(t, k.f.run(context.Background()), ResumeStepRefused, ResumeStepCheckout)
	if k.f.coder.calls() != 1 {
		t.Fatal("the Developer reran on a local branch with an uncheckpointed fix")
	}
	k.f.assertNothingPublished()
}

func TestResumeLegacyFixRequiresOriginalEvidenceAfterAdoption(t *testing.T) {
	k := newCkEnv(t, legacy116Row, 0)
	if err := k.cp.StepStarted(context.Background(), k.az.Decision); err != nil {
		t.Fatal(err)
	}
	before := recordBytes(t, k.e)
	orig := legacy116Row(t, k.f.head)
	for name, change := range map[string]func(*authGH){
		"review reposted":     func(g *authGH) { g.comments[0].ID = "IC_reposted" },
		"escalation reposted": func(g *authGH) { g.comments[1].ID = "IC_reposted" },
		"escalation changed":  func(g *authGH) { g.comments[1].Body = strings.TrimSuffix(g.comments[1].Body, "\n") },
		"edited review":       func(g *authGH) { g.comments[0].Edited, g.comments[0].LastEditedAt = true, g.events[0].CreatedAt },
		"event replaced":      func(g *authGH) { g.events[0].ID = "LE_new" },
		"label reapplied": func(g *authGH) {
			detach := labelEvent("LE_2", needsHumanReviewLabel, g.viewer, g.events[0].CreatedAt.Add(time.Second))
			detach.Removed = true
			g.events = append(g.events, detach, labelEvent("LE_3", needsHumanReviewLabel, g.viewer, detach.CreatedAt.Add(time.Second)))
		},
		"label removed": func(g *authGH) { g.labels = []string{"agent:claude"} },
		"another hold":  func(g *authGH) { g.labels = append(g.labels, automationStoppedLabel) },
		"intervention":  func(g *authGH) { g.comments = append(g.comments, legacyComment(9, handoffMe, "Stop here.")) },
		"another issue": func(g *authGH) { g.refs, g.issue = []int{98}, 98 },
	} {
		t.Run(name, func(t *testing.T) {
			k.e.gh.set(func(g *authGH) {
				g.labels = append([]string(nil), orig.Candidate.Evidence.Labels...)
				g.comments = append([]github.PRComment(nil), orig.History.Comments...)
				g.events = append([]github.PRLabelEvent(nil), orig.History.LabelEvents...)
				g.issue, g.refs = 97, []int{97}
				change(g)
			})
			if d, err := k.tryDecide(); err == nil {
				t.Fatalf("changed evidence still decided %+v", d)
			}
			if !bytes.Equal(before, recordBytes(t, k.e)) {
				t.Fatal("refusal changed the adopted record")
			}
		})
	}
}
