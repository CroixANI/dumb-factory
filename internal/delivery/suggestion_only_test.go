package delivery

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

func TestSuggestionOnlyDecision(t *testing.T) {
	for _, tc := range []struct {
		name, verdict string
		severities    []string
		want          bool
	}{
		{"normalized", runner.VerdictRequestChanges, []string{" Suggestion ", "SUGGESTION"}, true},
		{"nits", runner.VerdictRequestChanges, []string{" Nit ", "suggestion"}, true},
		{"approval nit", runner.VerdictApprove, []string{"Nit"}, false},
		{"mixed", runner.VerdictRequestChanges, []string{"suggestion", "minor"}, false},
		{"unknown", runner.VerdictRequestChanges, []string{"suggestion", "unknown"}, false},
		{"empty", runner.VerdictRequestChanges, nil, false},
		{"approval", runner.VerdictApprove, []string{"suggestion"}, false},
		{"approval blocker", runner.VerdictApprove, []string{"minor"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &runner.ReviewResult{Verdict: tc.verdict}
			for _, severity := range tc.severities {
				r.Comments = append(r.Comments, runner.ReviewComment{Severity: severity})
			}
			if got := suggestionOnlyRequest(r); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
			if err := r.ValidateVerdict(); (err != nil) != (tc.name == "approval blocker") {
				t.Fatalf("verdict validation = %v", err)
			}
		})
	}
}

func TestSuggestionOnlyReviewHandoff(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{{Verdict: runner.VerdictRequestChanges, Summary: "optional", Comments: []runner.ReviewComment{{Severity: " Suggestion ", Comment: "optional"}}}}}
	coder := successCoder()
	gh := &fakeGH{}
	l := newTestLoop(t, 3, rev, coder, gh)
	if got := l.run(context.Background()); got != reviewEscalated {
		t.Fatalf("outcome = %v", got)
	}
	if coder.calls != 0 || len(gh.pushes) != 0 || gh.readies != 0 {
		t.Fatalf("coder=%d pushes=%d readies=%d", coder.calls, len(gh.pushes), gh.readies)
	}
	if len(gh.comments) != 2 || !strings.Contains(gh.comments[1], string(suggestionOnlyVerdict)) {
		t.Fatalf("comments = %q", gh.comments)
	}
	if !slices.Equal(gh.labels, []string{automationStoppedLabel}) {
		t.Fatalf("labels = %v", gh.labels)
	}
}

func TestSuggestionOnlyResumeSelectsHandoff(t *testing.T) {
	in := decisionInput(t, store.ReviewPhaseVerdict, store.ReviewVerdictRequestChanges, 1)
	makeSuggestionOnly(t, &in)
	d, err := DecideResume(in)
	if err != nil || d.Action != ResumeActionHandoff || !suggestionOnlyRequest(d.Review) || d.reviewCommentID != "IC_1" {
		t.Fatalf("decision = %+v, error = %v", d, err)
	}
}

func TestSuggestionOnlyResumeCommentSettles(t *testing.T) {
	res := &runner.ReviewResult{Verdict: runner.VerdictRequestChanges, Summary: "optional", Comments: []runner.ReviewComment{{Severity: " suggestion ", Comment: "optional"}}}
	f := newResumeReviewFixture(t, res)
	az := f.authorize(t, ResumeActionPublishReview)
	if _, err := f.auth.PublishReview(context.Background(), az); err != nil {
		t.Fatal(err)
	}
	f.record(t, store.ReviewEffectConfirmed, "IC_1")
}

func TestSuggestionOnlyPreservedFixIsNotSent(t *testing.T) {
	in := atPreservedPush(t)
	makeSuggestionOnly(t, &in)
	d, err := DecideResume(in)
	if err != nil || d.Action != ResumeActionHandoff || d.FixSHA != decF {
		t.Fatalf("unsent push decision = %+v, error = %v", d, err)
	}
	in.Record.Effects[1].State = store.ReviewEffectPending
	if _, err := DecideResume(in); err == nil {
		t.Fatal("an unproven pending push was admitted")
	}
	moveHead(&in, decF)
	d, err = DecideResume(in)
	if err != nil || d.Action != ResumeActionReview {
		t.Fatalf("landed push decision = %+v, error = %v", d, err)
	}
}

func TestSuggestionOnlyLandedFixIsConfirmedWithoutResending(t *testing.T) {
	f := newResumeExecutionFixture(t, func(t *testing.T, head string) ResumeInput {
		in := fixRow(t, head)
		makeSuggestionOnly(t, &in)
		return in
	}, "")
	fix := f.work.pushOther("old-fix.txt", "a previously sent fix")
	gitFixture(t, f.work.clone, "fetch", "-q", "origin", rsBranch)
	gitFixture(t, f.work.clone, "branch", rsBranch, fix)
	rec := f.record()
	rec.Phase, rec.FixSHA = store.ReviewPhasePush, fix
	rec.PreservedFixRef = preservedRefPrefix + "resume-fix-" + fix
	gitFixture(t, f.work.clone, "update-ref", rec.PreservedFixRef, fix)
	rec.Effects = append(rec.Effects, pushEffect(rec.Round, rec.HeadSHA, fix, store.ReviewEffectAbsent))
	rec, err := f.recs.Save(rec)
	if err != nil {
		t.Fatal(err)
	}
	rec.Effects[1].State = store.ReviewEffectPending
	if _, err := f.recs.Save(rec); err != nil {
		t.Fatal(err)
	}
	f.gh.set(func(g *authGH) { g.head = fix })
	a, az := resumePushAuthorization(t, f.authEnv, handoffPR, fix)
	push := ResumeFixPush{Worktrees: f.work.wm, Git: func(ctx context.Context, dir string, args ...string) (string, error) {
		if isFixturePush(args) {
			t.Fatal("sent a new push for the old verdict")
		}
		return hostcmd.Git(ctx, dir, args...)
	}}
	next, err := push.Run(context.Background(), a, az)
	if err != nil || next.Decision.Action != ResumeActionReview || next.Decision.HeadSHA != fix ||
		next.Record.Effects[1].State != store.ReviewEffectConfirmed || f.work.coder.calls() != 0 || !f.gh.draft {
		t.Fatalf("landed fix confirmation = %+v, %v", next, err)
	}
}

func makeSuggestionOnly(t *testing.T, in *ResumeInput) {
	t.Helper()
	rec := in.Record
	rec.Verdict.Findings[0].Severity = " Suggestion "
	m := ReviewMarker{Repo: rec.Repository, PR: rec.PR, HeadSHA: rec.HeadSHA, Round: rec.Round, Kind: ReviewMarkerReview}
	body, err := recordedReviewBody(rec, m)
	if err != nil {
		t.Fatal(err)
	}
	in.History.Comments[0] = legacyComment(1, handoffBy, body)
}

func requireSuggestionHandoff(t *testing.T, err error) {
	t.Helper()
	var refusal *ResumeRefusal
	if !errors.As(err, &refusal) || refusal.Code != ResumeRefusedHandoff || refusal.Detail != string(suggestionOnlyVerdict) {
		t.Fatalf("handoff = %v", err)
	}
}

func TestRunResumeSuggestionHandoffRestartsEveryEffect(t *testing.T) {
	row := func(t *testing.T, head string) ResumeInput {
		in := verdictRow(t, head)
		makeSuggestionOnly(t, &in)
		in.History.Comments = nil
		in.Record.Effects[0].State, in.Record.Effects[0].CommentID = store.ReviewEffectAbsent, ""
		return in
	}
	f := newResumeExecutionFixture(t, row, "")
	f.cfg.Reviewer.MaxRounds = 1
	f.interrupt(t, "comment", f.work.head)
	if rec := f.record(); rec.Effects[0].State != store.ReviewEffectPending || rec.Escalation != nil {
		t.Fatalf("after the review comment: %+v", rec)
	}
	f.interrupt(t, "handoff", f.work.head)
	rec := f.record()
	if rec.Effects[0].State != store.ReviewEffectConfirmed || rec.Effects[0].CommentID != "IC_1" ||
		rec.Escalation == nil || rec.Escalation.Kind != store.ReviewEscalationHandoff ||
		rec.Escalation.Reason != string(suggestionOnlyVerdict) ||
		rec.SuggestionHandoff.Comment != store.ReviewEffectPending {
		t.Fatalf("after the handoff comment: %+v", rec)
	}
	f.interrupt(t, "label", f.work.head)
	h := f.record().SuggestionHandoff
	if h.CommentID != "IC_2" || h.Comment != store.ReviewEffectConfirmed || h.Label != store.ReviewEffectPending {
		t.Fatalf("after the handoff label: %+v", h)
	}
	f.gh.set(func(g *authGH) {
		g.labels = append(g.labels, "priority")
		g.events = append(g.events, labelEvent("LE_priority", "priority", handoffMe, g.events[len(g.events)-1].CreatedAt.Add(time.Second)))
	})
	f.assertSuggestionHandoff("comment", "handoff", "label")
	if got := f.record().SuggestionHandoff.LabelEventID; got != "LE_suggestions" {
		t.Fatalf("confirmed label event = %q, want LE_suggestions", got)
	}
}

func TestSuggestionLabelReadbackProjectsOnlyTheHandoffEvent(t *testing.T) {
	comment := legacyComment(1, handoffBy, "handoff")
	older := labelEvent("LE_older", automationStoppedLabel, handoffMe, comment.CreatedAt.Add(-time.Second))
	older.Removed = true
	confirmed := labelEvent("LE_handoff", strings.ToUpper(automationStoppedLabel), handoffBy, comment.CreatedAt)
	priority := labelEvent("LE_priority", "priority", handoffMe, comment.CreatedAt.Add(time.Second))
	removed := labelEvent("LE_removed", "triage", handoffBy, comment.CreatedAt.Add(2*time.Second))
	removed.Removed = true
	in := ResumeInput{History: github.PRHistory{Comments: []github.PRComment{comment}, LabelEvents: []github.PRLabelEvent{older, confirmed, priority, removed}}}
	in.Candidate.Evidence.Viewer = handoffBy
	in.Candidate.Evidence.Labels = []string{"priority", confirmed.Label}
	original := in
	h := &store.ReviewSuggestionHandoff{Label: store.ReviewEffectConfirmed, LabelEventID: confirmed.ID}
	id, err := suggestionLabelReadback(&in, h, comment.ID)
	if err != nil || id != confirmed.ID {
		t.Fatalf("label event ID = %q, error = %v", id, err)
	}
	if !slices.Equal(in.History.LabelEvents, []github.PRLabelEvent{older, priority, removed}) ||
		!slices.Equal(in.Candidate.Evidence.Labels, []string{"priority"}) {
		t.Fatalf("projected history = %v, labels = %v", in.History.LabelEvents, in.Candidate.Evidence.Labels)
	}
	if !slices.Equal(original.History.LabelEvents, []github.PRLabelEvent{older, confirmed, priority, removed}) ||
		!slices.Equal(original.Candidate.Evidence.Labels, []string{"priority", confirmed.Label}) {
		t.Fatal("projection changed the input history or labels")
	}
}

func TestSuggestionLabelReadbackRejectsChangedLabel(t *testing.T) {
	comment := legacyComment(1, handoffBy, "handoff")
	added := labelEvent("LE_handoff", automationStoppedLabel, handoffBy, comment.CreatedAt)
	removed := labelEvent("LE_removed", automationStoppedLabel, handoffBy, comment.CreatedAt.Add(time.Second))
	removed.Removed = true
	replaced := labelEvent("LE_replaced", automationStoppedLabel, handoffBy, comment.CreatedAt.Add(2*time.Second))
	foreign := labelEvent("LE_foreign", automationStoppedLabel, handoffMe, replaced.CreatedAt)
	tooEarly := labelEvent("LE_early", automationStoppedLabel, handoffBy, comment.CreatedAt.Add(-time.Second))
	priority := labelEvent("LE_priority", "priority", handoffBy, comment.CreatedAt.Add(3*time.Second))
	for _, tc := range []struct {
		name    string
		events  []github.PRLabelEvent
		missing bool
		savedID string
	}{
		{name: "missing label", events: []github.PRLabelEvent{added, priority}, missing: true},
		{name: "missing event", events: []github.PRLabelEvent{priority}},
		{name: "removed", events: []github.PRLabelEvent{added, removed, priority}},
		{name: "replaced", events: []github.PRLabelEvent{added, removed, replaced, priority}, savedID: added.ID},
		{name: "wrong actor", events: []github.PRLabelEvent{added, removed, foreign, priority}},
		{name: "before comment", events: []github.PRLabelEvent{tooEarly, priority}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := ResumeInput{History: github.PRHistory{Comments: []github.PRComment{comment}, LabelEvents: tc.events}}
			in.Candidate.Evidence.Viewer = handoffBy
			in.Candidate.Evidence.Labels = []string{"priority"}
			if !tc.missing {
				in.Candidate.Evidence.Labels = append(in.Candidate.Evidence.Labels, automationStoppedLabel)
			}
			h := &store.ReviewSuggestionHandoff{Label: store.ReviewEffectPending, LabelEventID: tc.savedID}
			if tc.savedID != "" {
				h.Label = store.ReviewEffectConfirmed
			}
			id, err := suggestionLabelReadback(&in, h, comment.ID)
			wantAuthRefusal(t, err, ResumeRefusedUnsettled)
			if id != "" {
				t.Fatalf("unexpected label event confirmation = %q", id)
			}
		})
	}
}

func (f *resumeExecutionFixture) assertSuggestionHandoff(effects ...string) {
	t := f.t
	t.Helper()
	_, err := f.run(context.Background(), f.work.head)
	requireSuggestionHandoff(t, err)
	rec := f.record()
	h := rec.SuggestionHandoff
	if h == nil || h.Comment != store.ReviewEffectConfirmed || h.Label != store.ReviewEffectConfirmed && h.Label != "" ||
		!slices.Contains(f.gh.labels, automationStoppedLabel) || !f.gh.draft {
		t.Fatalf("record = %+v, handoff = %+v, labels = %v, draft = %t", rec, h, f.gh.labels, f.gh.draft)
	}
	reopenLegacyRecords(t, f.authEnv)
	_, err = f.run(context.Background(), f.work.head)
	requireSuggestionHandoff(t, err)
	if !slices.Equal(f.effects, effects) || f.work.coder.calls() != 0 || f.work.remoteHead() != f.work.head ||
		f.record().Revision != rec.Revision || !f.gh.draft {
		t.Fatalf("restart changed the handoff: effects = %v, Developer calls = %d", f.effects, f.work.coder.calls())
	}
}

func TestRunResumeSuggestionHandoffLegacy(t *testing.T) {
	for _, name := range []string{"from comments", "adopted", "preserved fix"} {
		t.Run(name, func(t *testing.T) {
			row := func(_ *testing.T, head string) ResumeInput {
				review := formatReviewComment(1, 3, "antigravity", "", head, runner.VerdictRequestChanges, "optional",
					[]runner.ReviewComment{{File: "main.go", Line: 3, Severity: "suggestion", Comment: "optional"}})
				in := commentHandoff(handoffHold, review, legacyEscalationHumanReview(1, 3, legacyFixFailedText))
				res := legacyResume(in)
				moveHead(&res, head)
				return retarget(res)
			}
			f := newResumeExecutionFixture(t, row, handoffHold)
			if name != "from comments" {
				a, az := resumePushAuthorization(t, f.authEnv, handoffPR, f.work.head)
				az.Decision.Action = ResumeActionFix
				cp, err := newLegacyFixCheckpoint(f.recs, az, a.Revalidate, handoffPR)
				if err != nil {
					t.Fatal(err)
				}
				rec, err := f.recs.Save(*cp.create)
				if err != nil {
					t.Fatal(err)
				}
				if name == "preserved fix" {
					rec.Phase, rec.FixSHA = store.ReviewPhasePush, decF
					rec.PreservedFixRef = preservedRefPrefix + "resume-fix-" + decF
					rec.Effects = []store.ReviewEffect{pushEffect(rec.Round, rec.HeadSHA, rec.FixSHA, store.ReviewEffectAbsent)}
					if _, err := f.recs.Save(rec); err != nil {
						t.Fatal(err)
					}
				}
			}
			f.interrupt(t, "handoff", f.work.head)
			f.assertSuggestionHandoff("handoff", "label")
			if !slices.Contains(f.gh.labels, needsHumanReviewLabel) || f.record().ResumeHandoff.LegacyFix.ReviewCommentID != "IC_1" {
				t.Fatal("the legacy hold or its original review was lost")
			}
			if name == "preserved fix" && f.record().Effects[0].State != store.ReviewEffectAbsent {
				t.Fatal("the preserved push effect was changed")
			}
		})
	}
}

func TestRunResumeSuggestionHandoffStopsOnUnknownComment(t *testing.T) {
	f := newResumeExecutionFixture(t, func(t *testing.T, head string) ResumeInput {
		in := verdictRow(t, head)
		makeSuggestionOnly(t, &in)
		return in
	}, "")
	f.skipPost = true
	_, err := f.run(context.Background(), f.work.head)
	wantAuthRefusal(t, err, ResumeRefusedUnsettled)
	f.skipPost = false
	reopenLegacyRecords(t, f.authEnv)
	_, err = f.run(context.Background(), f.work.head)
	wantAuthRefusal(t, err, ResumeRefusedUnsettled)
	if !slices.Equal(f.effects, []string{"handoff"}) || f.record().SuggestionHandoff.Comment != store.ReviewEffectPending ||
		f.work.coder.calls() != 0 || !f.gh.draft {
		t.Fatalf("the unknown handoff was replayed: effects = %v, record = %+v", f.effects, f.record())
	}
}

func TestRunResumeReviewSuggestionHandoffTransports(t *testing.T) {
	for _, transport := range []string{"headless", "acp"} {
		t.Run(transport, func(t *testing.T) {
			f := newResumeExecutionFixture(t, func(t *testing.T, head string) ResumeInput {
				in := reviewRow(t, head)
				in.Record.UnstartedReview = true
				return in
			}, "")
			f.cfg.Reviewer.Transport = transport
			f.cfg.Reviewer.MaxRounds = 1
			f.work.reviewer.onCall = nil
			const payload = `{"verdict":"request_changes","summary":"optional","comments":[{"file":"feature.txt","line":1,"severity":" Suggestion ","comment":"optional"}]}`
			var acpCalls int
			switch transport {
			case "headless":
				result, err := runner.ParseReviewOutput([]byte(payload))
				if err != nil {
					t.Fatal(err)
				}
				f.work.reviewer.results = []*runner.ReviewResult{result}
			case "acp":
				f.cfg.Reviewer.Provider = "agy"
				prepareSuggestionACP(t, f)
				f.work.step.reviewACP = func(_ context.Context, p preparedReview) (*runner.ReviewResult, error) {
					acpCalls++
					if p.inventory.head != f.work.head {
						t.Fatalf("ACP reviewed %s, want %s", p.inventory.head, f.work.head)
					}
					tool, err := runner.SubmissionToolForRole("reviewer")
					if err != nil {
						return nil, err
					}
					result, err := tool.Parse(tool.Name(), []byte(strings.Replace(payload, " Suggestion ", "suggestion", 1)))
					return result.Review, err
				}
			}
			f.assertSuggestionHandoff("comment", "handoff", "label")
			if acpCalls+f.work.reviewer.calls != 1 || (acpCalls == 1) != (transport == "acp") ||
				f.record().Effects[0].State != store.ReviewEffectConfirmed || !suggestionOnlyRequest(reviewResult(f.record().Verdict)) {
				t.Fatalf("review calls: ACP = %d, headless = %d, record = %+v", acpCalls, f.work.reviewer.calls, f.record())
			}
		})
	}
}

func TestRunResumeSuggestionReviewAfterHeldFix(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		name, row, label := "recorded", inputAt(store.ReviewPhaseVerdict, store.ReviewVerdictRequestChanges, fixFailed), automationStoppedLabel
		if legacy {
			name, row, label = "legacy", legacy116Row, needsHumanReviewLabel
		}
		t.Run(name, func(t *testing.T) {
			f := newResumeExecutionFixture(t, row, label)
			f.work.reviewer.results = []*runner.ReviewResult{{Verdict: runner.VerdictRequestChanges, Summary: "optional",
				Comments: []runner.ReviewComment{{File: "feature.txt", Line: 1, Severity: "suggestion", Comment: "optional"}}}}
			f.interrupt(t, "push", f.work.head)
			head := f.work.remoteHead()
			_, err := f.run(context.Background(), head)
			requireSuggestionHandoff(t, err)
			reopenLegacyRecords(t, f.authEnv)
			_, err = f.run(context.Background(), head)
			requireSuggestionHandoff(t, err)
			want := []string{"push", "comment", "handoff"}
			if legacy {
				want = append(want, "label")
			}
			rec := f.record()
			if f.work.coder.calls() != 1 || f.work.reviewer.calls != 1 || !slices.Equal(f.effects, want) ||
				!f.gh.draft || !slices.Contains(f.gh.labels, label) || !slices.Contains(f.gh.labels, automationStoppedLabel) ||
				rec.SuggestionHandoff.Comment != store.ReviewEffectConfirmed || rec.Effects[0].State != store.ReviewEffectConfirmed {
				t.Fatalf("effects = %v, labels = %v, record = %+v", f.effects, f.gh.labels, rec)
			}
		})
	}
}

func prepareSuggestionACP(t *testing.T, f *resumeExecutionFixture) {
	t.Helper()
	w := f.work
	gitFixture(t, w.clone, "checkout", "-qb", rsBranch, "origin/"+rsBranch)
	writeFixture(t, w.clone, "AGENTS.md", "review rules")
	writeFixture(t, w.clone, "openspec/config.yaml", "schema: spec-driven")
	gitFixture(t, w.clone, "add", "AGENTS.md", "openspec/config.yaml")
	gitFixture(t, w.clone, "commit", "-qm", "add requirements")
	gitFixture(t, w.clone, "push", "-q", "origin", rsBranch)
	w.head = gitFixture(t, w.clone, "rev-parse", "HEAD")
	gitFixture(t, w.clone, "checkout", "-q", "main")
	gitFixture(t, w.clone, "branch", "-D", rsBranch)
	base := gitFixture(t, w.clone, "rev-parse", reviewBaseRef)
	f.gh.set(func(g *authGH) { g.head, g.base = w.head, base })
	rec := f.record()
	rec.HeadSHA = w.head
	if _, err := f.recs.Save(rec); err != nil {
		t.Fatal(err)
	}
	w.step.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
		s := draftSnapshot(w.head)
		s.URL, s.HeadRefName, s.BaseSHA = rsPR, rsBranch, base
		return s, nil
	}
}

func TestResumeStepRejectsSuggestionOnlyFix(t *testing.T) {
	f := newResumeStepFixture(t)
	f.in.Decision.Review.Comments[0].Severity = " Suggestion "
	result := f.run(context.Background())
	if result.Outcome != ResumeStepRefused || result.Err == nil ||
		!strings.Contains(result.Err.Error(), string(suggestionOnlyVerdict)) ||
		f.auths != 0 || len(f.cp.started) != 0 || f.coder.calls() != 0 {
		t.Fatalf("resume step = %+v", result)
	}
}
