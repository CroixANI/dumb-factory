package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

type resumeExecutionFixture struct {
	*authEnv
	work     *resumeStepFixture
	label    string
	effects  []string
	bodies   []string
	onEffect func(string)
	skipPost bool
}

func newResumeExecutionFixture(t *testing.T, row func(*testing.T, string) ResumeInput, label string) *resumeExecutionFixture {
	t.Helper()
	work := newResumeStepFixture(t)
	work.step.Config.Reviewer.MaxRounds = 2
	e := newAuthEnv(t, row(t, work.head))
	e.cfg = work.step.Config
	f := &resumeExecutionFixture{authEnv: e, work: work, label: label, onEffect: func(string) {}}
	useResumePushTransport(t, work)
	work.step.Git = func(ctx context.Context, dir string, args ...string) (string, error) {
		out, err := hostcmd.Git(ctx, dir, args...)
		if err == nil && isFixturePush(args) {
			head := work.remoteHead()
			f.gh.set(func(g *authGH) { g.head = head })
			f.effect("push")
		}
		return out, err
	}
	work.coderDoes(func(round int, prompt, dir string) (*runner.CoderResult, error) {
		rec := f.record()
		budget := fmt.Sprintf("%d/%d", round, f.cfg.Reviewer.EffectiveMaxRounds())
		if rec.Phase != store.ReviewPhaseFix || rec.Round != round || rec.MaxRounds != 3 ||
			gitFixture(t, dir, "rev-parse", "HEAD") != rec.HeadSHA || rec.HeadSHA != work.remoteHead() || !strings.Contains(prompt, budget) {
			t.Fatalf("Developer started at the wrong round or head: %+v", rec)
		}
		if len(rec.Effects) != 0 && rec.Effects[0].State != store.ReviewEffectConfirmed {
			t.Fatal("Developer started before the review comment was confirmed")
		}
		commitFix(t, dir, fmt.Sprintf("resume-fix-%d.txt", round))
		return fixSuccess()
	})
	work.reviewer.results = []*runner.ReviewResult{approve()}
	work.reviewer.onCall = func() {
		rec := f.record()
		if rec.Phase != store.ReviewPhaseReview || rec.Round != work.reviewer.calls+1 || rec.HeadSHA == work.head || rec.HeadSHA != work.remoteHead() {
			t.Fatalf("reviewer started before the landed fix was checkpointed: %+v", rec)
		}
	}
	return f
}

func (f *resumeExecutionFixture) record() store.ReviewRecord {
	f.t.Helper()
	rec, err := f.recs.Load(handoffPR)
	if err != nil {
		f.t.Fatal(err)
	}
	return rec
}

func (f *resumeExecutionFixture) effect(kind string) {
	f.effects = append(f.effects, kind)
	f.onEffect(kind)
}

func (f *resumeExecutionFixture) run(ctx context.Context, head string) (ResumeResult, error) {
	f.t.Helper()
	client := github.NewClient(f.runGH)
	a, err := NewResumeEvidenceAuthorizer(f.cfg, client, f.recs, ResumeTarget{Repo: "o/r", PR: handoffPR, Head: head})
	if err != nil {
		f.t.Fatal(err)
	}
	return runResume(ctx, a, f.work.step)
}

func (f *resumeExecutionFixture) runGH(ctx context.Context, args ...string) (string, error) {
	switch {
	case len(args) == 7 && slices.Equal(args[:2], []string{"pr", "comment"}):
		f.post(args[6])
	case slices.Equal(args, []string{"label", "list", "--repo", "o/r", "--search", automationStoppedLabel, "--json", "name", "--limit", "1000"}):
		return `[{"name":"automation-stopped"}]`, nil
	case slices.Equal(args, []string{"pr", "edit", rsPR, "--repo", "o/r", "--add-label", automationStoppedLabel}):
		f.gh.set(func(g *authGH) {
			g.labels = append(g.labels, automationStoppedLabel)
			at := g.comments[len(g.comments)-1].CreatedAt.Add(time.Second)
			g.events = append(g.events, labelEvent("LE_suggestions", automationStoppedLabel, g.viewer, at))
		})
		f.effect("label")
	case slices.Equal(args, []string{"api", "--hostname", "github.com", "--method", "DELETE", "repos/o/r/issues/116/labels/" + f.label}):
		f.gh.set(func(g *authGH) {
			g.labels = slices.DeleteFunc(g.labels, func(l string) bool { return l == f.label })
			g.events = append(g.events, github.PRLabelEvent{ID: "LE_removed", Label: f.label, Removed: true, Actor: g.viewer, CreatedAt: promotionEventTime()})
		})
		f.effect("remove")
	case slices.Equal(args, []string{"pr", "ready", rsPR, "--repo", "o/r"}):
		f.gh.set(func(g *authGH) {
			g.draft = false
			g.promotionEvents = append(g.promotionEvents, github.PRPromotionEvent{
				ID: "Ready_1", Type: "ReadyForReviewEvent", Actor: g.viewer, At: promotionEventTime(),
			})
		})
		f.effect("ready")
	case len(args) > 0 && (args[0] == "pr" || slices.Contains(args, "DELETE")):
		f.t.Fatalf("unexpected GitHub mutation: %v", args)
	default:
		return f.gh.run(ctx, args...)
	}
	return "", ctx.Err()
}

func (f *resumeExecutionFixture) post(body string) {
	f.bodies = append(f.bodies, body)
	if !f.skipPost {
		f.gh.set(func(g *authGH) {
			at := handoffAt
			for _, c := range g.comments {
				at = laterTime(at, c.CreatedAt)
			}
			for _, e := range g.events {
				at = laterTime(at, e.CreatedAt)
			}
			comment := legacyComment(len(g.comments)+1, g.viewer, body)
			comment.CreatedAt = at.Add(time.Second)
			comment.URL = fmt.Sprintf("%s#issuecomment-%d", rsPR, len(g.comments)+1)
			g.comments = append(g.comments, comment)
		})
	}
	if strings.Contains(body, string(suggestionOnlyVerdict)) {
		f.effect("handoff")
	} else {
		f.effect("comment")
	}
}

func laterTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return b
	}
	return a
}

func (f *resumeExecutionFixture) interrupt(t *testing.T, effect, head string) ResumeResult {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.onEffect = func(kind string) {
		if kind == effect {
			cancel()
		}
	}
	result, err := f.run(ctx, head)
	if !errors.Is(err, context.Canceled) || len(f.effects) == 0 || f.effects[len(f.effects)-1] != effect {
		t.Fatalf("interrupt after %s: effects = %v, result = %+v, error = %v", effect, f.effects, result, err)
	}
	reopenLegacyRecords(t, f.authEnv)
	f.onEffect = func(string) {}
	return result
}

func (f *resumeExecutionFixture) verifyReady(t *testing.T, result ResumeResult, approvalRound, coderCalls int, wantEffects ...string) {
	t.Helper()
	head := f.work.remoteHead()
	if result.Target != (ResumeTarget{Repo: "o/r", PR: 116, Head: head}) || result.PRURL != rsPR ||
		result.Branch != rsBranch || result.Issue != 97 || f.gh.draft || f.gh.state != "OPEN" ||
		f.work.coder.calls() != coderCalls || f.work.reviewer.calls != approvalRound-1 || !slices.Equal(f.effects, wantEffects) {
		t.Fatalf("Ready result = %+v, effects = %v, developer = %d, reviewer = %d", result, f.effects, f.work.coder.calls(), f.work.reviewer.calls)
	}
	if _, err := f.recs.Load(handoffPR); !errors.Is(err, store.ErrReviewRecordMissing) {
		t.Fatalf("record after Ready: %v", err)
	}
	if _, err := f.run(context.Background(), head); err == nil || !slices.Equal(f.effects, wantEffects) {
		t.Fatalf("repeat after Ready: effects = %v, error = %v", f.effects, err)
	}
	body := f.bodies[len(f.bodies)-1]
	if !strings.Contains(body, fmt.Sprintf("Automated review — round %d/3", approvalRound)) || !strings.Contains(body, head) {
		t.Fatalf("published approval lacks the original budget or landed head: %s", body)
	}
}

func TestRunResumeLegacy116ThroughReady(t *testing.T) {
	f := newResumeExecutionFixture(t, legacy116Row, needsHumanReviewLabel)
	f.gh.labels = append(f.gh.labels, "keep-me")
	f.work.coderDoes(func(n int, prompt, dir string) (*runner.CoderResult, error) {
		if !strings.Contains(prompt, "Close the response body on every path.") {
			t.Fatal("Developer did not receive the original #116 finding")
		}
		if n == 1 {
			return nil, quotaErr(time.Time{})
		}
		commitFix(t, dir, "resume-fix.txt")
		return fixSuccess()
	})
	result, err := f.run(context.Background(), f.work.head)
	if err != nil {
		t.Fatal(err)
	}
	if f.work.waits != 1 || f.work.coder.calls() != 2 || slices.Contains(f.gh.labels, f.label) ||
		!slices.Contains(f.gh.labels, "keep-me") || len(f.gh.comments) != 3 {
		t.Fatalf("quota or legacy cleanup: waits = %d, calls = %d, labels = %v, comments = %d",
			f.work.waits, f.work.coder.calls(), f.gh.labels, len(f.gh.comments))
	}
	f.verifyReady(t, result, 2, 2, "push", "comment", "remove", "ready")
}

func TestRunResumeLegacy116RestartsEveryEffect(t *testing.T) {
	f := newResumeExecutionFixture(t, legacy116Row, needsHumanReviewLabel)
	first := f.interrupt(t, "push", f.work.head)
	head := f.work.remoteHead()
	if first.Target.Head != f.work.head || f.record().Effects[0].State != store.ReviewEffectPending || f.work.reviewer.calls != 0 {
		t.Fatal("unconfirmed push advanced the bound target or dispatched review")
	}
	f.gh.head = f.work.head
	_, err := f.run(context.Background(), f.work.head)
	wantAuthRefusal(t, err, ResumeRefusedUnsettled)
	f.gh.head = head
	_, err = f.run(context.Background(), f.work.head)
	wantAuthRefusal(t, err, ResumeRefusedHeadChanged)

	f.interrupt(t, "comment", head)
	if rec := f.record(); rec.Effects[0].State != store.ReviewEffectPending || rec.LegacyPromotion != nil {
		t.Fatal("unconfirmed approval allowed cleanup")
	}
	f.interrupt(t, "remove", head)
	if p := f.record().LegacyPromotion; p == nil || p.RemovalEventID != "" || p.ReadyAt != nil {
		t.Fatalf("unfinished removal = %+v", p)
	}
	f.wantPromotionPreflight(t, head)
	f.interrupt(t, "ready", head)
	if p := f.record().LegacyPromotion; p == nil || p.RemovalEventID != "LE_removed" || p.ReadyAt == nil {
		t.Fatalf("unfinished Ready = %+v", p)
	}
	f.wantPromotionPreflight(t, head)
	result, err := f.run(context.Background(), head)
	if err != nil {
		t.Fatal(err)
	}
	f.verifyReady(t, result, 2, 1, "push", "comment", "remove", "ready")
}

func ordinaryUndispatchedReview(t *testing.T, head string) ResumeInput {
	in := verdictRow(t, head)
	in.History.Comments = nil
	in.Record.Effects[0].State = store.ReviewEffectAbsent
	in.Record.Effects[0].CommentID = ""
	return in
}

func TestRunResumeOrdinaryPendingCommentAndReady(t *testing.T) {
	f := newResumeExecutionFixture(t, ordinaryUndispatchedReview, "")
	f.interrupt(t, "comment", f.work.head)
	if f.work.coder.calls() != 0 || f.record().Effects[0].State != store.ReviewEffectPending {
		t.Fatal("unconfirmed actionable comment allowed Developer dispatch")
	}
	f.interrupt(t, "ready", f.work.head)
	journal := f.record()
	if journal.UnheldReadyAt == nil {
		t.Fatal("Ready intent was not retained")
	}
	_, err := f.run(context.Background(), f.work.head)
	wantAuthRefusal(t, err, ResumeRefusedHeadChanged)
	if f.record().Revision != journal.Revision {
		t.Fatal("the stale target changed the Ready journal")
	}
	f.wantPromotionPreflight(t, f.work.remoteHead())
	result, err := f.run(context.Background(), f.work.remoteHead())
	if err != nil {
		t.Fatal(err)
	}
	f.verifyReady(t, result, 2, 1, "comment", "push", "comment", "ready")
}

func TestRunResumeOrdinaryContinuesAcrossRounds(t *testing.T) {
	f := newResumeExecutionFixture(t, ordinaryUndispatchedReview, "")
	f.cfg.Reviewer.MaxRounds = 3
	f.work.reviewer.results = []*runner.ReviewResult{requestChanges(), approve()}
	result, err := f.run(context.Background(), f.work.head)
	if err != nil {
		t.Fatal(err)
	}
	f.verifyReady(t, result, 3, 2, "comment", "push", "comment", "push", "comment", "ready")
	for i, head := range []string{f.work.head, gitFixture(t, f.work.clone, "rev-parse", f.work.remoteHead()+"^")} {
		body := f.bodies[i]
		if !strings.Contains(body, fmt.Sprintf("Automated review — round %d/3", i+1)) || !strings.Contains(body, head) {
			t.Fatalf("round %d comment does not name its round and reviewed head: %s", i+1, body)
		}
	}
}

func TestRunResumeOrdinaryStopsAtExhaustedRound(t *testing.T) {
	f := newResumeExecutionFixture(t, ordinaryUndispatchedReview, "")
	f.work.reviewer.results = []*runner.ReviewResult{requestChanges()}
	result, err := f.run(context.Background(), f.work.head)
	wantAuthRefusal(t, err, ResumeRefusedRounds)
	rec := f.record()
	if result.LastStep.Outcome != ResumeStepDone || result.LastStep.Round != 2 ||
		rec.Phase != store.ReviewPhaseVerdict || rec.Round != 2 || rec.Verdict == nil ||
		rec.Verdict.Verdict != store.ReviewVerdictRequestChanges ||
		len(rec.Effects) != 1 || rec.Effects[0].State != store.ReviewEffectAbsent {
		t.Fatalf("last step = %+v, record = %+v", result.LastStep, rec)
	}
	_, err = f.run(context.Background(), f.work.remoteHead())
	wantAuthRefusal(t, err, ResumeRefusedRounds)
	if f.record().Revision != rec.Revision || !f.gh.draft || f.work.coder.calls() != 1 || f.work.reviewer.calls != 1 ||
		!slices.Equal(f.effects, []string{"comment", "push"}) {
		t.Fatalf("exhausted budget allowed further work: effects = %v", f.effects)
	}
}

func TestRunResumeRefusesApprovalAboveLoweredBudget(t *testing.T) {
	row := func(t *testing.T, head string) ResumeInput {
		in := retarget(decisionInputAt(t, store.ReviewPhaseVerdict, store.ReviewVerdictApprove, 3, head))
		in.History.Comments = nil
		in.Record.Effects[0].State, in.Record.Effects[0].CommentID = store.ReviewEffectAbsent, ""
		return in
	}
	f := newResumeExecutionFixture(t, row, "")
	before := f.record()
	_, err := f.run(context.Background(), f.work.head)
	wantAuthRefusal(t, err, ResumeRefusedRounds)
	var refusal *ResumeRefusal
	if !errors.As(err, &refusal) || refusal.Detail != "round 3 exceeds the effective resume budget of 2" {
		t.Fatalf("lowered budget refusal = %v", err)
	}
	if f.record().Revision != before.Revision || !f.gh.draft || len(f.effects) != 0 ||
		f.work.coder.calls() != 0 || f.work.reviewer.calls != 0 {
		t.Fatalf("approval above the lowered budget allowed work: effects = %v", f.effects)
	}
}

func TestRunResumeRecordedHandoff(t *testing.T) {
	row := inputAt(store.ReviewPhaseVerdict, store.ReviewVerdictRequestChanges, fixFailed)
	f := newResumeExecutionFixture(t, row, automationStoppedLabel)
	f.interrupt(t, "remove", f.work.head)
	result, err := f.run(context.Background(), f.work.remoteHead())
	if err != nil {
		t.Fatal(err)
	}
	f.verifyReady(t, result, 2, 1, "push", "comment", "remove", "ready")
}

func TestRunResumeAmbiguousCommentStopsWithoutReplay(t *testing.T) {
	f := newResumeExecutionFixture(t, ordinaryUndispatchedReview, "")
	f.skipPost = true
	_, err := f.run(context.Background(), f.work.head)
	if !errors.Is(err, ErrResumeReviewCommentUnconfirmed) {
		t.Fatalf("unproven post = %v", err)
	}
	reopenLegacyRecords(t, f.authEnv)
	_, err = f.run(context.Background(), f.work.head)
	wantAuthRefusal(t, err, ResumeRefusedUnsettled)
	if f.work.coder.calls() != 0 || f.work.reviewer.calls != 0 || !slices.Equal(f.effects, []string{"comment"}) ||
		f.record().Effects[0].State != store.ReviewEffectPending {
		t.Fatalf("unproven comment allowed further work: effects = %v", f.effects)
	}
}

func TestRunResumeHoldBlocksPendingCleanup(t *testing.T) {
	row := inputAt(store.ReviewPhaseVerdict, store.ReviewVerdictRequestChanges, fixFailed)
	f := newResumeExecutionFixture(t, row, automationStoppedLabel)
	f.interrupt(t, "remove", f.work.head)
	f.gh.labels = append(f.gh.labels, needsHumanReviewLabel)
	_, err := f.run(context.Background(), f.work.remoteHead())
	wantAuthRefusal(t, err, ResumeRefusedHumanHold)
	if !f.gh.draft || !slices.Contains(f.gh.labels, needsHumanReviewLabel) ||
		!slices.Equal(f.effects, []string{"push", "comment", "remove"}) {
		t.Fatalf("human hold allowed further work: labels = %v, effects = %v", f.gh.labels, f.effects)
	}
}

func TestRunResumeInheritedReviewKeepsEvidenceOnlyVerdict(t *testing.T) {
	f := newResumeExecutionFixture(t, reviewRow, "")
	f.work.reviewer.onCall = nil
	result, err := f.run(context.Background(), f.work.head)
	wantAuthRefusal(t, err, ResumeRefusedUnsettled)
	rec := f.record()
	if result.LastStep.Outcome != ResumeStepDone || rec.Phase != store.ReviewPhaseVerdict ||
		rec.Verdict == nil || rec.Verdict.Verdict != store.ReviewVerdictApprove || len(rec.Effects) != 0 {
		t.Fatalf("local verdict = %+v, record = %+v", result.LastStep, rec)
	}
	_, err = f.run(context.Background(), f.work.head)
	wantAuthRefusal(t, err, ResumeRefusedUnsettled)
	if f.work.reviewer.calls != 1 || f.work.coder.calls() != 0 || len(f.effects) != 0 {
		t.Fatalf("evidence-only verdict allowed duplicate or external work: effects = %v", f.effects)
	}
}
