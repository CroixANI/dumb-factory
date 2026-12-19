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

const (
	handoffPR   = 116
	handoffHead = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" // legacySHA(0)
	handoffAuto = automationStoppedLabel
	handoffHold = needsHumanReviewLabel
)

var (
	// handoffAt is when the escalation comment of every fixture was posted
	// (legacyComment(2)); the label event follows one second later.
	handoffAt = time.Date(2026, 12, 1, 10, 0, 2, 0, time.UTC)
	handoffBy = legacyFactory
	handoffMe = github.PRActor{Login: "alice", Type: "User"}
)

// handoffCandidate is the resume evidence of the #116 pull request: a healthy
// Draft of the factory account that carries label next to its attribution.
func handoffCandidate(label string) ResumeCandidate {
	c := resumeCandidate()
	c.Number, c.Head = handoffPR, handoffHead
	c.Evidence.Number, c.Evidence.URL, c.Evidence.HeadSHA = handoffPR, "https://github.com/o/r/pull/116", handoffHead
	c.Evidence.Viewer, c.Evidence.Author = handoffBy, handoffBy
	c.Evidence.Labels = []string{"agent:claude", label}
	c.Claim.PRNumber, c.Claim.PRURL, c.Claim.HeadSHA = handoffPR, "https://github.com/o/r/pull/116", handoffHead
	return c
}

func withID(c github.PRComment, id string) github.PRComment {
	c.ID = id
	return c
}

func labelEvent(id, label string, actor github.PRActor, at time.Time) github.PRLabelEvent {
	return github.PRLabelEvent{ID: id, Label: label, Actor: actor, CreatedAt: at}
}

// commentHandoff is a pull request that stopped with the review and escalation
// comment given, followed one second later by one label event of the factory.
func commentHandoff(label, review, escalation string) HandoffInput {
	h := legacyInput(handoffHead, 3, legacyComment(1, handoffBy, review), legacyComment(2, handoffBy, escalation)).History
	h.LabelEvents = []github.PRLabelEvent{labelEvent("LE_1", label, handoffBy, handoffAt.Add(time.Second))}
	return HandoffInput{Candidate: handoffCandidate(label), History: h, Label: label, ConfiguredMaxRounds: 3}
}

func handoff116() HandoffInput {
	return commentHandoff(handoffHold, legacy116Review, legacyEscalationHumanReview(1, 3, legacyFixFailedText))
}

func handoffStopped() HandoffInput {
	return commentHandoff(handoffAuto, legacyReviewBody(1, 3, handoffHead, runner.VerdictRequestChanges), legacyEscalationStopped(1, 3, legacyFixFailedText))
}

func handoffReady() HandoffInput {
	return commentHandoff(handoffAuto, legacyReviewBody(1, 3, handoffHead, runner.VerdictApprove), legacyEscalationStopped(1, 3, legacyReadyFailedText))
}

// markedEscalation is the body the review loop posts for a recorded escalation.
func markedEscalation(t *testing.T, round, budget int, reason escalationReason) string {
	t.Helper()
	m := ReviewMarker{Repo: "o/r", PR: handoffPR, HeadSHA: handoffHead, Round: round, Kind: ReviewMarkerEscalation}
	body, err := MarkReviewBody(escalationNote(round, budget, reason), m)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// recordHandoff is a pull request of this build: a covered record of a
// technical escalation with the confirmed ID of its marked comment and the
// confirmed intent of the label, then the label event.
func recordHandoff(t *testing.T, reason escalationReason) HandoffInput {
	t.Helper()
	in := commentHandoff(handoffAuto, legacyReviewBody(1, 3, handoffHead, runner.VerdictRequestChanges), markedEscalation(t, 1, 3, reason))
	key, err := ReviewMarker{Repo: "o/r", PR: handoffPR, HeadSHA: handoffHead, Round: 1, Kind: ReviewMarkerEscalation}.Key()
	if err != nil {
		t.Fatal(err)
	}
	in.Record = &store.ReviewRecord{
		SchemaVersion: store.ReviewRecordSchemaVersion, Revision: 5, Repository: "o/r", Issue: 3, PR: handoffPR,
		Branch: "feat/issue-3-x", HeadSHA: handoffHead, Round: 1, MaxRounds: 3, Phase: store.ReviewPhaseFix,
		Escalation: &store.ReviewEscalation{Kind: store.ReviewEscalationTechnical, Reason: string(reason)},
		Coverage:   store.ReviewCoverageIntentsV1, Interim: true,
		Effects: []store.ReviewEffect{
			{Key: key, Kind: store.ReviewEffectComment, State: store.ReviewEffectConfirmed, Round: 1, HeadSHA: handoffHead, CommentID: "IC_2"},
			{Key: labelKey(handoffHead, handoffAuto), Kind: store.ReviewEffectLabel, State: store.ReviewEffectConfirmed, Round: 1, HeadSHA: handoffHead, Target: handoffAuto},
		},
	}
	return in
}

// TestHandoffCharacterization pins what the proof builds on: the legacy parse
// of the sanitized #116 pair, and the refusal of every hold label by the
// default eligibility policy.
func TestHandoffCharacterization(t *testing.T) {
	in := handoff116()
	got, err := ParseLegacyReviewPair(LegacyReviewInput{History: in.History, Trusted: handoffBy, ConfiguredMaxRounds: 3})
	if err != nil || got.Label != handoffHold || got.Failure != LegacyFixFailed || !got.EscalatedAt.Equal(handoffAt) || got.EscalationCommentID != "IC_2" {
		t.Fatalf("legacy #116 parse = %+v, %v", got, err)
	}
	if cur, err := ParseLegacyReviewPair(LegacyReviewInput{History: handoffStopped().History, Trusted: handoffBy, ConfiguredMaxRounds: 3}); err != nil || cur.Label != handoffAuto {
		t.Fatalf("current template parse = %+v, %v", cur, err)
	}
	for label, code := range map[string]ResumeRefusalCode{handoffHold: ResumeRefusedHumanHold, handoffAuto: ResumeRefusedAutomationStopped} {
		if e := CheckResumeEligibility(handoffCandidate(label)); !e.Has(code) || len(e.Refusals) != 1 {
			t.Errorf("label %s: refusals = %+v; want only %s", label, e.Refusals, code)
		}
	}
}

func TestProveTechnicalHandoffAccepts(t *testing.T) {
	for _, tc := range []struct {
		name   string
		in     func() HandoffInput
		source HandoffSource
		label  string
		round  int
	}{
		{"sanitized #116 with needs-human-review", handoff116, HandoffFromComments, handoffHold, 1},
		{"current fix failure", handoffStopped, HandoffFromComments, handoffAuto, 1},
		{"current Ready failure", handoffReady, HandoffFromComments, handoffAuto, 1},
		{"record, fix failure", func() HandoffInput { return recordHandoff(t, fixFailed) }, HandoffFromRecord, handoffAuto, 1},
		{"record, push failure", func() HandoffInput { return recordHandoff(t, pushFailed) }, HandoffFromRecord, handoffAuto, 1},
		{"record, reviewer failure", func() HandoffInput { return recordHandoff(t, reviewerFailed) }, HandoffFromRecord, handoffAuto, 1},
		{"record, conflict repair failure", func() HandoffInput { return recordHandoff(t, conflictRepairFailed) }, HandoffFromRecord, handoffAuto, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := tc.in()
			before := tc.in()
			got, err := ProveTechnicalHandoff(in)
			if err != nil {
				t.Fatalf("refused: %v", err)
			}
			if got.Source != tc.source || got.Label != tc.label || got.Round != tc.round || got.HeadSHA != handoffHead ||
				got.EscalationCommentID != "IC_2" || got.LabelEventID != "LE_1" || (got.Legacy != nil) != (tc.source == HandoffFromComments) {
				t.Errorf("proof = %+v", got)
			}
			if !reflect.DeepEqual(in, before) {
				t.Error("the proof changed its input")
			}
			// The default policy is untouched: the label is still refused there.
			if e := CheckResumeEligibility(in.Candidate); e.Eligible() {
				t.Error("CheckResumeEligibility accepts a held pull request")
			}
		})
	}

	variants := map[string]func(*HandoffInput){
		"label in other letter case": func(in *HandoffInput) {
			in.Label = "Automation-Stopped"
			in.Candidate.Evidence.Labels = []string{"agent:claude", "AUTOMATION-STOPPED"}
			in.History.LabelEvents[0].Label = "Automation-Stopped"
		},
		"label exactly at the window": func(in *HandoffInput) {
			in.History.LabelEvents[0].CreatedAt = handoffAt.Add(handoffLabelWindow)
		},
		"issue is not compared without a verified claim": func(in *HandoffInput) {
			in.Record.Issue = 99
			in.Candidate.Claim = github.PRIssueClaim{}
		},
		"earlier comment edited before the escalation": func(in *HandoffInput) {
			old := legacyComment(0, handoffMe, "looks fine so far")
			old.Edited, old.LastEditedAt = true, handoffAt.Add(-time.Second)
			in.History.Comments = append([]github.PRComment{old}, in.History.Comments...)
		},
		"unrelated comments before and unrelated labels after": func(in *HandoffInput) {
			in.History.Comments = append([]github.PRComment{legacyComment(0, handoffMe, "looks fine so far")}, in.History.Comments...)
			in.History.LabelEvents = append(in.History.LabelEvents, labelEvent("LE_2", "bug", handoffMe, handoffAt.Add(time.Hour)))
		},
	}
	for name, mutate := range variants {
		t.Run(name, func(t *testing.T) {
			in := handoffStopped()
			if strings.Contains(name, "issue") {
				in = recordHandoff(t, fixFailed)
			}
			mutate(&in)
			if _, err := ProveTechnicalHandoff(in); err != nil {
				t.Fatalf("refused: %v", err)
			}
		})
	}
}

// editedOlder adds an edited person's comment from before the escalation.
func editedOlder(edit func(*github.PRComment)) func(*HandoffInput) {
	return func(in *HandoffInput) {
		old := legacyComment(0, handoffMe, "looks fine so far")
		old.Edited = true
		edit(&old)
		in.History.Comments = append([]github.PRComment{old}, in.History.Comments...)
	}
}

func TestProveTechnicalHandoffRefuses(t *testing.T) {
	record := func(t *testing.T) HandoffInput { return recordHandoff(t, fixFailed) }
	cases := []struct {
		name   string
		base   func(*testing.T) HandoffInput
		mutate func(*HandoffInput)
		code   HandoffRefusalCode
		detail string
		cause  error // wanted by errors.Is
	}{
		// The pieces of evidence must be one coherent snapshot.
		{"viewer type missing", nil, func(in *HandoffInput) { in.Candidate.Evidence.Viewer.Type = "" }, HandoffRefusedInput, "not identified", nil},
		{"history read by another account", nil, func(in *HandoffInput) { in.History.Viewer = "other-bot" }, HandoffRefusedInput, "another account", nil},
		{"history without a viewer", nil, func(in *HandoffInput) { in.History.Viewer = "" }, HandoffRefusedInput, "another account", nil},
		{"history for another pull request", nil, func(in *HandoffInput) { in.History.Number = 117 }, HandoffRefusedInput, "history is for another", nil},
		{"history URL for another repository", nil, func(in *HandoffInput) { in.History.URL = "https://github.com/x/y/pull/116" }, HandoffRefusedInput, "history is for another", nil},
		{"evidence for another pull request", nil, func(in *HandoffInput) { in.Candidate.Evidence.Number = 7 }, HandoffRefusedInput, "evidence is for another", nil},
		{"candidate for another repository", nil, func(in *HandoffInput) { in.Candidate.Repo = "x/y" }, HandoffRefusedInput, "another pull request", nil},
		{"expected head is short", nil, func(in *HandoffInput) { in.Candidate.Head = handoffHead[:7] }, HandoffRefusedInput, "full commit", nil},
		{"history head moved", nil, func(in *HandoffInput) { in.History.HeadSHA = legacySHA(1) }, HandoffRefusedInput, "expected head", nil},
		{"evidence head moved", nil, func(in *HandoffInput) { in.Candidate.Evidence.HeadSHA = legacySHA(1) }, HandoffRefusedInput, "expected head", nil},
		{"viewer is a bot with the factory login", nil, func(in *HandoffInput) { in.Candidate.Evidence.Viewer.Type = "Bot" }, HandoffRefusedEvidence, "legacy", nil},

		// The label must be one hold label that the escalation announces.
		{"not a hold label", nil, func(in *HandoffInput) { in.Label = "agent:claude" }, HandoffRefusedLabel, "not a hold label", nil},
		{"label not on the pull request", nil, func(in *HandoffInput) { in.Candidate.Evidence.Labels = []string{"agent:claude"} }, HandoffRefusedLabel, "not on", nil},
		{"both hold labels", nil, func(in *HandoffInput) {
			in.Candidate.Evidence.Labels = append(in.Candidate.Evidence.Labels, handoffHold)
		}, HandoffRefusedLabel, "both", nil},
		{"human hold after a current escalation", nil, func(in *HandoffInput) {
			in.Label, in.Candidate.Evidence.Labels = handoffHold, []string{"agent:claude", handoffHold}
			in.History.LabelEvents[0].Label = handoffHold
		}, HandoffRefusedLabel, "announces automation-stopped", nil},
		{"automation-stopped after a legacy escalation", func(*testing.T) HandoffInput { return handoff116() }, func(in *HandoffInput) {
			in.Label, in.Candidate.Evidence.Labels = handoffAuto, []string{"agent:claude", handoffAuto}
			in.History.LabelEvents[0].Label = handoffAuto
		}, HandoffRefusedLabel, "announces needs-human-review", nil},
		{"human hold with a record", record, func(in *HandoffInput) {
			in.Label, in.Candidate.Evidence.Labels = handoffHold, []string{"agent:claude", handoffHold}
			in.History.LabelEvents[0].Label = handoffHold
		}, HandoffRefusedLabel, "announces automation-stopped", nil},

		// Legacy comments must prove a technical escalation.
		{"label by hand, no escalation at all", nil, func(in *HandoffInput) {
			in.History.Comments = []github.PRComment{legacyComment(1, handoffMe, "please look")}
		}, HandoffRefusedEvidence, "legacy", nil},
		{"edited escalation", nil, func(in *HandoffInput) { in.History.Comments[1].Edited = true }, HandoffRefusedEvidence, "legacy", nil},
		{"spoofed escalation of another author", nil, func(in *HandoffInput) { in.History.Comments[1].Author = handoffMe }, HandoffRefusedEvidence, "legacy", nil},
		{"duplicate escalation", nil, func(in *HandoffInput) {
			in.History.Comments = append(in.History.Comments, withID(legacyComment(2, handoffBy, in.History.Comments[1].Body), "IC_dup"))
		}, HandoffRefusedEvidence, "legacy", nil},
		{"another comment of the account after the escalation", nil, func(in *HandoffInput) {
			in.History.Comments = append(in.History.Comments, legacyComment(4, handoffBy, "done"))
		}, HandoffRefusedEvidence, "legacy", nil},
		{"unsupported technical failure", func(*testing.T) HandoffInput {
			return commentHandoff(handoffAuto, legacyReviewBody(1, 3, handoffHead, runner.VerdictRequestChanges), legacyEscalationStopped(1, 3, legacyPushFailedText))
		}, func(*HandoffInput) {}, HandoffRefusedEvidence, "legacy", nil},
		{"exhausted rounds", nil, func(in *HandoffInput) { in.ConfiguredMaxRounds = 1 }, HandoffRefusedEvidence, "legacy", nil},
		{"no configured budget", nil, func(in *HandoffInput) { in.ConfiguredMaxRounds = 0 }, HandoffRefusedEvidence, "legacy", nil},
		{"reviewed commit is no longer the head", nil, func(in *HandoffInput) {
			in.Candidate.Head, in.History.HeadSHA, in.Candidate.Evidence.HeadSHA = legacySHA(1), legacySHA(1), legacySHA(1)
		}, HandoffRefusedEvidence, "legacy", nil},
		{"marked comments are no legacy pair, a missing record never downgrades", record, func(in *HandoffInput) { in.Record = nil }, HandoffRefusedEvidence, "legacy", nil},

		// A record must be a current claim, and its marker exact.
		{"record of another pull request", record, func(in *HandoffInput) { in.Record.PR = 117 }, HandoffRefusedRecord, "another pull request", nil},
		{"record of another repository", record, func(in *HandoffInput) { in.Record.Repository = "x/y" }, HandoffRefusedRecord, "another pull request", nil},
		{"record of another branch", record, func(in *HandoffInput) { in.Record.Branch = "feat/issue-4-y" }, HandoffRefusedRecord, "branch", nil},
		{"record without coverage", record, func(in *HandoffInput) { in.Record.Coverage = store.ReviewCoverageNone }, HandoffRefusedRecord, "coverage", nil},
		{"record with lapsed coverage", record, func(in *HandoffInput) { in.Record.Coverage = store.ReviewCoverageLapsed }, HandoffRefusedRecord, "coverage", nil},
		{"covered record never falls back to a perfect legacy pair", func(*testing.T) HandoffInput {
			in := handoffStopped()
			in.Record = &store.ReviewRecord{Repository: "o/r", PR: handoffPR, Issue: 3, Branch: "feat/issue-3-x", HeadSHA: handoffHead}
			return in
		}, func(*HandoffInput) {}, HandoffRefusedRecord, "coverage", nil},
		{"record without an escalation", record, func(in *HandoffInput) { in.Record.Escalation = nil }, HandoffRefusedRecord, "no escalation", nil},
		{"record of a handoff", record, func(in *HandoffInput) { in.Record.Escalation.Kind = store.ReviewEscalationHandoff }, HandoffRefusedRecord, "technical", nil},
		{"technical kind with a handoff reason", record, func(in *HandoffInput) { in.Record.Escalation.Reason = string(roundsExhausted) }, HandoffRefusedRecord, "technical", nil},
		{"technical kind with an unknown reason", record, func(in *HandoffInput) { in.Record.Escalation.Reason = "something new" }, HandoffRefusedRecord, "technical", nil},
		{"stale record", record, func(in *HandoffInput) { in.Record.HeadSHA = legacySHA(1) }, HandoffRefusedRecord, "stale", nil},
		{"record of another issue than the verified claim", record, func(in *HandoffInput) { in.Record.Issue = 4 }, HandoffRefusedRecord, "another issue", nil},
		{"record without the comment effect", record, func(in *HandoffInput) { in.Record.Effects = in.Record.Effects[1:] }, HandoffRefusedRecord, "does not name the escalation comment", nil},
		{"comment effect still pending", record, func(in *HandoffInput) {
			in.Record.Effects[0].State, in.Record.Effects[0].CommentID = store.ReviewEffectPending, ""
		}, HandoffRefusedRecord, "did not confirm", nil},
		{"comment effect proven absent", record, func(in *HandoffInput) {
			in.Record.Effects[0].State, in.Record.Effects[0].CommentID = store.ReviewEffectAbsent, ""
		}, HandoffRefusedRecord, "did not confirm", nil},
		{"original comment deleted and reposted identically", record, func(in *HandoffInput) { in.History.Comments[1].ID = "IC_9" }, HandoffRefusedRecord, "another comment", nil},
		{"comment effect of another round", record, func(in *HandoffInput) { in.Record.Effects[0].Round = 2 }, HandoffRefusedRecord, "another effect, round or head", nil},
		{"comment effect of another head", record, func(in *HandoffInput) { in.Record.Effects[0].HeadSHA = legacySHA(1) }, HandoffRefusedRecord, "another effect, round or head", nil},
		{"comment effect of another kind", record, func(in *HandoffInput) { in.Record.Effects[0].Kind = store.ReviewEffectPush }, HandoffRefusedRecord, "another effect, round or head", nil},
		{"crash before the label intent, later label of the same account", record, func(in *HandoffInput) { in.Record.Effects = in.Record.Effects[:1] }, HandoffRefusedRecord, "no effect of the label", nil},
		{"label intent of another head", record, func(in *HandoffInput) {
			in.Record.Effects[1].Key = labelKey(legacySHA(1), handoffAuto)
			in.Record.Effects[1].HeadSHA = legacySHA(1)
		}, HandoffRefusedRecord, "another label of this round", nil},
		{"label intent of another round", record, func(in *HandoffInput) { in.Record.Effects[1].Round = 2 }, HandoffRefusedRecord, "another label, round or head", nil},
		{"label intent for another label", record, func(in *HandoffInput) { in.Record.Effects[1].Target = handoffHold }, HandoffRefusedRecord, "another label, round or head", nil},
		// A pending attach cannot be told from a crash before the attach followed
		// by a person's label from the same account, so only a confirmed one passes.
		{"label effect still pending (crash before the attach, then a manual label)", record, func(in *HandoffInput) { in.Record.Effects[1].State = store.ReviewEffectPending }, HandoffRefusedRecord, "did not confirm the label", nil},
		{"label effect proven absent", record, func(in *HandoffInput) { in.Record.Effects[1].State = store.ReviewEffectAbsent }, HandoffRefusedRecord, "did not confirm the label", nil},
		{"label effect in an unknown state", record, func(in *HandoffInput) { in.Record.Effects[1].State = "unknown" }, HandoffRefusedRecord, "did not confirm the label", nil},
		{"label effect without a state", record, func(in *HandoffInput) { in.Record.Effects[1].State = "" }, HandoffRefusedRecord, "did not confirm the label", nil},
		{"contradicting intent of the other hold label", record, func(in *HandoffInput) {
			in.Record.Effects = append(in.Record.Effects, store.ReviewEffect{Key: labelKey(handoffHead, handoffHold), Kind: store.ReviewEffectLabel, State: store.ReviewEffectPending, Round: 1, HeadSHA: handoffHead, Target: handoffHold})
		}, HandoffRefusedRecord, "another label of this round", nil},
		{"unsettled push", record, func(in *HandoffInput) {
			in.Record.Effects = append(in.Record.Effects, store.ReviewEffect{Key: "push:x", Kind: store.ReviewEffectPush, State: store.ReviewEffectPending, Round: 1, HeadSHA: handoffHead, Target: legacySHA(1)})
		}, HandoffRefusedRecord, "unsettled", nil},
		{"unsettled Ready", record, func(in *HandoffInput) {
			in.Record.Effects = append(in.Record.Effects, store.ReviewEffect{Key: "ready:x", Kind: store.ReviewEffectReady, State: store.ReviewEffectPending, Round: 1, HeadSHA: handoffHead})
		}, HandoffRefusedRecord, "unsettled", nil},
		{"marker absent", record, func(in *HandoffInput) { in.History.Comments = in.History.Comments[:1] }, HandoffRefusedEvidence, "marker", ErrReviewMarkerAbsent},
		{"record of another round", record, func(in *HandoffInput) { in.Record.Round = 2 }, HandoffRefusedEvidence, "marker", ErrReviewMarkerAbsent},
		{"edited marker comment", record, func(in *HandoffInput) { in.History.Comments[1].Edited = true }, HandoffRefusedEvidence, "marker", ErrReviewMarkerAmbiguous},
		{"foreign marker comment", record, func(in *HandoffInput) { in.History.Comments[1].Author = handoffMe }, HandoffRefusedEvidence, "marker", ErrReviewMarkerAmbiguous},
		{"duplicate marker comment", record, func(in *HandoffInput) {
			in.History.Comments = append(in.History.Comments, withID(legacyComment(2, handoffBy, in.History.Comments[1].Body), "IC_dup"))
		}, HandoffRefusedEvidence, "marker", ErrReviewMarkerAmbiguous},
		{"marker comment states another reason", record, func(in *HandoffInput) {
			m := ReviewMarker{Repo: "o/r", PR: handoffPR, HeadSHA: handoffHead, Round: 1, Kind: ReviewMarkerEscalation}
			in.History.Comments[1].Body, _ = MarkReviewBody(escalationNote(1, 3, pushFailed), m)
		}, HandoffRefusedEvidence, "marker", ErrReviewMarkerAmbiguous},
		{"record with another budget", record, func(in *HandoffInput) { in.Record.MaxRounds = 2 }, HandoffRefusedEvidence, "marker", ErrReviewMarkerAmbiguous},

		// Exactly one addition of the label by the authenticated account.
		{"no label event", nil, func(in *HandoffInput) { in.History.LabelEvents = nil }, HandoffRefusedEvent, "no event", nil},
		{"only an unrelated label event", nil, func(in *HandoffInput) { in.History.LabelEvents[0].Label = "bug" }, HandoffRefusedEvent, "no event", nil},
		{"label added by a person", nil, func(in *HandoffInput) { in.History.LabelEvents[0].Actor = handoffMe }, HandoffRefusedEvent, "authenticated", nil},
		{"label added by a bot with the factory login", nil, func(in *HandoffInput) { in.History.LabelEvents[0].Actor.Type = "Bot" }, HandoffRefusedEvent, "authenticated", nil},
		{"label event without an ID", nil, func(in *HandoffInput) { in.History.LabelEvents[0].ID = "" }, HandoffRefusedEvent, "no ID", nil},
		{"only a removal", nil, func(in *HandoffInput) { in.History.LabelEvents[0].Removed = true }, HandoffRefusedEvent, "not the addition", nil},
		{"duplicate addition", nil, func(in *HandoffInput) {
			in.History.LabelEvents = append(in.History.LabelEvents, labelEvent("LE_2", handoffAuto, handoffBy, handoffAt.Add(2*time.Second)))
		}, HandoffRefusedEvent, "2 hold", nil},
		{"manual reapplication after a removal", nil, func(in *HandoffInput) {
			in.History.LabelEvents = append(in.History.LabelEvents,
				github.PRLabelEvent{ID: "LE_2", Label: handoffAuto, Removed: true, Actor: handoffMe, CreatedAt: handoffAt.Add(time.Minute)},
				labelEvent("LE_3", handoffAuto, handoffBy, handoffAt.Add(2*time.Minute)))
		}, HandoffRefusedEvent, "3 hold", nil},
		{"other hold label event before the escalation", nil, func(in *HandoffInput) {
			in.History.LabelEvents = append([]github.PRLabelEvent{labelEvent("LE_0", handoffHold, handoffMe, handoffAt.Add(-time.Second))}, in.History.LabelEvents...)
		}, HandoffRefusedEvent, "2 hold", nil},

		// The order of comments and events must be certain.
		{"label in the same second as the comment", nil, func(in *HandoffInput) { in.History.LabelEvents[0].CreatedAt = handoffAt }, HandoffRefusedChronology, "share a second", nil},
		{"label before the comment", nil, func(in *HandoffInput) { in.History.LabelEvents[0].CreatedAt = handoffAt.Add(-time.Second) }, HandoffRefusedChronology, "precedes", nil},
		{"label long after the comment", nil, func(in *HandoffInput) {
			in.History.LabelEvents[0].CreatedAt = handoffAt.Add(handoffLabelWindow + time.Second)
		}, HandoffRefusedChronology, "more than", nil},
		{"person's comment in the second of the escalation", nil, func(in *HandoffInput) {
			in.History.Comments = append(in.History.Comments, withID(legacyComment(2, handoffMe, "wait"), "IC_wait"))
		}, HandoffRefusedChronology, "shares the second", nil},

		// Comments and events need identities and times; the order rests on them.
		{"comment without an ID", nil, func(in *HandoffInput) { in.History.Comments[0].ID = "" }, HandoffRefusedInput, "no ID", nil},
		{"comment without an ID, record", record, func(in *HandoffInput) { in.History.Comments[0].ID = "" }, HandoffRefusedInput, "no ID", nil},
		{"two comments with one ID", nil, func(in *HandoffInput) { in.History.Comments[0].ID = in.History.Comments[1].ID }, HandoffRefusedInput, "share an ID", nil},
		{"two comments with one ID, record", record, func(in *HandoffInput) { in.History.Comments[0].ID = in.History.Comments[1].ID }, HandoffRefusedInput, "share an ID", nil},
		{"older comment without a creation time", nil, func(in *HandoffInput) { in.History.Comments[0].CreatedAt = time.Time{} }, HandoffRefusedInput, "creation time", nil},
		{"escalation without a creation time", nil, func(in *HandoffInput) { in.History.Comments[1].CreatedAt = time.Time{} }, HandoffRefusedInput, "creation time", nil},
		{"escalation without a creation time, record", record, func(in *HandoffInput) { in.History.Comments[1].CreatedAt = time.Time{} }, HandoffRefusedInput, "creation time", nil},
		{"label event without a creation time", nil, func(in *HandoffInput) { in.History.LabelEvents[0].CreatedAt = time.Time{} }, HandoffRefusedChronology, "no creation time", nil},
		{"label event without a creation time, record", record, func(in *HandoffInput) { in.History.LabelEvents[0].CreatedAt = time.Time{} }, HandoffRefusedChronology, "no creation time", nil},

		// An older comment edited at or after the escalation, or at an unknown
		// time, may be a later intervention in old text.
		{"older comment edited in the second of the escalation", nil, editedOlder(func(c *github.PRComment) { c.LastEditedAt = handoffAt }), HandoffRefusedChronology, "edited in the second", nil},
		{"older comment edited after the escalation", nil, editedOlder(func(c *github.PRComment) { c.LastEditedAt = handoffAt.Add(time.Second) }), HandoffRefusedSuperseded, "edited after", nil},
		{"older comment edited at an unknown time", nil, editedOlder(func(c *github.PRComment) { c.LastEditedAt = time.Time{} }), HandoffRefusedChronology, "unknown time", nil},
		{"older comment edited after the escalation, record", record, editedOlder(func(c *github.PRComment) { c.LastEditedAt = handoffAt.Add(time.Hour) }), HandoffRefusedSuperseded, "edited after", nil},
		{"older comment edited at an unknown time, record", record, editedOlder(func(c *github.PRComment) { c.LastEditedAt = time.Time{} }), HandoffRefusedChronology, "unknown time", nil},

		// Nothing may follow the handoff.
		{"person's comment after the escalation", nil, func(in *HandoffInput) {
			in.History.Comments = append(in.History.Comments, legacyComment(30, handoffMe, "I will take it from here"))
		}, HandoffRefusedSuperseded, "follows", nil},
		{"person's comment between the escalation and the label", nil, func(in *HandoffInput) {
			in.History.LabelEvents[0].CreatedAt = handoffAt.Add(5 * time.Second)
			in.History.Comments = append(in.History.Comments, legacyComment(4, handoffMe, "hold on"))
		}, HandoffRefusedSuperseded, "follows", nil},
		{"later comment of the account after a record escalation", record, func(in *HandoffInput) {
			in.History.Comments = append(in.History.Comments, legacyComment(30, handoffBy, "resumed by hand"))
		}, HandoffRefusedSuperseded, "follows", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var in HandoffInput
			if tc.base != nil {
				in = tc.base(t)
			} else {
				in = handoffStopped()
			}
			tc.mutate(&in)
			got, err := ProveTechnicalHandoff(in)
			var refusal *HandoffRefusal
			if !errors.As(err, &refusal) {
				t.Fatalf("error = %v; want a *HandoffRefusal (proof %+v)", err, got)
			}
			if refusal.Code != tc.code || !strings.Contains(refusal.Detail, tc.detail) {
				t.Errorf("refusal = %q %q; want %q containing %q", refusal.Code, refusal.Detail, tc.code, tc.detail)
			}
			if tc.cause != nil && !errors.Is(err, tc.cause) {
				t.Errorf("error %v does not wrap %v", err, tc.cause)
			}
			if !reflect.DeepEqual(got, HandoffProof{}) {
				t.Errorf("a refusal returned a proof: %+v", got)
			}
			if msg := err.Error(); strings.Contains(msg, "alice") || strings.Contains(msg, "factory-bot") || strings.Contains(msg, "service.go") {
				t.Errorf("error repeats pull request data: %s", msg)
			}
		})
	}
}

// TestProveTechnicalHandoffCauses checks that an evidence refusal keeps the
// precise cause for a caller that has to tell them apart.
func TestProveTechnicalHandoffCauses(t *testing.T) {
	in := handoffStopped()
	in.History.Comments[1].Edited = true
	var legacy *LegacyRefusal
	if _, err := ProveTechnicalHandoff(in); !errors.As(err, &legacy) || legacy.Code != LegacyRefusedEdited {
		t.Errorf("error = %v; want a wrapped edited legacy refusal", err)
	}
}

// hostHandoff runs the real review loop to a technical escalation and returns
// what it wrote: the record, and the history and evidence a later reader sees
// once the label stands. A change of the key, the comment ID, the label target
// or the escalation text breaks the proof of real output here.
func hostHandoff(t *testing.T) HandoffInput {
	t.Helper()
	gh := &fakeGH{}
	rl, w := newMarkedLoopOn(t, 3, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}, &fakeCoder{err: errors.New("boom")}, gh)
	if got := rl.run(context.Background()); got != reviewEscalated || len(gh.labels) != 1 {
		t.Fatalf("outcome = %v, labels = %v", got, gh.labels)
	}
	rec := rl.load(t)
	head := publishedSHA(0)
	c := resumeCandidate()
	c.Number, c.Head = 9, head
	c.Evidence.Number, c.Evidence.URL, c.Evidence.HeadSHA, c.Evidence.HeadRef = 9, testPRURL, head, rec.Branch
	c.Evidence.Viewer, c.Evidence.Author, c.Evidence.Labels = w.viewer, w.viewer, []string{"agent:claude", handoffAuto}
	c.Claim.PRNumber, c.Claim.PRURL, c.Claim.HeadRef, c.Claim.HeadSHA, c.Claim.IssueNumber = 9, testPRURL, rec.Branch, head, rec.Issue
	h, err := w.history(context.Background(), "o/r", 9, head)
	if err != nil {
		t.Fatal(err)
	}
	last := h.Comments[len(h.Comments)-1].CreatedAt
	h.LabelEvents = []github.PRLabelEvent{labelEvent("LE_1", handoffAuto, w.viewer, last.Add(time.Second))}
	return HandoffInput{Candidate: c, History: h, Label: handoffAuto, ConfiguredMaxRounds: 3, Record: &rec}
}

func TestProveTechnicalHandoffOfRealLoopOutput(t *testing.T) {
	in := hostHandoff(t)
	got, err := ProveTechnicalHandoff(in)
	if err != nil {
		t.Fatalf("real escalation refused: %v", err)
	}
	if got.Source != HandoffFromRecord || got.Round != 1 || got.EscalationCommentID != "IC_2" || got.LabelEventID != "LE_1" {
		t.Errorf("proof = %+v", got)
	}

	// The same pull request after a crash before the label intent was saved,
	// and a person's later label from the same account.
	crashed := hostHandoff(t)
	crashed.Record.Effects = crashed.Record.Effects[:len(crashed.Record.Effects)-1]
	if _, err := ProveTechnicalHandoff(crashed); !hasHandoffCode(err, HandoffRefusedRecord) {
		t.Errorf("missing label intent: error = %v", err)
	}
	// The original escalation was deleted and posted again byte for byte.
	reposted := hostHandoff(t)
	reposted.History.Comments[len(reposted.History.Comments)-1].ID = "IC_9"
	if _, err := ProveTechnicalHandoff(reposted); !hasHandoffCode(err, HandoffRefusedRecord) {
		t.Errorf("reposted escalation: error = %v", err)
	}
}

func hasHandoffCode(err error, code HandoffRefusalCode) bool {
	var r *HandoffRefusal
	return errors.As(err, &r) && r.Code == code
}
