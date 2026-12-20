package delivery

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

// Commits of the fixtures: the reviewed head, the fix commit, a conflict
// repair of the fix and a repair of the reviewed head.
var (
	decA = handoffHead
	decF = legacySHA(1)
	decG = legacySHA(2)
	decB = legacySHA(3)
)

// decisionInput is the #116-like Draft of the factory without a hold label and
// with a covered record of the review of round at decA, at phase. The
// comments are marked as the review loop writes them, and the record names the
// confirmed review comment from the verdict phase on, the pending fix push in
// the push phase and the pending Ready in the approved phase.
func decisionInput(t *testing.T, phase store.ReviewPhase, verdict string, round int) ResumeInput {
	t.Helper()
	return decisionInputAt(t, phase, verdict, round, decA)
}

// decisionInputAt is decisionInput for a pull request whose head is head.
func decisionInputAt(t *testing.T, phase store.ReviewPhase, verdict string, round int, head string) ResumeInput {
	t.Helper()
	cand := handoffCandidate(handoffAuto)
	cand.Evidence.Labels = []string{"agent:claude"}
	rec := store.ReviewRecord{
		SchemaVersion: store.ReviewRecordSchemaVersion, Revision: 4, Repository: "o/r", Issue: 3, PR: handoffPR,
		Branch: "feat/issue-3-x", HeadSHA: head, Round: round, MaxRounds: 3, Phase: phase,
		Coverage: store.ReviewCoverageIntentsV1, Interim: true, UpdatedAt: handoffAt,
	}
	h := github.PRHistory{Repo: "o/r", URL: "https://github.com/o/r/pull/116", Number: handoffPR, HeadSHA: head, Viewer: handoffBy.Login}
	if phase != store.ReviewPhaseReview {
		v := &store.ReviewVerdict{Verdict: verdict, Provider: "codex", Model: "m1", Summary: "missing tests"}
		if verdict == store.ReviewVerdictRequestChanges {
			v.Findings = []store.ReviewFinding{{File: "main.go", Line: 42, Severity: "blocker", Comment: "add a test for X"}}
		}
		rec.Verdict = v
		m := ReviewMarker{Repo: "o/r", PR: handoffPR, HeadSHA: head, Round: round, Kind: ReviewMarkerReview}
		key, err := m.Key()
		if err != nil {
			t.Fatal(err)
		}
		body, err := MarkReviewBody(formatReviewComment(round, 3, "codex", "m1", head, verdict, v.Summary, reviewResult(v).Comments), m)
		if err != nil {
			t.Fatal(err)
		}
		h.Comments = []github.PRComment{legacyComment(1, handoffBy, body)}
		rec.Effects = []store.ReviewEffect{{Key: key, Kind: store.ReviewEffectComment, State: store.ReviewEffectConfirmed, Round: round, HeadSHA: head, CommentID: "IC_1"}}
	}
	switch phase {
	case store.ReviewPhasePush:
		rec.FixSHA = decF
		rec.Effects = append(rec.Effects, pushEffect(round, head, decF, store.ReviewEffectPending))
	case store.ReviewPhaseApproved:
		rec.Effects = append(rec.Effects, readyEffect(round, head, store.ReviewEffectPending))
	}
	in := ResumeInput{Candidate: cand, History: h, Record: rec, ConfiguredMaxRounds: 3}
	moveHead(&in, head)
	return in
}

func phaseInput(phase store.ReviewPhase, verdict string) func(*testing.T) ResumeInput {
	return func(t *testing.T) ResumeInput { return decisionInput(t, phase, verdict, 1) }
}

var (
	atReview   = phaseInput(store.ReviewPhaseReview, "")
	atVerdict  = phaseInput(store.ReviewPhaseVerdict, store.ReviewVerdictRequestChanges)
	atApproval = phaseInput(store.ReviewPhaseVerdict, store.ReviewVerdictApprove)
	atFix      = phaseInput(store.ReviewPhaseFix, store.ReviewVerdictRequestChanges)
	atPush     = phaseInput(store.ReviewPhasePush, store.ReviewVerdictRequestChanges)
	atReady    = phaseInput(store.ReviewPhaseApproved, store.ReviewVerdictApprove)
)

func atRound(phase store.ReviewPhase, verdict string, round int) func(*testing.T) ResumeInput {
	return func(t *testing.T) ResumeInput { return decisionInput(t, phase, verdict, round) }
}

// moveHead moves the remote head of every piece of fresh evidence.
func moveHead(in *ResumeInput, sha string) {
	in.Candidate.Head, in.Candidate.Evidence.HeadSHA, in.Candidate.Claim.HeadSHA, in.History.HeadSHA = sha, sha, sha, sha
}

// holdFor adds the automatic handoff of a technical escalation: the marked
// escalation comment, the record's escalation with its confirmed comment and
// label effects, the label on the pull request and its event.
func holdFor(t *testing.T, reason escalationReason) func(*ResumeInput) {
	return holdForAt(t, reason, decA)
}

// holdForAt is holdFor for a pull request whose head is head.
func holdForAt(t *testing.T, reason escalationReason, head string) func(*ResumeInput) {
	return func(in *ResumeInput) {
		key, err := ReviewMarker{Repo: "o/r", PR: handoffPR, HeadSHA: head, Round: in.Record.Round, Kind: ReviewMarkerEscalation}.Key()
		if err != nil {
			t.Fatal(err)
		}
		m := ReviewMarker{Repo: "o/r", PR: handoffPR, HeadSHA: head, Round: in.Record.Round, Kind: ReviewMarkerEscalation}
		body, err := MarkReviewBody(escalationNote(in.Record.Round, 3, reason), m)
		if err != nil {
			t.Fatal(err)
		}
		in.History.Comments = append(in.History.Comments, legacyComment(2, handoffBy, body))
		in.History.LabelEvents = []github.PRLabelEvent{labelEvent("LE_1", handoffAuto, handoffBy, handoffAt.Add(time.Second))}
		in.Candidate.Evidence.Labels = []string{"agent:claude", handoffAuto}
		in.Record.Escalation = &store.ReviewEscalation{Kind: escalationKind(reason), Reason: string(reason)}
		in.Record.Effects = append(in.Record.Effects,
			store.ReviewEffect{Key: key, Kind: store.ReviewEffectComment, State: store.ReviewEffectConfirmed, Round: in.Record.Round, HeadSHA: head, CommentID: "IC_2"},
			store.ReviewEffect{Key: labelKey(head, handoffAuto), Kind: store.ReviewEffectLabel, State: store.ReviewEffectConfirmed, Round: in.Record.Round, HeadSHA: head, Target: handoffAuto})
	}
}

// legacyResume turns the evidence of the legacy handoff fixtures into the input
// of a pull request whose record file does not exist.
func legacyResume(in HandoffInput) ResumeInput {
	return ResumeInput{Candidate: in.Candidate, History: in.History, RecordErr: store.ErrReviewRecordMissing, ConfiguredMaxRounds: in.ConfiguredMaxRounds}
}

type decisionCase struct {
	name   string
	base   func(*testing.T) ResumeInput
	mutate func(*ResumeInput)
	// want is compared on the step, round, budget, head and fix commit.
	want ResumeDecision
	// code and detail name the refusal; an empty code wants a decision.
	code   ResumeRefusalCode
	detail string
}

func step(action ResumeAction, round, budget int, head, fix string) ResumeDecision {
	return ResumeDecision{Action: action, Round: round, MaxRounds: budget, HeadSHA: head, FixSHA: fix}
}

func (tc decisionCase) input(t *testing.T) ResumeInput {
	in := tc.base(t)
	if tc.mutate != nil {
		tc.mutate(&in)
	}
	return in
}

func runDecisionCases(t *testing.T, cases []decisionCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in, before := tc.input(t), tc.input(t)
			got, err := DecideResume(in)
			if !reflect.DeepEqual(in, before) {
				t.Fatal("the decision changed its input")
			}
			if again, _ := DecideResume(tc.input(t)); !reflect.DeepEqual(again, got) {
				t.Errorf("the decision is not deterministic: %+v then %+v", got, again)
			}
			if tc.code == "" {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				if got.Action != tc.want.Action || got.Round != tc.want.Round || got.MaxRounds != tc.want.MaxRounds || got.HeadSHA != tc.want.HeadSHA || got.FixSHA != tc.want.FixSHA {
					t.Errorf("decision = %s round %d/%d head %s fix %s; want %s round %d/%d head %s fix %s",
						got.Action, got.Round, got.MaxRounds, got.HeadSHA, got.FixSHA, tc.want.Action, tc.want.Round, tc.want.MaxRounds, tc.want.HeadSHA, tc.want.FixSHA)
				}
				return
			}
			var refusal *ResumeRefusal
			if !errors.As(err, &refusal) {
				t.Fatalf("error = %v; want a *ResumeRefusal (decision %+v)", err, got)
			}
			if refusal.Code != tc.code || !strings.Contains(refusal.Detail, tc.detail) {
				t.Errorf("refusal = %q %q; want %q containing %q", refusal.Code, refusal.Detail, tc.code, tc.detail)
			}
			if !reflect.DeepEqual(got, ResumeDecision{}) {
				t.Errorf("a refusal returned a decision: %+v", got)
			}
			for _, leaked := range []string{"missing tests", "add a test", "main.go", "service.go", "codex", "IC_", "alice"} {
				if strings.Contains(err.Error(), leaked) {
					t.Errorf("refusal repeats pull request data %q: %s", leaked, err)
				}
			}
		})
	}
}

// TestDecideResumeCharacterization pins what the decision builds on: the
// refusal of #116 by the default policy, and its comments as a legacy fix
// failure of round 1/3 that the exact proof ties to the label.
func TestDecideResumeCharacterization(t *testing.T) {
	in := handoff116()
	if e := CheckResumeEligibility(in.Candidate); e.Eligible() || len(e.Refusals) != 1 || !e.Has(ResumeRefusedHumanHold) {
		t.Fatalf("default policy of #116 = %+v", e.Refusals)
	}
	if e := CheckResumeEligibility(atVerdict(t).Candidate); !e.Eligible() {
		t.Fatalf("default policy of the unheld fixture = %+v", e.Refusals)
	}
	proof, err := ProveTechnicalHandoff(in)
	if err != nil || proof.Source != HandoffFromComments || proof.Legacy == nil || proof.Legacy.Failure != LegacyFixFailed {
		t.Fatalf("proof of #116 = %+v, %v", proof, err)
	}
	// The error is a refusal everywhere; its zero value is no decision.
	var refusal error = ResumeRefusal{Code: ResumeRefusedNoStep, Detail: "x"}
	if !strings.Contains(refusal.Error(), "no-step") {
		t.Errorf("refusal text = %q", refusal)
	}
}

func TestDecideResumeLegacy(t *testing.T) {
	legacy := func(in func() HandoffInput) func(*testing.T) ResumeInput {
		return func(*testing.T) ResumeInput { return legacyResume(in()) }
	}
	runDecisionCases(t, []decisionCase{
		{name: "#116: fix the findings, review the fix as round 2", base: legacy(handoff116), want: step(ResumeActionFix, 1, 3, decA, "")},
		{name: "current template fix failure", base: legacy(handoffStopped), want: step(ResumeActionFix, 1, 3, decA, "")},
		{name: "Ready failure: a manual Ready and Draft again cannot be excluded", base: legacy(handoffReady), code: ResumeRefusedNoStep, detail: "legacy Ready failure"},
		{name: "reduced budget still has round 2", base: legacy(handoff116), mutate: func(in *ResumeInput) { in.ConfiguredMaxRounds = 2 }, want: step(ResumeActionFix, 1, 2, decA, "")},
		{name: "reduced budget leaves no round for the fix", base: legacy(handoff116), mutate: func(in *ResumeInput) { in.ConfiguredMaxRounds = 1 }, code: ResumeRefusedHandoff, detail: "not proven"},
		{name: "no configured budget", base: legacy(handoff116), mutate: func(in *ResumeInput) { in.ConfiguredMaxRounds = 0 }, code: ResumeRefusedRounds, detail: "not positive"},
		{name: "no record and no label", base: legacy(handoffStopped), mutate: func(in *ResumeInput) { in.Candidate.Evidence.Labels = []string{"agent:claude"} }, code: ResumeRefusedNoStep, detail: "no review record"},
		{name: "label by a person after the escalation", base: legacy(handoffStopped), mutate: func(in *ResumeInput) { in.History.LabelEvents[0].Actor = handoffMe }, code: ResumeRefusedHandoff, detail: "not proven"},
		{name: "spoofed escalation", base: legacy(handoff116), mutate: func(in *ResumeInput) { in.History.Comments[1].Author = handoffMe }, code: ResumeRefusedHandoff, detail: "not proven"},
		{name: "person's comment after the handoff", base: legacy(handoff116), mutate: func(in *ResumeInput) {
			in.History.Comments = append(in.History.Comments, legacyComment(30, handoffMe, "I will take it"))
		}, code: ResumeRefusedHandoff, detail: "not proven"},
		{name: "human hold of the other label", base: legacy(handoffStopped), mutate: func(in *ResumeInput) {
			in.Candidate.Evidence.Labels = append(in.Candidate.Evidence.Labels, handoffHold)
		}, code: ResumeRefusedAutomationStopped},
		// The refusal of the one proven label is lifted and every other gate stands.
		{name: "#116 with merge conflicts", base: legacy(handoff116), mutate: func(in *ResumeInput) { in.Candidate.Evidence.Mergeable = github.MergeableConflicting }, code: ResumeRefusedConflict},
		{name: "#116 with unknown mergeability", base: legacy(handoff116), mutate: func(in *ResumeInput) { in.Candidate.Evidence.Mergeable = github.MergeableUnknown }, code: ResumeRefusedMergeabilityUnknown},
		{name: "#116 with a pending review request", base: legacy(handoff116), mutate: func(in *ResumeInput) {
			in.Candidate.Evidence.ReviewRequests = []github.PRReviewer{{Type: "User", Name: "reviewer-1"}}
		}, code: ResumeRefusedReviewRequested},
		{name: "#116 already Ready", base: legacy(handoff116), mutate: func(in *ResumeInput) { in.Candidate.Evidence.Draft = false }, code: ResumeRefusedNotDraft},
		{name: "#116 with a head that moved", base: legacy(handoff116), mutate: func(in *ResumeInput) { in.Candidate.Head = decB }, code: ResumeRefusedHeadChanged},
		{name: "several refusals are counted", base: legacy(handoff116), mutate: func(in *ResumeInput) {
			in.Candidate.Evidence.Draft, in.Candidate.Evidence.Mergeable = false, github.MergeableConflicting
		}, code: ResumeRefusedNotDraft, detail: "and 1 more"},
	})

	// The decision carries the findings of the legacy review as data and the
	// proof of the label.
	got, err := DecideResume(legacyResume(handoff116()))
	if err != nil || !got.Legacy || got.Provider != "antigravity" || got.Review == nil || got.Review.Verdict != runner.VerdictRequestChanges || len(got.Review.Comments) != 5 ||
		got.Handoff == nil || got.Handoff.Source != HandoffFromComments || got.Handoff.Label != handoffHold || got.Handoff.LabelEventID != "LE_1" {
		t.Fatalf("legacy #116 decision = %+v, %v", got, err)
	}
}

// TestDecideResumeDesignRows covers every row of the design table, from a
// record and fresh reads.
func TestDecideResumeDesignRows(t *testing.T) {
	pendingComment := func(in *ResumeInput) {
		in.Record.Effects[0].State, in.Record.Effects[0].CommentID = store.ReviewEffectPending, ""
	}
	absentComment := func(in *ResumeInput) {
		in.Record.Effects[0].State, in.Record.Effects[0].CommentID = store.ReviewEffectAbsent, ""
		in.History.Comments = nil
	}
	confirmPush := func(in *ResumeInput) { in.Record.Effects[1].State = store.ReviewEffectConfirmed }
	runDecisionCases(t, []decisionCase{
		{name: "review started, no verdict: same SHA and round", base: atReview, want: step(ResumeActionReview, 1, 3, decA, "")},
		{name: "verdict stored, comment proven absent and not found: publish once", base: atVerdict, mutate: absentComment, want: step(ResumeActionPublishReview, 1, 3, decA, "")},
		{name: "approval stored, comment proven absent and not found: publish once", base: atApproval, mutate: absentComment, want: step(ResumeActionPublishReview, 1, 3, decA, "")},
		{name: "verdict stored, comment pending and not found: an in-flight post is not excluded", base: atVerdict, mutate: func(in *ResumeInput) {
			pendingComment(in)
			in.History.Comments = nil
		}, code: ResumeRefusedUnsettled, detail: "in flight"},
		{name: "approval stored, comment pending and not found", base: atApproval, mutate: func(in *ResumeInput) {
			pendingComment(in)
			in.History.Comments = nil
		}, code: ResumeRefusedUnsettled, detail: "in flight"},
		{name: "comment pending but found by its marker: it was posted", base: atVerdict, mutate: pendingComment, want: step(ResumeActionFix, 1, 3, decA, "")},
		{name: "changes requested, comment confirmed: Developer in a verified worktree", base: atVerdict, want: step(ResumeActionFix, 1, 3, decA, "")},
		{name: "fix started", base: atFix, want: step(ResumeActionFix, 1, 3, decA, "")},
		{name: "ordinary pending push at the reviewed head is unknown", base: atPush, code: ResumeRefusedUnsettled},
		{name: "unsent preserved fix at the reviewed head: push it", base: atPreservedPush, want: step(ResumeActionPushFix, 1, 3, decA, decF)},
		{name: "absent push without a preserved fix", base: atPush, mutate: func(in *ResumeInput) {
			in.Record.Effects[1].State = store.ReviewEffectAbsent
		}, code: ResumeRefusedUnsettled},
		{name: "remote equals the fix SHA, push unconfirmed: review it as round 2", base: atPush, mutate: func(in *ResumeInput) { moveHead(in, decF) }, want: step(ResumeActionReview, 2, 3, decF, "")},
		{name: "remote equals the fix SHA, push confirmed", base: atPush, mutate: func(in *ResumeInput) {
			confirmPush(in)
			moveHead(in, decF)
		}, want: step(ResumeActionReview, 2, 3, decF, "")},
		{name: "approval and comment confirmed: promotion only", base: atApproval, want: step(ResumeActionPromote, 1, 3, decA, "")},
		{name: "approved, Ready pending: an unknown outcome even beside a Draft", base: atReady, code: ResumeRefusedUnsettled, detail: "ready write"},
		{name: "approved, Ready never attempted", base: atReady, mutate: func(in *ResumeInput) { in.Record.Effects = in.Record.Effects[:1] }, want: step(ResumeActionPromote, 1, 3, decA, "")},
		{name: "approved, Ready proven absent", base: atReady, mutate: func(in *ResumeInput) { in.Record.Effects[1].State = store.ReviewEffectAbsent }, want: step(ResumeActionPromote, 1, 3, decA, "")},
	})

	// The stored verdict reaches the fix and the publication as data.
	d, err := DecideResume(atVerdict(t))
	if err != nil || d.Provider != "codex" || d.Model != "m1" || d.Review == nil || d.Review.Summary != "missing tests" || len(d.Review.Comments) != 1 || d.Review.Comments[0].File != "main.go" || d.Legacy || d.Handoff != nil {
		t.Fatalf("fix decision = %+v, %v", d, err)
	}
	if d, err := DecideResume(atPreservedPush(t)); err != nil || d.Review != nil {
		t.Errorf("push decision carries a review: %+v, %v", d, err)
	}
}

func atPreservedPush(t *testing.T) ResumeInput {
	in := atPush(t)
	in.Record.PreservedFixRef = preservedRefPrefix + "resume-fix-" + in.Record.FixSHA
	in.Record.Effects[1].State = store.ReviewEffectAbsent
	return in
}

func TestDecideResumeBudgets(t *testing.T) {
	cfg := func(n int) func(*ResumeInput) { return func(in *ResumeInput) { in.ConfiguredMaxRounds = n } }
	noComment := func(in *ResumeInput) {
		in.Record.Effects[0].State, in.Record.Effects[0].CommentID = store.ReviewEffectAbsent, ""
		in.History.Comments = nil
	}
	last := func(phase store.ReviewPhase, verdict string) func(*testing.T) ResumeInput {
		return atRound(phase, verdict, 3)
	}
	runDecisionCases(t, []decisionCase{
		{name: "a configured maximum never raises the recorded one", base: atReview, mutate: cfg(9), want: step(ResumeActionReview, 1, 3, decA, "")},
		{name: "a lower configured maximum applies", base: atReview, mutate: cfg(2), want: step(ResumeActionReview, 1, 2, decA, "")},
		{name: "review of the last round", base: last(store.ReviewPhaseReview, ""), want: step(ResumeActionReview, 3, 3, decA, "")},
		{name: "review beyond a reduced maximum", base: last(store.ReviewPhaseReview, ""), mutate: cfg(2), code: ResumeRefusedRounds, detail: "round 3 exceeds the budget of 2"},
		{name: "fix of the last round has no review after it", base: last(store.ReviewPhaseFix, store.ReviewVerdictRequestChanges), code: ResumeRefusedRounds, detail: "round 4"},
		{name: "fix when the maximum was reduced to the current round", base: atFix, mutate: cfg(1), code: ResumeRefusedRounds, detail: "budget of 1"},
		{name: "fix after the verdict of the last round", base: last(store.ReviewPhaseVerdict, store.ReviewVerdictRequestChanges), code: ResumeRefusedRounds},
		{name: "findings are not published when no fix could follow", base: last(store.ReviewPhaseVerdict, store.ReviewVerdictRequestChanges), mutate: noComment, code: ResumeRefusedRounds},
		{name: "push of the last round", base: last(store.ReviewPhasePush, store.ReviewVerdictRequestChanges), code: ResumeRefusedRounds},
		{name: "landed fix of the last round", base: last(store.ReviewPhasePush, store.ReviewVerdictRequestChanges), mutate: func(in *ResumeInput) { moveHead(in, decF) }, code: ResumeRefusedRounds},
		{name: "review of the landed fix in round 3", base: atRound(store.ReviewPhasePush, store.ReviewVerdictRequestChanges, 2), mutate: func(in *ResumeInput) { moveHead(in, decF) }, want: step(ResumeActionReview, 3, 3, decF, "")},
		{name: "approval of the last round is published", base: last(store.ReviewPhaseVerdict, store.ReviewVerdictApprove), mutate: noComment, want: step(ResumeActionPublishReview, 3, 3, decA, "")},
		{name: "promotion needs no round", base: last(store.ReviewPhaseApproved, store.ReviewVerdictApprove), mutate: func(in *ResumeInput) {
			in.Record.Effects[1].State = store.ReviewEffectAbsent
			in.ConfiguredMaxRounds = 2
		}, want: step(ResumeActionPromote, 3, 2, decA, "")},
		{name: "no configured maximum", base: atReview, mutate: cfg(0), code: ResumeRefusedRounds, detail: "not positive"},
	})
}

func TestDecideResumeWithTechnicalHandoff(t *testing.T) {
	runDecisionCases(t, []decisionCase{
		{name: "fix failure: findings again, label kept", base: atFix, mutate: holdFor(t, fixFailed), want: step(ResumeActionFix, 1, 3, decA, "")},
		{name: "incomplete fix", base: atFix, mutate: holdFor(t, fixIncomplete), want: step(ResumeActionFix, 1, 3, decA, "")},
		{name: "reviewer failure: review again", base: atReview, mutate: holdFor(t, reviewerFailed), want: step(ResumeActionReview, 1, 3, decA, "")},
		{name: "Ready failure: promotion only", base: atReady, mutate: func(in *ResumeInput) {
			in.Record.Effects[1].State = store.ReviewEffectAbsent
			holdFor(t, readyFailed)(in)
		}, want: step(ResumeActionPromote, 1, 3, decA, "")},
		{name: "reduced maximum still lifts the label", base: atFix, mutate: func(in *ResumeInput) {
			holdFor(t, fixFailed)(in)
			in.ConfiguredMaxRounds = 2
		}, want: step(ResumeActionFix, 1, 2, decA, "")},
		{name: "reduced maximum leaves no round", base: atFix, mutate: func(in *ResumeInput) {
			holdFor(t, fixFailed)(in)
			in.ConfiguredMaxRounds = 1
		}, code: ResumeRefusedRounds},
		{name: "escalation of a person's handoff", base: atFix, mutate: holdFor(t, roundsExhausted), code: ResumeRefusedHandoff, detail: "not proven"},
		{name: "label by hand, the record escalated nothing", base: atFix, mutate: func(in *ResumeInput) {
			holdFor(t, fixFailed)(in)
			in.Record.Escalation = nil
		}, code: ResumeRefusedHandoff},
		{name: "the escalation but no label on the pull request", base: atFix, mutate: func(in *ResumeInput) {
			holdFor(t, fixFailed)(in)
			in.Candidate.Evidence.Labels = []string{"agent:claude"}
		}, code: ResumeRefusedHandoff, detail: "no hold label"},
		{name: "needs-human-review beside a current escalation", base: atFix, mutate: func(in *ResumeInput) {
			holdFor(t, fixFailed)(in)
			in.Candidate.Evidence.Labels = []string{"agent:claude", handoffHold}
		}, code: ResumeRefusedHandoff},
		{name: "both hold labels", base: atFix, mutate: func(in *ResumeInput) {
			holdFor(t, fixFailed)(in)
			in.Candidate.Evidence.Labels = append(in.Candidate.Evidence.Labels, handoffHold)
		}, code: ResumeRefusedAutomationStopped},
		{name: "person's comment after the escalation", base: atFix, mutate: func(in *ResumeInput) {
			holdFor(t, fixFailed)(in)
			in.History.Comments = append(in.History.Comments, legacyComment(30, handoffMe, "stop"))
		}, code: ResumeRefusedHandoff},
		{name: "escalation comment reposted under another ID", base: atFix, mutate: func(in *ResumeInput) {
			holdFor(t, fixFailed)(in)
			in.History.Comments[1].ID = "IC_9"
		}, code: ResumeRefusedHandoff},
		{name: "label attach not confirmed", base: atFix, mutate: func(in *ResumeInput) {
			holdFor(t, fixFailed)(in)
			in.Record.Effects[2].State = store.ReviewEffectPending
		}, code: ResumeRefusedHandoff},
		{name: "unsettled push beside the escalation", base: atPush, mutate: holdFor(t, pushFailed), code: ResumeRefusedHandoff, detail: "not proven"},
	})
	d, err := DecideResume(func() ResumeInput {
		in := atFix(t)
		holdFor(t, fixFailed)(&in)
		return in
	}())
	if err != nil || d.Handoff == nil || d.Handoff.Source != HandoffFromRecord || d.Handoff.Label != handoffAuto || d.Handoff.EscalationCommentID != "IC_2" || d.Handoff.LabelEventID != "LE_1" {
		t.Fatalf("decision with a handoff = %+v, %v", d, err)
	}
	var proof *HandoffRefusal
	_, err = DecideResume(func() ResumeInput {
		in := atFix(t)
		holdFor(t, fixFailed)(&in)
		in.History.LabelEvents[0].Actor = handoffMe
		return in
	}())
	if !errors.As(err, &proof) || proof.Code != HandoffRefusedEvent {
		t.Errorf("error = %v; want the handoff refusal as the cause", err)
	}
}

func TestDecideResumeRecordProblems(t *testing.T) {
	loadErr := func(err error) func(*ResumeInput) {
		return func(in *ResumeInput) { in.RecordErr = err }
	}
	runDecisionCases(t, []decisionCase{
		{name: "corrupt record, even beside perfect legacy comments", base: func(*testing.T) ResumeInput { return legacyResume(handoff116()) }, mutate: loadErr(store.ErrReviewRecordCorrupt), code: ResumeRefusedRecord, detail: "corrupt"},
		{name: "unsupported schema", base: atReview, mutate: loadErr(store.ErrReviewRecordVersion), code: ResumeRefusedRecord, detail: "schema"},
		{name: "record of another pull request on disk", base: atReview, mutate: loadErr(store.ErrReviewRecordIdentity), code: ResumeRefusedRecord, detail: "another repository"},
		{name: "unreadable record", base: func(*testing.T) ResumeInput { return legacyResume(handoff116()) }, mutate: loadErr(errors.New("open /state/pr-116.json: permission denied")), code: ResumeRefusedRecord, detail: "could not be read"},
		{name: "wrapped missing record is the legacy case", base: func(*testing.T) ResumeInput { return legacyResume(handoff116()) }, mutate: loadErr(errors.Join(store.ErrReviewRecordMissing)), want: step(ResumeActionFix, 1, 3, decA, "")},
		{name: "no record and no error", base: atReview, mutate: func(in *ResumeInput) { in.Record = store.ReviewRecord{} }, code: ResumeRefusedRecord, detail: "holds no record"},
		{name: "an error beside a record is no record", base: atReview, mutate: loadErr(errors.New("boom")), code: ResumeRefusedRecord},
		{name: "record without a coverage claim", base: atReview, mutate: func(in *ResumeInput) { in.Record.Coverage = store.ReviewCoverageNone }, code: ResumeRefusedRecord, detail: "coverage"},
		{name: "record with lapsed coverage", base: atVerdict, mutate: func(in *ResumeInput) { in.Record.Coverage = store.ReviewCoverageLapsed }, code: ResumeRefusedRecord, detail: "coverage"},
		{name: "uncovered record never falls back to a perfect legacy pair", base: func(*testing.T) ResumeInput { return legacyResume(handoffStopped()) }, mutate: func(in *ResumeInput) {
			in.RecordErr = nil
			in.Record = store.ReviewRecord{Revision: 1, Repository: "o/r", PR: handoffPR, Issue: 3, Branch: "feat/issue-3-x", HeadSHA: decA}
		}, code: ResumeRefusedHandoff},
		{name: "record of another pull request", base: atReview, mutate: func(in *ResumeInput) { in.Record.PR = 117 }, code: ResumeRefusedRecord, detail: "another pull request"},
		{name: "record of another branch", base: atReview, mutate: func(in *ResumeInput) { in.Record.Branch = "feat/issue-4-y" }, code: ResumeRefusedRecord, detail: "branch"},
		{name: "record of another issue than the verified claim", base: atReview, mutate: func(in *ResumeInput) { in.Record.Issue = 4 }, code: ResumeRefusedRecord, detail: "issue"},
		{name: "verdict phase without a verdict", base: atVerdict, mutate: func(in *ResumeInput) { in.Record.Verdict = nil }, code: ResumeRefusedRecord, detail: "known phase"},
		{name: "fix phase of an approval", base: atFix, mutate: func(in *ResumeInput) { in.Record.Verdict.Verdict = store.ReviewVerdictApprove }, code: ResumeRefusedRecord, detail: "known phase"},
		{name: "unknown phase", base: atReview, mutate: func(in *ResumeInput) { in.Record.Phase = "later" }, code: ResumeRefusedRecord, detail: "known phase"},
		{name: "review phase with a verdict", base: atReview, mutate: func(in *ResumeInput) { in.Record.Verdict = &store.ReviewVerdict{Verdict: store.ReviewVerdictApprove} }, code: ResumeRefusedRecord, detail: "known phase"},
		{name: "review comment recorded before any verdict", base: atReview, mutate: func(in *ResumeInput) {
			in.Record.Effects = []store.ReviewEffect{commentEffect(t, ReviewMarker{Repo: "o/r", PR: handoffPR, HeadSHA: decA, Round: 1, Kind: ReviewMarkerReview}, store.ReviewEffectPending, "")}
		}, code: ResumeRefusedRecord, detail: "before any verdict"},
		{name: "push phase without its push", base: atPush, mutate: func(in *ResumeInput) { in.Record.Effects = in.Record.Effects[:1] }, code: ResumeRefusedRecord, detail: "no push of its fix commit"},
		{name: "push phase whose push names another commit", base: atPush, mutate: func(in *ResumeInput) { in.Record.FixSHA = decG }, code: ResumeRefusedRecord, detail: "no push of its fix commit"},
		{name: "any other write of the record is unsettled", base: atVerdict, mutate: func(in *ResumeInput) {
			in.Record.Effects = append(in.Record.Effects, store.ReviewEffect{Key: labelKey(decA, handoffAuto), Kind: store.ReviewEffectLabel, State: store.ReviewEffectPending, Round: 1, HeadSHA: decA, Target: handoffAuto})
		}, code: ResumeRefusedUnsettled, detail: "label write"},
	})
}

func TestDecideResumeCommentWrites(t *testing.T) {
	duplicate := func(in *ResumeInput) {
		c := in.History.Comments[0]
		c.ID, c.CreatedAt = "IC_dup", c.CreatedAt.Add(time.Minute)
		in.History.Comments = append(in.History.Comments, c)
	}
	pending := func(in *ResumeInput) {
		in.Record.Effects[0].State, in.Record.Effects[0].CommentID = store.ReviewEffectPending, ""
	}
	absent := func(in *ResumeInput) {
		in.Record.Effects[0].State, in.Record.Effects[0].CommentID = store.ReviewEffectAbsent, ""
	}
	runDecisionCases(t, []decisionCase{
		// The history is always consulted. A comment the record never named is
		// accepted only when its exact marker is found; its absence proves nothing.
		{name: "intent never saved, exact marker found: it was posted", base: atVerdict, mutate: func(in *ResumeInput) { in.Record.Effects = nil }, want: step(ResumeActionFix, 1, 3, decA, "")},
		{name: "intent never saved, exact marker found, approval", base: atApproval, mutate: func(in *ResumeInput) { in.Record.Effects = nil }, want: step(ResumeActionPromote, 1, 3, decA, "")},
		{name: "intent never saved, marker absent: a post is not excluded", base: atVerdict, mutate: func(in *ResumeInput) {
			in.Record.Effects = nil
			in.History.Comments = nil
		}, code: ResumeRefusedUnsettled, detail: "not recorded and its marker is absent"},
		{name: "intent never saved, marker edited", base: atVerdict, mutate: func(in *ResumeInput) {
			in.Record.Effects = nil
			in.History.Comments[0].Edited = true
		}, code: ResumeRefusedUnsettled, detail: "ambiguous"},
		{name: "after the fix started an unrecorded comment is refused", base: atFix, mutate: func(in *ResumeInput) { in.Record.Effects = nil }, code: ResumeRefusedUnsettled, detail: "not recorded although"},
		// A pending intent with the marker absent is published only when nothing
		// else could be the post: not a plain copy, not a copy without its marker.
		{name: "intent proven absent, plain post without a marker", base: atVerdict, mutate: func(in *ResumeInput) {
			absent(in)
			in.History.Comments[0].Body = formatReviewComment(1, 3, "codex", "m1", decA, store.ReviewVerdictRequestChanges, "missing tests", reviewResult(in.Record.Verdict).Comments)
		}, code: ResumeRefusedUnsettled, detail: "without its marker"},
		{name: "intent proven absent, marker stripped by an edit of the post", base: atVerdict, mutate: func(in *ResumeInput) {
			absent(in)
			c := &in.History.Comments[0]
			c.Body, c.Edited, c.LastEditedAt = strings.Split(c.Body, "\n\n<!--")[0], true, c.CreatedAt.Add(time.Minute)
		}, code: ResumeRefusedUnsettled, detail: "without its marker"},
		{name: "intent proven absent, an edited comment of the account may be the post", base: atVerdict, mutate: func(in *ResumeInput) {
			absent(in)
			in.History.Comments[0] = legacyComment(1, handoffBy, "short")
			in.History.Comments[0].Edited, in.History.Comments[0].LastEditedAt = true, handoffAt
		}, code: ResumeRefusedUnsettled, detail: "edited"},
		{name: "intent proven absent, a person quotes the review without its marker", base: atVerdict, mutate: func(in *ResumeInput) {
			absent(in)
			in.History.Comments = []github.PRComment{legacyComment(1, handoffMe, "> ## Automated review — round 1/3 of "+decA)}
		}, code: ResumeRefusedUnsettled, detail: "without its marker"},
		{name: "intent proven absent, edit of an unrelated comment of a person is harmless", base: atVerdict, mutate: func(in *ResumeInput) {
			absent(in)
			old := legacyComment(0, handoffMe, "looks fine so far")
			old.Edited, old.LastEditedAt = true, handoffAt
			in.History.Comments = []github.PRComment{old}
		}, want: step(ResumeActionPublishReview, 1, 3, decA, "")},
		{name: "intent proven absent and a review of another head: it has no time to be ordered by", base: atVerdict, mutate: func(in *ResumeInput) {
			absent(in)
			in.History.Comments = []github.PRComment{legacyComment(1, handoffBy, formatReviewComment(1, 3, "codex", "m1", decB, store.ReviewVerdictRequestChanges, "x", nil))}
		}, code: ResumeRefusedUnsettled, detail: "another head"},
		{name: "intent proven absent and a review of another head by a person", base: atVerdict, mutate: func(in *ResumeInput) {
			absent(in)
			in.History.Comments = []github.PRComment{legacyComment(1, handoffMe, formatReviewComment(1, 3, "codex", "m1", decB, store.ReviewVerdictRequestChanges, "x", nil))}
		}, want: step(ResumeActionPublishReview, 1, 3, decA, "")},
		{name: "confirmed, but the comment was deleted", base: atVerdict, mutate: func(in *ResumeInput) { in.History.Comments = nil }, code: ResumeRefusedUnsettled, detail: "no longer"},
		{name: "confirmed, but reposted under another ID", base: atVerdict, mutate: func(in *ResumeInput) { in.History.Comments[0].ID = "IC_9" }, code: ResumeRefusedUnsettled, detail: "another review comment"},
		{name: "confirmed, but edited", base: atVerdict, mutate: func(in *ResumeInput) { in.History.Comments[0].Edited = true }, code: ResumeRefusedUnsettled, detail: "ambiguous"},
		{name: "pending and a second copy", base: atVerdict, mutate: func(in *ResumeInput) {
			pending(in)
			duplicate(in)
		}, code: ResumeRefusedUnsettled, detail: "ambiguous"},
		{name: "pending and a copy of another author", base: atVerdict, mutate: func(in *ResumeInput) {
			pending(in)
			in.History.Comments[0].Author = handoffMe
		}, code: ResumeRefusedUnsettled, detail: "ambiguous"},
		{name: "pending and a quoted marker of a person", base: atVerdict, mutate: func(in *ResumeInput) {
			pending(in)
			in.History.Comments = []github.PRComment{legacyComment(1, handoffMe, "see > "+decisionInputMarker(t))}
		}, code: ResumeRefusedUnsettled, detail: "ambiguous"},
		{name: "proven absent, yet posted", base: atVerdict, mutate: func(in *ResumeInput) {
			in.Record.Effects[0].State, in.Record.Effects[0].CommentID = store.ReviewEffectAbsent, ""
		}, code: ResumeRefusedUnsettled, detail: "absent but it is posted"},
		{name: "effect of another round", base: atVerdict, mutate: func(in *ResumeInput) { in.Record.Effects[0].Round = 2 }, code: ResumeRefusedRecord, detail: "another effect, round or head"},
		{name: "effect of another kind", base: atVerdict, mutate: func(in *ResumeInput) { in.Record.Effects[0].Kind = store.ReviewEffectLabel }, code: ResumeRefusedRecord, detail: "another effect, round or head"},
		{name: "after the fix started the comment must be confirmed", base: atFix, mutate: func(in *ResumeInput) { pending(in) }, code: ResumeRefusedUnsettled, detail: "not confirmed"},
		{name: "after the push the comment must be confirmed", base: atPush, mutate: func(in *ResumeInput) { pending(in) }, code: ResumeRefusedUnsettled, detail: "not confirmed"},
		{name: "after the approval the comment must be confirmed", base: atReady, mutate: func(in *ResumeInput) {
			pending(in)
			in.Record.Effects[1].State = store.ReviewEffectAbsent
		}, code: ResumeRefusedUnsettled, detail: "not confirmed"},
		{name: "the fix phase never publishes", base: atFix, mutate: func(in *ResumeInput) { in.History.Comments = nil }, code: ResumeRefusedUnsettled, detail: "no longer"},

		{name: "the comment cannot be rendered", base: atVerdict, mutate: func(in *ResumeInput) { in.Record.Verdict.Summary = "a quoted df:v1: marker" }, code: ResumeRefusedRecord, detail: "rendered"},
		{name: "the budget of the comment is the recorded one", base: atVerdict, mutate: func(in *ResumeInput) { in.Record.MaxRounds = 2 }, code: ResumeRefusedUnsettled, detail: "ambiguous"},
	})
}

// reviewComment is a review comment of the fixture for round and head, as the
// loop posts it (marked) or as an older build or a stripped edit leaves it.
func reviewComment(t *testing.T, round int, head string, marked bool) github.PRComment {
	t.Helper()
	body := formatReviewComment(round, 3, "codex", "m1", head, store.ReviewVerdictRequestChanges, "missing tests", requestChanges().Comments)
	if marked {
		var err error
		if body, err = MarkReviewBody(body, ReviewMarker{Repo: "o/r", PR: handoffPR, HeadSHA: head, Round: round, Kind: ReviewMarkerReview}); err != nil {
			t.Fatal(err)
		}
	}
	return legacyComment(5, handoffBy, body)
}

// TestDecideResumeNeverReviewsAHeadTheHistoryShowsReviewed: a record that still
// says "review" while the fresh history already holds the review of that head
// (a lost save, a stripped marker, a repaired or fixed head) is stale, and
// reviewing again would post the round twice.
func TestDecideResumeNeverReviewsAHeadTheHistoryShowsReviewed(t *testing.T) {
	shown := func(round int, head string, marked bool) func(*ResumeInput) {
		return func(in *ResumeInput) {
			in.History.Comments = append(in.History.Comments, reviewComment(t, round, head, marked))
		}
	}
	repaired := func(in *ResumeInput) {
		in.Record.HeadSHA = decB
		in.Record.Effects = []store.ReviewEffect{repairEffect(1, decA, decB, store.ReviewEffectConfirmed)}
		moveHead(in, decB)
	}
	both := func(fs ...func(*ResumeInput)) func(*ResumeInput) {
		return func(in *ResumeInput) {
			for _, f := range fs {
				f(in)
			}
		}
	}
	runDecisionCases(t, []decisionCase{
		{name: "marked review of the round and head", base: atReview, mutate: shown(1, decA, true), code: ResumeRefusedUnsettled, detail: "already shows"},
		{name: "plain copy of the review", base: atReview, mutate: shown(1, decA, false), code: ResumeRefusedUnsettled, detail: "already shows"},
		{name: "marker of a later round at the head", base: atReview, mutate: shown(2, decA, true), code: ResumeRefusedUnsettled, detail: "already shows"},
		{name: "review of the head by a person's quote", base: atReview, mutate: func(in *ResumeInput) {
			in.History.Comments = append(in.History.Comments, legacyComment(5, handoffMe, "> ## Automated review — round 1/3 of "+decA))
		}, code: ResumeRefusedUnsettled, detail: "already shows"},
		{name: "review of another head is history", base: atReview, mutate: shown(1, decB, true), want: step(ResumeActionReview, 1, 3, decA, "")},
		{name: "repaired head already reviewed", base: atReview, mutate: both(repaired, shown(1, decB, true)), code: ResumeRefusedUnsettled, detail: "already shows"},
		{name: "repaired head not yet reviewed, old review missing from the record", base: atReview, mutate: both(repaired, shown(1, decA, true)), code: ResumeRefusedUnsettled, detail: "unaccounted review"},
		{name: "recorded head reviewed, remote repaired past it", base: atReview, mutate: both(func(in *ResumeInput) {
			in.Record.Effects = []store.ReviewEffect{repairEffect(1, decA, decB, store.ReviewEffectConfirmed)}
			moveHead(in, decB)
		}, shown(1, decA, true)), code: ResumeRefusedUnsettled, detail: "already shows"},
		{name: "approval made stale by a repair, new head already reviewed", base: atApproval, mutate: both(func(in *ResumeInput) {
			in.Record.Effects = append(in.Record.Effects, repairEffect(1, decA, decB, store.ReviewEffectConfirmed))
			moveHead(in, decB)
		}, shown(2, decB, true)), code: ResumeRefusedUnsettled, detail: "already shows"},
		{name: "fix landed, fixed head already reviewed as round 2", base: atPush, mutate: both(func(in *ResumeInput) { moveHead(in, decF) }, shown(2, decF, true)), code: ResumeRefusedUnsettled, detail: "follows the found one"},
		{name: "fix landed, only the fixed round's findings are history", base: atPush, mutate: func(in *ResumeInput) { moveHead(in, decF) }, want: step(ResumeActionReview, 2, 3, decF, "")},
	})
}

// TestDecideResumeKeepsTheBudgetOfTheComment: a lowered configured maximum lowers
// what a review may still do, never what the stored review comment says, so a
// publication still renders and finds the comment that carries its marker.
func TestDecideResumeKeepsTheBudgetOfTheComment(t *testing.T) {
	in := atApproval(t)
	posted := in.History.Comments[0].Body
	in.Record.Effects[0].State, in.Record.Effects[0].CommentID = store.ReviewEffectAbsent, ""
	in.History.Comments = nil
	in.ConfiguredMaxRounds = 2
	d, err := DecideResume(in)
	if err != nil || d.Action != ResumeActionPublishReview || d.MaxRounds != 2 || d.RecordedMax != 3 {
		t.Fatalf("decision = %+v, %v", d, err)
	}
	render := func(budget int) string {
		body, err := MarkReviewBody(formatReviewComment(d.Round, budget, d.Provider, d.Model, d.HeadSHA, d.Review.Verdict, d.Review.Summary, d.Review.Comments),
			ReviewMarker{Repo: "o/r", PR: handoffPR, HeadSHA: d.HeadSHA, Round: d.Round, Kind: ReviewMarkerReview})
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	if render(d.RecordedMax) != posted || render(d.MaxRounds) == posted {
		t.Error("the recorded budget must render the comment of the original review, the lowered one must not")
	}
	legacy, err := DecideResume(func() ResumeInput { in := legacyResume(handoff116()); in.ConfiguredMaxRounds = 2; return in }())
	if err != nil || legacy.MaxRounds != 2 || legacy.RecordedMax != 3 {
		t.Errorf("legacy decision = %+v, %v", legacy, err)
	}
}

// decisionInputMarker is the marker line of the fixture's review comment.
func decisionInputMarker(t *testing.T) string {
	t.Helper()
	body := atVerdict(t).History.Comments[0].Body
	return body[strings.Index(body, "<!--"):]
}

func TestDecideResumeHeadChains(t *testing.T) {
	// repair pushes the factory made to reach a mergeable head, in order.
	repair := func(from, to string, state store.ReviewEffectState) store.ReviewEffect {
		return repairEffect(1, from, to, state)
	}
	with := func(base func(*testing.T) ResumeInput, head string, effects ...store.ReviewEffect) func(*testing.T) ResumeInput {
		return func(t *testing.T) ResumeInput {
			in := base(t)
			in.Record.Effects = append(in.Record.Effects, effects...)
			moveHead(&in, head)
			return in
		}
	}
	runDecisionCases(t, []decisionCase{
		{name: "repair after the approval: the verdict does not cover the new head", base: with(atApproval, decB, repair(decA, decB, store.ReviewEffectConfirmed)), want: step(ResumeActionReview, 1, 3, decB, "")},
		{name: "repair landed but unconfirmed", base: with(atApproval, decB, repair(decA, decB, store.ReviewEffectPending)), want: step(ResumeActionReview, 1, 3, decB, "")},
		{name: "repair before the first round, record at the repaired head", base: func(t *testing.T) ResumeInput {
			in := atReview(t)
			in.Record.HeadSHA = decB
			in.Record.Effects = []store.ReviewEffect{repair(decA, decB, store.ReviewEffectConfirmed)}
			moveHead(&in, decB)
			return in
		}, want: step(ResumeActionReview, 1, 3, decB, "")},
		{name: "repair recorded at the old head of a review phase", base: with(atReview, decB, repair(decA, decB, store.ReviewEffectConfirmed)), want: step(ResumeActionReview, 1, 3, decB, "")},
		{name: "two chained repairs", base: with(atApproval, decG, repair(decA, decB, store.ReviewEffectConfirmed), repair(decB, decG, store.ReviewEffectConfirmed)), want: step(ResumeActionReview, 1, 3, decG, "")},
		{name: "fix, then a repair of the fixed head", base: with(atPush, decG, repair(decF, decG, store.ReviewEffectConfirmed)), mutate: func(in *ResumeInput) { in.Record.Effects[1].State = store.ReviewEffectConfirmed }, want: step(ResumeActionReview, 2, 3, decG, "")},
		{name: "fix, then a repair that landed unconfirmed", base: with(atPush, decG, repair(decF, decG, store.ReviewEffectPending)), mutate: func(in *ResumeInput) { in.Record.Effects[1].State = store.ReviewEffectConfirmed }, want: step(ResumeActionReview, 2, 3, decG, "")},
		{name: "fix landed unconfirmed, the repair after it confirmed", base: with(atPush, decG, repair(decF, decG, store.ReviewEffectConfirmed)), code: ResumeRefusedUnsettled, detail: "not confirmed"},
		{name: "confirmed repair missing on the remote", base: with(atPush, decF, repair(decF, decG, store.ReviewEffectConfirmed)), mutate: func(in *ResumeInput) { in.Record.Effects[1].State = store.ReviewEffectConfirmed }, code: ResumeRefusedForeign, detail: "not on the remote"},
		{name: "repair intended but not landed is never retried", base: with(atPush, decF, repair(decF, decG, store.ReviewEffectPending)), mutate: func(in *ResumeInput) { in.Record.Effects[1].State = store.ReviewEffectConfirmed }, code: ResumeRefusedUnsettled, detail: "pending fix push"},
		{name: "repair intended before the first round, not landed", base: func(t *testing.T) ResumeInput {
			in := atReview(t)
			in.Record.Effects = []store.ReviewEffect{repair(decA, decB, store.ReviewEffectPending)}
			return in
		}, code: ResumeRefusedUnsettled, detail: "pending fix push"},
		{name: "repair after a request for changes", base: with(atVerdict, decB, repair(decA, decB, store.ReviewEffectConfirmed)), code: ResumeRefusedRecord, detail: "request for changes"},
		{name: "repair after the fix started", base: with(atFix, decB, repair(decA, decB, store.ReviewEffectConfirmed)), code: ResumeRefusedRecord, detail: "does not fit the fix phase"},
		{name: "repair after the approval was saved", base: with(atReady, decB, repair(decA, decB, store.ReviewEffectConfirmed)), code: ResumeRefusedRecord, detail: "does not fit the approved phase"},
		{name: "a repair as the first push of the push phase", base: with(atPush, decB, repair(decA, decB, store.ReviewEffectConfirmed)), mutate: func(in *ResumeInput) {
			in.Record.Effects = in.Record.Effects[:1]
			in.Record.Effects = append(in.Record.Effects, repair(decA, decB, store.ReviewEffectConfirmed))
		}, code: ResumeRefusedRecord, detail: "does not fit the push phase"},
		{name: "a fix push in a phase before the fix", base: with(atApproval, decF, pushEffect(1, decA, decF, store.ReviewEffectConfirmed)), code: ResumeRefusedRecord, detail: "does not fit the verdict phase"},

		// Foreign commits and a rewritten branch.
		{name: "remote ahead by a commit the record does not know", base: atReview, mutate: func(in *ResumeInput) { moveHead(in, decB) }, code: ResumeRefusedForeign, detail: "record explains"},
		{name: "foreign commit on top of the fix", base: atPush, mutate: func(in *ResumeInput) { moveHead(in, decB) }, code: ResumeRefusedForeign, detail: "record explains"},
		{name: "foreign commit on top of an approval", base: atReady, mutate: func(in *ResumeInput) { moveHead(in, decB) }, code: ResumeRefusedForeign},
		{name: "remote behind the head of the record", base: with(atReview, decA, repair(decA, decB, store.ReviewEffectConfirmed)), mutate: func(in *ResumeInput) { in.Record.HeadSHA = decB }, code: ResumeRefusedForeign, detail: "behind"},
		{name: "confirmed fix push, remote at the reviewed head", base: atPush, mutate: func(in *ResumeInput) { in.Record.Effects[1].State = store.ReviewEffectConfirmed }, code: ResumeRefusedForeign, detail: "not on the remote"},
		{name: "remote at neither the reviewed head nor the fix", base: atPush, mutate: func(in *ResumeInput) { moveHead(in, decG) }, code: ResumeRefusedForeign},
		{name: "fix push proven absent, yet on the remote", base: atPush, mutate: func(in *ResumeInput) {
			in.Record.Effects[1].State = store.ReviewEffectAbsent
			moveHead(in, decF)
		}, code: ResumeRefusedUnsettled, detail: "not confirmed"},

		// Chains that do not link are conflicting evidence.
		{name: "push effect with an unknown key", base: atPush, mutate: func(in *ResumeInput) { in.Record.Effects[1].Key = "push:other" }, code: ResumeRefusedRecord, detail: "one chain"},
		{name: "push to a commit that is no commit", base: atPush, mutate: func(in *ResumeInput) {
			in.Record.Effects[1].Target = "abc"
			in.Record.Effects[1].Key = pushKey(decA, "abc")
		}, code: ResumeRefusedRecord, detail: "one chain"},
		{name: "pushes that do not link", base: atPush, mutate: func(in *ResumeInput) {
			in.Record.Effects = append(in.Record.Effects, repair(decB, decG, store.ReviewEffectPending))
		}, code: ResumeRefusedRecord, detail: "one chain"},
		{name: "chain that loops back", base: atPush, mutate: func(in *ResumeInput) {
			in.Record.Effects[1].State = store.ReviewEffectConfirmed
			in.Record.Effects = append(in.Record.Effects, repair(decF, decA, store.ReviewEffectConfirmed))
		}, code: ResumeRefusedRecord, detail: "one chain"},
		{name: "chain that never reaches the record's head", base: atPush, mutate: func(in *ResumeInput) { in.Record.HeadSHA = decG }, code: ResumeRefusedRecord, detail: "do not lead"},
		{name: "two pushes beyond the remote head", base: atPush, mutate: func(in *ResumeInput) {
			in.Record.Effects = append(in.Record.Effects, repair(decF, decG, store.ReviewEffectAbsent))
		}, code: ResumeRefusedUnsettled, detail: "several"},
	})
}

func TestDecideResumeEvidenceProblems(t *testing.T) {
	runDecisionCases(t, []decisionCase{
		{name: "head moved since it was observed", base: atVerdict, mutate: func(in *ResumeInput) { in.Candidate.Head = decB }, code: ResumeRefusedHeadChanged},
		{name: "Ready already", base: atVerdict, mutate: func(in *ResumeInput) { in.Candidate.Evidence.Draft = false }, code: ResumeRefusedNotDraft},
		{name: "merge conflicts", base: atVerdict, mutate: func(in *ResumeInput) { in.Candidate.Evidence.Mergeable = github.MergeableConflicting }, code: ResumeRefusedConflict},
		{name: "mergeability unknown", base: atVerdict, mutate: func(in *ResumeInput) { in.Candidate.Evidence.Mergeable = github.MergeableUnknown }, code: ResumeRefusedMergeabilityUnknown},
		{name: "fork", base: atVerdict, mutate: func(in *ResumeInput) { in.Candidate.Evidence.CrossRepository = true }, code: ResumeRefusedFork},
		{name: "author is not the factory", base: atVerdict, mutate: func(in *ResumeInput) { in.Candidate.Evidence.Author = handoffMe }, code: ResumeRefusedAuthor},
		{name: "no verified claim", base: atVerdict, mutate: func(in *ResumeInput) { in.Candidate.Claim = github.PRIssueClaim{} }, code: ResumeRefusedClaim},
		{name: "pending review request", base: atVerdict, mutate: func(in *ResumeInput) {
			in.Candidate.Evidence.ReviewRequests = []github.PRReviewer{{Type: "User", Name: "reviewer-1"}}
		}, code: ResumeRefusedReviewRequested},
		{name: "human hold", base: atVerdict, mutate: func(in *ResumeInput) {
			in.Candidate.Evidence.Labels = []string{"agent:claude", handoffHold}
		}, code: ResumeRefusedHandoff, detail: "not proven"},
		{name: "history of another pull request", base: atVerdict, mutate: func(in *ResumeInput) { in.History.Number = 117 }, code: ResumeRefusedEvidence, detail: "another pull request"},
		{name: "history read by another account", base: atVerdict, mutate: func(in *ResumeInput) { in.History.Viewer = "other-bot" }, code: ResumeRefusedEvidence, detail: "another account"},
		{name: "history of another head", base: atVerdict, mutate: func(in *ResumeInput) { in.History.HeadSHA = decB }, code: ResumeRefusedEvidence, detail: "expected head"},
		{name: "comment without an ID", base: atVerdict, mutate: func(in *ResumeInput) { in.History.Comments[0].ID = "" }, code: ResumeRefusedEvidence, detail: "no ID"},
		{name: "comment without a time", base: atVerdict, mutate: func(in *ResumeInput) { in.History.Comments[0].CreatedAt = time.Time{} }, code: ResumeRefusedEvidence, detail: "creation time"},
	})
}

// loopResume is the evidence a later owner reads after the real review loop
// stopped: the record the loop saved, the comments it posted and, for a
// label, the label event one second after its last comment.
func loopResume(t *testing.T, rl *recordedLoop, w *commentWorld, label string) ResumeInput {
	t.Helper()
	head := w.gh.publishedHead()
	rec, loadErr := rl.recs.Load(9)
	c := resumeCandidate()
	c.Number, c.Head = 9, head
	c.Evidence.Number, c.Evidence.URL, c.Evidence.HeadSHA, c.Evidence.HeadRef = 9, testPRURL, head, "feat/issue-7-x"
	c.Evidence.Viewer, c.Evidence.Author, c.Evidence.Labels = w.viewer, w.viewer, []string{"agent:claude"}
	c.Claim.PRNumber, c.Claim.PRURL, c.Claim.HeadRef, c.Claim.HeadSHA, c.Claim.IssueNumber = 9, testPRURL, "feat/issue-7-x", head, 7
	h, err := w.history(context.Background(), "o/r", 9, head)
	if err != nil {
		t.Fatal(err)
	}
	if label != "" {
		c.Evidence.Labels = append(c.Evidence.Labels, label)
		at := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
		if n := len(h.Comments); n > 0 {
			at = h.Comments[n-1].CreatedAt
		}
		h.LabelEvents = []github.PRLabelEvent{labelEvent("LE_1", label, w.viewer, at.Add(time.Second))}
	}
	return ResumeInput{Candidate: c, History: h, Record: rec, RecordErr: loadErr, ConfiguredMaxRounds: 3}
}

func wantRefusal(t *testing.T, in ResumeInput, code ResumeRefusalCode, detail string) {
	t.Helper()
	got, err := DecideResume(in)
	var refusal *ResumeRefusal
	if !errors.As(err, &refusal) || refusal.Code != code || !strings.Contains(refusal.Detail, detail) {
		t.Fatalf("error = %v; want %q containing %q (decision %+v)", err, code, detail, got)
	}
}

func wantDecision(t *testing.T, in ResumeInput, want ResumeDecision) ResumeDecision {
	t.Helper()
	got, err := DecideResume(in)
	if err != nil {
		t.Fatalf("refused: %v", err)
	}
	if got.Action != want.Action || got.Round != want.Round || got.MaxRounds != want.MaxRounds || got.HeadSHA != want.HeadSHA || got.FixSHA != want.FixSHA {
		t.Fatalf("decision = %s round %d/%d head %s fix %s; want %s round %d/%d head %s fix %s",
			got.Action, got.Round, got.MaxRounds, got.HeadSHA, got.FixSHA, want.Action, want.Round, want.MaxRounds, want.HeadSHA, want.FixSHA)
	}
	return got
}

// TestDecideResumeOfRealLoopRecords feeds the decision what the real review loop
// leaves behind when it stops, so a change of a key, a phase or an effect in
// the writers breaks the reader here.
func TestDecideResumeOfRealLoopRecords(t *testing.T) {
	a, f := publishedSHA(0), publishedSHA(1)
	t.Run("fix failure escalation", func(t *testing.T) {
		in := hostHandoff(t)
		got := wantDecision(t, ResumeInput{Candidate: in.Candidate, History: in.History, Record: *in.Record, ConfiguredMaxRounds: 3}, step(ResumeActionFix, 1, 3, a, ""))
		if got.Handoff == nil || got.Handoff.Source != HandoffFromRecord || !reflect.DeepEqual(got.Review.Comments, requestChanges().Comments) {
			t.Errorf("decision = %+v", got)
		}
	})
	t.Run("canceled during the review", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		rev := &fakeReviewer{results: []*runner.ReviewResult{nil}, errs: []error{context.Canceled}, onCall: cancel}
		rl, w := newMarkedLoop(t, 3, rev, successCoder())
		if got := rl.run(ctx); got != reviewCanceled {
			t.Fatalf("outcome = %v", got)
		}
		wantDecision(t, loopResume(t, rl, w, ""), step(ResumeActionReview, 1, 3, a, ""))
	})
	t.Run("canceled while posting a verdict", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			result  *runner.ReviewResult
			landed  bool
			want    ResumeAction
			refused bool
		}{
			{"changes requested, post landed, response lost", requestChanges(), true, ResumeActionFix, false},
			{"approval, post landed, response lost", approve(), true, ResumeActionPromote, false},
			{"changes requested, outcome unknown", requestChanges(), false, "", true},
			{"approval, outcome unknown", approve(), false, "", true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				rl, w := newMarkedLoop(t, 3, &fakeReviewer{results: []*runner.ReviewResult{tc.result}}, successCoder())
				rl.comment = func(_ context.Context, _, _, body string) error {
					if tc.landed {
						w.add(w.viewer, body)
					}
					cancel()
					return context.Canceled
				}
				if got := rl.run(ctx); got != reviewCanceled {
					t.Fatalf("outcome = %v", got)
				}
				in := loopResume(t, rl, w, "")
				if tc.refused {
					// The post may still be in flight, so absence alone is no reason to post again.
					wantRefusal(t, in, ResumeRefusedUnsettled, "in flight")
					return
				}
				wantDecision(t, in, step(tc.want, 1, 3, a, ""))
			})
		}
	})
	t.Run("canceled during the Developer", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		coder := successCoder()
		rl, w := newMarkedLoop(t, 3, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}, coder)
		coder.onCall = cancel
		if got := rl.run(ctx); got != reviewCanceled {
			t.Fatalf("outcome = %v", got)
		}
		wantDecision(t, loopResume(t, rl, w, ""), step(ResumeActionFix, 1, 3, a, ""))
	})
	t.Run("canceled during the push", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			landed bool
			want   ResumeDecision
		}{
			{"push lost", false, ResumeDecision{}},
			{"push landed, response lost", true, step(ResumeActionReview, 2, 3, f, "")},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				gh := &fakeGH{}
				rl, w := newMarkedLoopOn(t, 3, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}, successCoder(), gh)
				probe := probePushes(rl, gh)
				probe.after = func(int, string, error) (string, error) {
					cancel()
					return "", ctx.Err()
				}
				if got := rl.run(ctx); got != reviewCanceled {
					t.Fatalf("outcome = %v", got)
				}
				if !tc.landed {
					gh.remoteHead = ""
					wantRefusal(t, loopResume(t, rl, w, ""), ResumeRefusedUnsettled, "")
					return
				}
				wantDecision(t, loopResume(t, rl, w, ""), tc.want)
			})
		}
	})
	t.Run("canceled while marking Ready", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			applied bool
			draft   func(actual bool) bool
			code    ResumeRefusalCode
		}{
			{"the write landed: GitHub shows Ready", true, func(actual bool) bool { return actual }, ResumeRefusedNotDraft},
			{"the write landed and a person made it a Draft again", true, func(bool) bool { return true }, ResumeRefusedUnsettled},
			{"the write outcome is unknown beside a Draft", false, func(actual bool) bool { return actual }, ResumeRefusedUnsettled},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				p := newPromotionLoop(t, true, 3, &fakeReviewer{results: []*runner.ReviewResult{approve()}})
				race := p.race(tc.applied, context.Canceled)
				race.onWrite = cancel
				if got := p.run(ctx); got != reviewCanceled {
					t.Fatalf("outcome = %v", got)
				}
				snap, err := race.snapshot(context.Background(), "o/r", testPRURL)
				if err != nil {
					t.Fatal(err)
				}
				in := loopResume(t, p.recordedLoop, p.world, "")
				in.Candidate.Evidence.Draft = tc.draft(snap.IsDraft)
				wantRefusal(t, in, tc.code, "")
			})
		}
	})
	t.Run("push failure lapses the record, so comments never rescue it", func(t *testing.T) {
		gh := &fakeGH{pushErr: errors.New("rejected")}
		rl, w := newMarkedLoopOn(t, 3, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}, successCoder(), gh)
		probePushes(rl, gh)
		if got := rl.run(context.Background()); got != reviewEscalated || len(gh.labels) != 1 {
			t.Fatalf("outcome = %v, labels = %v", got, gh.labels)
		}
		_, err := DecideResume(loopResume(t, rl, w, automationStoppedLabel))
		var proof *HandoffRefusal
		if !errors.As(err, &proof) || proof.Code != HandoffRefusedRecord || !strings.Contains(proof.Detail, "coverage") {
			t.Errorf("error = %v; want a refusal of the uncovered record", err)
		}
	})
}

// TestDecideResumeCarriesTheReviewOfEveryStepThatNeedsIt: the stored verdict
// reaches exactly the fix, the publication and the promotion, from a legacy
// pair and from a record alike, and never a review or a push.
func TestDecideResumeCarriesTheReviewOfEveryStepThatNeedsIt(t *testing.T) {
	inputs := map[string]ResumeInput{
		"legacy fix":     legacyResume(handoff116()),
		"record fix":     atVerdict(t),
		"record promote": atApproval(t),
		"record publish": func() ResumeInput {
			in := atApproval(t)
			in.Record.Effects[0].State, in.Record.Effects[0].CommentID = store.ReviewEffectAbsent, ""
			in.History.Comments = nil
			return in
		}(),
		"record review":     atReview(t),
		"record push fix":   atPreservedPush(t),
		"record next round": func() ResumeInput { in := atPush(t); moveHead(&in, decF); return in }(),
	}
	for name, in := range inputs {
		t.Run(name, func(t *testing.T) {
			d, err := DecideResume(in)
			if err != nil {
				t.Fatalf("refused: %v", err)
			}
			wantReview := d.Action == ResumeActionFix || d.Action == ResumeActionPublishReview || d.Action == ResumeActionPromote
			if has := d.Review != nil; has != wantReview || (d.Provider != "") != wantReview || (d.Review != nil && d.Review.Verdict == "") {
				t.Errorf("%s carries provider %q, model %q, review %+v", d.Action, d.Provider, d.Model, d.Review)
			}
		})
	}
}

// TestDecideResumeRefusesSupersededOrCompetedApprovals: an exact approval found
// by its marker is not enough when another comment of the history also shows a
// review of the same head, whatever its marker.
func TestDecideResumeRefusesSupersededOrCompetedApprovals(t *testing.T) {
	later := func(c func(*testing.T) github.PRComment) func(*ResumeInput) {
		return func(in *ResumeInput) {
			in.History.Comments = append(in.History.Comments, c(t))
		}
	}
	competing := func(round int, marked bool) func(*testing.T) github.PRComment {
		return func(t *testing.T) github.PRComment { return reviewComment(t, round, decA, marked) }
	}
	absentReady := func(in *ResumeInput) { in.Record.Effects[1].State = store.ReviewEffectAbsent }
	runDecisionCases(t, []decisionCase{
		{name: "approval alone", base: atApproval, want: step(ResumeActionPromote, 1, 3, decA, "")},
		{name: "later request_changes of the same head under another marker", base: atApproval, mutate: later(competing(2, true)), code: ResumeRefusedUnsettled, detail: "superseded"},
		{name: "later request_changes of the same head without a marker", base: atApproval, mutate: later(competing(1, false)), code: ResumeRefusedUnsettled, detail: "superseded"},
		{name: "later request_changes of the same head under the same round marker", base: atApproval, mutate: later(competing(1, true)), code: ResumeRefusedUnsettled, detail: "ambiguous"},
		{name: "a person's stripped copy of a review of the head", base: atApproval, mutate: func(in *ResumeInput) {
			in.History.Comments = append(in.History.Comments, legacyComment(5, handoffMe, "## Automated review — round 2/3\n\n**Reviewed commit:** `"+decA+"`"))
		}, code: ResumeRefusedUnsettled, detail: "superseded"},
		{name: "changes requested, then a later approval of the same head", base: atVerdict, mutate: later(func(t *testing.T) github.PRComment {
			c := reviewComment(t, 2, decA, true)
			c.Body = strings.Replace(c.Body, "request_changes", "approve", 1)
			return c
		}), code: ResumeRefusedUnsettled, detail: "superseded"},
		{name: "approved phase with a later request_changes", base: atReady, mutate: func(in *ResumeInput) {
			absentReady(in)
			later(competing(2, true))(in)
		}, code: ResumeRefusedUnsettled, detail: "superseded"},
		// A review of another head decides by chronology: before the approval it
		// is history, after it (or in its second) the head may have come back.
		{name: "review of another head before the approval is history", base: atApproval, mutate: func(in *ResumeInput) {
			c := reviewComment(t, 1, decB, true)
			c.ID, c.CreatedAt = "IC_0", in.History.Comments[0].CreatedAt.Add(-time.Minute)
			in.History.Comments = append([]github.PRComment{c}, in.History.Comments...)
		}, want: step(ResumeActionPromote, 1, 3, decA, "")},
		{name: "request_changes of another head after the approval, head back at the approved one", base: atApproval, mutate: later(func(t *testing.T) github.PRComment { return reviewComment(t, 2, decB, true) }), code: ResumeRefusedUnsettled, detail: "superseded"},
		{name: "review of another head in the second of the approval", base: atApproval, mutate: func(in *ResumeInput) {
			c := reviewComment(t, 2, decB, true)
			c.ID, c.CreatedAt = "IC_0", in.History.Comments[0].CreatedAt
			in.History.Comments = append([]github.PRComment{c}, in.History.Comments...)
		}, code: ResumeRefusedUnsettled, detail: "superseded"},
		{name: "unmarked review of another head after the approval", base: atApproval, mutate: later(func(t *testing.T) github.PRComment { return reviewComment(t, 2, decB, false) }), code: ResumeRefusedUnsettled, detail: "superseded"},
		{name: "later review of another head by a person is not the factory's", base: atApproval, mutate: func(in *ResumeInput) {
			c := reviewComment(t, 2, decB, true)
			c.Author = handoffMe
			in.History.Comments = append(in.History.Comments, c)
		}, want: step(ResumeActionPromote, 1, 3, decA, "")},
	})
}

// The original handoff stays valid when the remote reaches an explained fix
// head. A repair after a failed push is outside the ordinary writer's order:
// it exits on the push failure before entering the next conflict gate.
func TestDecideResumeAfterRecordedPushesOfAHeldHandoff(t *testing.T) {
	held := func(reason escalationReason, effects ...store.ReviewEffect) func(*testing.T) ResumeInput {
		return func(t *testing.T) ResumeInput {
			in := atPush(t)
			in.Record.Effects = in.Record.Effects[:1]
			in.Record.Effects = append(in.Record.Effects, effects...)
			holdFor(t, reason)(&in)
			return in
		}
	}
	push := func(state store.ReviewEffectState) store.ReviewEffect { return pushEffect(1, decA, decF, state) }
	toFix := func(in *ResumeInput) { moveHead(in, decF) }
	runDecisionCases(t, []decisionCase{
		{name: "restart after the fix push landed, confirmed", base: held(pushFailed, push(store.ReviewEffectConfirmed)), mutate: toFix, want: step(ResumeActionReview, 2, 3, decF, "")},
		{name: "restart after the fix push landed, unconfirmed", base: held(pushFailed, push(store.ReviewEffectPending)), mutate: toFix, want: step(ResumeActionReview, 2, 3, decF, "")},
		{name: "unsupported repair after a failed fix push", base: held(pushFailed, push(store.ReviewEffectConfirmed), repairEffect(1, decF, decG, store.ReviewEffectConfirmed)), mutate: func(in *ResumeInput) { moveHead(in, decG) }, code: ResumeRefusedRecord},
		{name: "push not landed stays refused", base: held(pushFailed, push(store.ReviewEffectPending)), code: ResumeRefusedHandoff, detail: "not proven"},
		{name: "foreign commit beyond the fix", base: held(pushFailed, push(store.ReviewEffectConfirmed)), mutate: func(in *ResumeInput) { moveHead(in, decB) }, code: ResumeRefusedForeign},
		{name: "remote at a commit that is no recorded push", base: held(pushFailed, push(store.ReviewEffectConfirmed)), mutate: func(in *ResumeInput) { moveHead(in, decG) }, code: ResumeRefusedForeign},
		{name: "a push proven absent cannot have landed", base: held(pushFailed, push(store.ReviewEffectAbsent)), mutate: toFix, code: ResumeRefusedUnsettled},
		{name: "no recorded push at all", base: held(pushFailed), mutate: toFix, code: ResumeRefusedForeign},
		{name: "label added by a person", base: held(pushFailed, push(store.ReviewEffectConfirmed)), mutate: func(in *ResumeInput) {
			toFix(in)
			in.History.LabelEvents[0].Actor = handoffMe
		}, code: ResumeRefusedHandoff},
		{name: "label removed and added again", base: held(pushFailed, push(store.ReviewEffectConfirmed)), mutate: func(in *ResumeInput) {
			toFix(in)
			in.History.LabelEvents = append(in.History.LabelEvents,
				github.PRLabelEvent{ID: "LE_2", Label: handoffAuto, Removed: true, Actor: handoffMe, CreatedAt: handoffAt.Add(time.Minute)},
				labelEvent("LE_3", handoffAuto, handoffBy, handoffAt.Add(2*time.Minute)))
		}, code: ResumeRefusedHandoff},
		{name: "a person's comment after the escalation", base: held(pushFailed, push(store.ReviewEffectConfirmed)), mutate: func(in *ResumeInput) {
			toFix(in)
			in.History.Comments = append(in.History.Comments, legacyComment(30, handoffMe, "wait"))
		}, code: ResumeRefusedHandoff},
		{name: "an earlier comment edited after the escalation", base: held(pushFailed, push(store.ReviewEffectConfirmed)), mutate: func(in *ResumeInput) {
			toFix(in)
			in.History.Comments[0].Edited, in.History.Comments[0].LastEditedAt = true, handoffAt.Add(time.Minute)
		}, code: ResumeRefusedHandoff},
	})

	in := held(pushFailed, push(store.ReviewEffectPending))(t)
	moveHead(&in, decF)
	d, err := DecideResume(in)
	if err != nil || d.Handoff == nil || d.Handoff.Source != HandoffFromRecord || d.Handoff.HeadSHA != decA || d.Handoff.LabelEventID != "LE_1" || d.HeadSHA != decF {
		t.Fatalf("decision = %+v, %v", d, err)
	}
	// The proof itself stays fail closed for the moved head, and the unlanded
	// pushes the decision left out are still unsettled for it.
	_, err = ProveTechnicalHandoff(HandoffInput{Candidate: in.Candidate, History: in.History, Label: handoffAuto, ConfiguredMaxRounds: 3, Record: &in.Record})
	if !hasHandoffCode(err, HandoffRefusedRecord) {
		t.Errorf("ProveTechnicalHandoff at the moved head: %v", err)
	}
}

// TestDecideResumeOfUnsavedEscalations: when the saves of an escalation fail
// and its label is not written either, the record is still covered and shows
// the round before it, with no label and no escalation, while the history shows
// the factory's escalation comment. Resuming from the stale record would use
// an approval or a verdict that the factory already abandoned.
func TestDecideResumeOfUnsavedEscalations(t *testing.T) {
	t.Run("real loop: the fix fails and nothing after it is saved", func(t *testing.T) {
		for _, plain := range []bool{false, true} {
			name := "marked comment"
			if plain {
				name = "plain comment"
			}
			t.Run(name, func(t *testing.T) {
				coder := successCoder()
				coder.result, coder.err = nil, errors.New("developer failed")
				gh := &fakeGH{labelErr: errors.New("gh pr edit: HTTP 502")}
				root := t.TempDir()
				rl, w := newMarkedLoopAt(t, root, 3, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}, coder, gh)
				coder.onCall = func() {
					if err := rl.lock.Release(); err != nil {
						t.Fatal(err)
					}
				}
				if got := rl.run(context.Background()); got != reviewEscalated {
					t.Fatalf("outcome = %v", got)
				}
				// The next owner of the state directory reads the record.
				rl.recs = restart(t, rl, root)
				last := &w.comments[len(w.comments)-1]
				if !strings.Contains(last.Body, "<!-- ") {
					t.Fatalf("the escalation comment carries no marker: %q", last.Body)
				}
				if plain {
					last.Body, _, _ = strings.Cut(last.Body, "\n\n<!-- ")
				}
				in := loopResume(t, rl, w, "")
				if in.Record.Phase != store.ReviewPhaseFix || in.Record.Escalation != nil || in.Record.Coverage != store.ReviewCoverageIntentsV1 {
					t.Fatalf("record = %+v, want the covered fix phase without an escalation", in.Record)
				}
				wantRefusal(t, in, ResumeRefusedUnsettled, "escalation")
			})
		}
	})
	t.Run("an escalation of an earlier round is history", func(t *testing.T) {
		in := atApproval(t)
		in.History.Comments = append(in.History.Comments, github.PRComment{
			ID: "IC_9", Author: in.Candidate.Evidence.Viewer, Body: "## Automated review\n\nround 7/9 reached", CreatedAt: in.History.Comments[0].CreatedAt.Add(time.Hour),
		})
		wantDecision(t, in, step(ResumeActionPromote, 1, 3, decA, ""))
	})
}

// TestDecideResumeAfterACrashBeforeTheCommentIntent: the factory saved a
// verdict and was gone before it saved the comment intent, so the record holds
// no effect for the comment. Absence of the marker proves nothing then: the
// post may have gone out unrecorded, or be in flight. The decision refuses; it
// never infers that the comment is absent. The writer proves a review comment
// absent only when the run stopped after saving the intent and before the
// call (TestDecideResumeAfterAShutdownBeforeTheCommentCall); a crash before the
// intent leaves no effect to prove anything with.
func TestDecideResumeAfterACrashBeforeTheCommentIntent(t *testing.T) {
	for _, res := range []*runner.ReviewResult{requestChanges(), approve()} {
		t.Run(res.Verdict, func(t *testing.T) {
			rl, w := newMarkedLoop(t, 3, &fakeReviewer{}, successCoder())
			rl.checkpoint.roundStarted(1, 3, publishedSHA(0))
			rl.checkpoint.verdictReached(1, 3, publishedSHA(0), "claude", "opus", res)
			in := loopResume(t, rl, w, "")
			if in.Record.Phase != store.ReviewPhaseVerdict || len(in.Record.Effects) != 0 || len(in.History.Comments) != 0 {
				t.Fatalf("record = %+v, comments = %d; want a verdict without any effect", in.Record, len(in.History.Comments))
			}
			wantRefusal(t, in, ResumeRefusedUnsettled, "not recorded and its marker is absent")
		})
	}
}
