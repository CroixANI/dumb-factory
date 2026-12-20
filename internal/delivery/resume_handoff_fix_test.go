package delivery

import (
	"bytes"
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

func TestResumeTechnicalFixFromOrdinaryWriter(t *testing.T) {
	ctx := context.Background()
	f := newResumeStepFixture(t)
	root := t.TempDir()
	writes := &fakeGH{initialHead: f.head}
	rl, w := newMarkedLoopAt(t, root, 3, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}},
		&fakeCoder{err: errors.New("fix failed")}, writes)
	rl.branch, rl.issue.Number = rsBranch, 97
	rl.checkpoint.branch, rl.checkpoint.issue = rl.branch, rl.issue.Number
	rl.snapshot = func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
		s, err := writes.snapshot(ctx, repo, url)
		s.HeadRefName = rsBranch
		return s, err
	}
	if got := rl.run(ctx); got != reviewEscalated || len(writes.labels) != 1 || len(writes.pushes) != 0 {
		t.Fatalf("ordinary review ended %v, labels %v, pushes %v", got, writes.labels, writes.pushes)
	}
	in := retarget(loopResume(t, rl, w, automationStoppedLabel))
	pr := in.Record.PR
	gh := newAuthGH(t, in)
	owner, records := rl.lock, rl.recs
	reopen := func() {
		t.Helper()
		if err := owner.Release(); err != nil {
			t.Fatal(err)
		}
		lock, err := store.AcquireRepoLock(root, "o", "r")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = lock.Release() })
		owner = lock
		records, err = owner.ReviewRecords()
		if err != nil {
			t.Fatal(err)
		}
	}
	reopen()
	authorize := func(head string) (*ResumeEvidenceAuthorizer, ResumeAuthorization, error) {
		t.Helper()
		a, err := NewResumeEvidenceAuthorizer(f.step.Config, gh.client(), records, ResumeTarget{Repo: "o/r", PR: pr, Head: head})
		if err != nil {
			t.Fatal(err)
		}
		az, err := a.Authorize(ctx)
		return a, az, err
	}
	useFix := func() ResumeDecision {
		t.Helper()
		a, az, err := authorize(f.head)
		if err != nil || az.Decision.Action != ResumeActionFix || az.Decision.Handoff == nil {
			t.Fatalf("fix authorization = %+v, %v", az.Decision, err)
		}
		cp, err := a.RecordCheckpoint(az)
		if err != nil {
			t.Fatal(err)
		}
		f.in, err = a.StepInput(az, cp)
		if err != nil {
			t.Fatal(err)
		}
		return az.Decision
	}
	d := useFix()
	binding := store.ReviewResumeHandoff{EscalationCommentID: d.Handoff.EscalationCommentID, LabelEventID: d.Handoff.LabelEventID}

	f.step.WaitProvider = nil
	f.coderDoes(func(call int, _, dir string) (*runner.CoderResult, error) {
		started := loadRecord(t, records, pr)
		if b := started.ResumeHandoff; b == nil || *b != binding || started.Phase != store.ReviewPhaseFix ||
			started.Revision != in.Record.Revision+1 || !slices.Equal(started.Effects, in.Record.Effects) {
			t.Fatalf("started record = %+v", started)
		}
		if call == 1 {
			return nil, quotaErr(time.Time{})
		}
		commitFix(t, dir, "fix.txt")
		return fixSuccess()
	})
	wantOutcome(t, f.run(ctx), ResumeStepPaused, ResumeStepQuota)
	reopen()
	if again := useFix(); !sameResumeStep(d, again) {
		t.Fatalf("decision after the pause = %+v", again)
	}
	res := f.run(ctx)
	wantOutcome(t, res, ResumeStepDone, "")
	after := loadRecord(t, records, pr)
	if b := after.ResumeHandoff; b == nil || *b != binding || after.Phase != store.ReviewPhasePush ||
		after.Revision != in.Record.Revision+2 || after.FixSHA != res.FixSHA || len(after.Effects) != 4 ||
		!slices.Equal(after.Effects[:3], in.Record.Effects) ||
		after.Effects[3] != pushEffect(1, f.head, res.FixSHA, store.ReviewEffectPending) {
		t.Fatalf("finished record = %+v", after)
	}
	if got := gitFixture(t, f.clone, "rev-parse", res.PreservedRef); got != res.FixSHA {
		t.Fatalf("preserved commit = %s, want %s", got, res.FixSHA)
	}
	f.assertNothingPublished()
	reopen()

	_, readyToPush, err := authorize(f.head)
	if d := readyToPush.Decision; err != nil || d.Action != ResumeActionPushFix || d.Round != 1 || d.HeadSHA != f.head ||
		d.FixSHA != res.FixSHA || !reflect.DeepEqual(d.Handoff, f.in.Decision.Handoff) {
		t.Fatalf("authorization on the original head = %+v, %v", d, err)
	}
	pushInput := f.in
	pushInput.Decision = readyToPush.Decision
	wantOutcome(t, f.step.Run(ctx, pushInput), ResumeStepRefused, ResumeStepInvalid)
	if f.coder.calls() != 2 || f.reviewer.calls != 0 {
		t.Fatalf("coder calls = %d, reviewer calls = %d", f.coder.calls(), f.reviewer.calls)
	}
	// A pending push remains unsettled to the standalone proof, and an
	// otherwise identical ordinary intent cannot borrow the resume binding.
	_, err = ProveTechnicalHandoff(HandoffInput{Candidate: in.Candidate, History: in.History, Record: &after, Label: automationStoppedLabel})
	if !hasHandoffCode(err, HandoffRefusedRecord) {
		t.Fatalf("standalone proof accepted a pending push: %v", err)
	}
	unbound := in
	unbound.Record = after
	unbound.Record.ResumeHandoff = nil
	_, err = DecideResume(unbound)
	wantAuthRefusal(t, err, ResumeRefusedHandoff)

	// Only the fake GitHub read changes. A different head, even a plausible
	// descendant, has no recorded intent.
	gh.set(func(g *authGH) { g.head = decF })
	_, _, err = authorize(decF)
	wantAuthRefusal(t, err, ResumeRefusedForeign)
	gh.set(func(g *authGH) { g.head = res.FixSHA })
	a, next, err := authorize(res.FixSHA)
	if d := next.Decision; err != nil || d.Action != ResumeActionReview || d.Round != 2 || d.HeadSHA != res.FixSHA ||
		!reflect.DeepEqual(d.Handoff, f.in.Decision.Handoff) {
		t.Fatalf("authorization on the landed fix = %+v, %v", d, err)
	}
	if _, err := a.RecordCheckpoint(next); !errors.Is(err, ErrResumeRecordUnsupported) {
		t.Fatalf("next round checkpoint = %v", err)
	}
	if got := loadRecord(t, records, pr); !reflect.DeepEqual(got, after) {
		t.Fatal("restart or refused round transfer changed the record")
	}

	for _, tc := range []struct {
		name   string
		mutate func(*authGH)
		code   ResumeRefusalCode
	}{
		{"substituted label event", func(g *authGH) { g.events[0].ID = "LE_other" }, ResumeRefusedHandoff},
		{"substituted escalation comment", func(g *authGH) { g.comments[1].ID = "IC_other" }, ResumeRefusedHandoff},
		{"missing label event", func(g *authGH) { g.events = nil }, ResumeRefusedHandoff},
		{"missing hold label", func(g *authGH) { g.labels = []string{"agent:claude"} }, ResumeRefusedHandoff},
		{"missing review comment", func(g *authGH) { g.comments = g.comments[1:] }, ResumeRefusedUnsettled},
		{"new hold event", func(g *authGH) {
			e := g.events[0]
			e.ID, e.Removed, e.CreatedAt = "LE_removed", true, e.CreatedAt.Add(time.Second)
			g.events = append(g.events, e)
		}, ResumeRefusedHandoff},
		{"human hold", func(g *authGH) { g.labels = append(g.labels, needsHumanReviewLabel) }, ResumeRefusedAutomationStopped},
		{"later comment", func(g *authGH) {
			c := g.comments[1]
			c.ID, c.Body, c.Author, c.CreatedAt = "IC_later", "stop", mallory, c.CreatedAt.Add(time.Second)
			g.comments = append(g.comments, c)
		}, ResumeRefusedHandoff},
		{"later edit", func(g *authGH) {
			g.comments[0].Edited, g.comments[0].LastEditedAt = true, g.events[0].CreatedAt
		}, ResumeRefusedHandoff},
		{"competing claim", func(g *authGH) { g.contenders = []int{56} }, ResumeRefusedClaim},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := newAuthGH(t, in)
			bad.comments, bad.events = slices.Clone(bad.comments), slices.Clone(bad.events)
			tc.mutate(bad)
			for _, head := range []string{f.head, res.FixSHA} {
				bad.head = head
				a, err := NewResumeEvidenceAuthorizer(f.step.Config, bad.client(), records, ResumeTarget{Repo: "o/r", PR: pr, Head: head})
				if err != nil {
					t.Fatal(err)
				}
				_, err = a.Authorize(ctx)
				wantAuthRefusal(t, err, tc.code)
			}
		})
	}
}

func TestResumeTechnicalFixAdoptionCheckpoints(t *testing.T) {
	heldVerdict := inputAt(store.ReviewPhaseVerdict, store.ReviewVerdictRequestChanges, fixFailed)
	for _, stage := range []string{"adoption", "result"} {
		for _, problem := range []string{"cancellation", "CAS"} {
			t.Run(stage+"/"+problem, func(t *testing.T) {
				k := newCkEnv(t, heldVerdict, 0)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				var winner store.ReviewRecord
				flaky := &flakyRecords{ResumeRecordStore: k.e.recs}
				flaky.afterLoad = func(n int) {
					if (n == 1) != (stage == "adoption") {
						return
					}
					if problem == "cancellation" {
						cancel()
						return
					}
					var err error
					winner, err = k.e.recs.Save(k.record())
					if err != nil {
						t.Fatal(err)
					}
				}
				cp, err := NewResumeRecordCheckpoint(flaky, k.az, k.e.auth.Revalidate)
				if err != nil {
					t.Fatal(err)
				}
				k.f.in.Checkpoint = cp
				commitFixOnce(t, k.f)
				res := k.f.run(ctx)
				rec := k.record()
				switch {
				case problem == "cancellation":
					wantOutcome(t, res, ResumeStepCanceled, ResumeStepStopRequested)
					if !errors.Is(res.Err, context.Canceled) {
						t.Fatal(res.Err)
					}
				case stage == "adoption":
					wantOutcome(t, res, ResumeStepRefused, ResumeStepCheckpoint)
				default:
					wantOutcome(t, res, ResumeStepFailed, ResumeStepCheckpoint)
				}
				if problem == "CAS" && (!errors.Is(res.Err, store.ErrReviewRecordStale) || !reflect.DeepEqual(rec, winner)) {
					t.Fatalf("the competing save was lost: %v, %+v", res.Err, rec)
				}
				if stage == "adoption" {
					if rec.ResumeHandoff != nil || rec.Phase != store.ReviewPhaseVerdict || k.f.coder.calls() != 0 {
						t.Fatalf("record after failed adoption = %+v, coder calls = %d", rec, k.f.coder.calls())
					}
					return
				}
				if rec.ResumeHandoff == nil || rec.Phase != store.ReviewPhaseFix || rec.FixSHA != "" ||
					res.PreservedRef == "" || gitFixture(t, k.f.clone, "rev-parse", res.PreservedRef) != res.FixSHA {
					t.Fatalf("record or retained fix after failed result save = %+v, %+v", rec, res)
				}
				before := recordBytes(t, k.e)
				k.authorize()
				wantOutcome(t, k.f.run(context.Background()), ResumeStepRefused, ResumeStepCheckout)
				if k.f.coder.calls() != 1 || !bytes.Equal(before, recordBytes(t, k.e)) {
					t.Fatal("retry after a failed result save ran the coder or changed the record")
				}
				k.f.assertNothingPublished()
			})
		}
	}
}
