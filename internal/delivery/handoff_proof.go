package delivery

import (
	"fmt"
	"strings"
	"time"

	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/store"
)

const handoffLabelWindow = 10 * time.Minute

type HandoffRefusalCode string

const (
	HandoffRefusedInput      HandoffRefusalCode = "input"
	HandoffRefusedLabel      HandoffRefusalCode = "label"
	HandoffRefusedEvidence   HandoffRefusalCode = "evidence"
	HandoffRefusedRecord     HandoffRefusalCode = "record"
	HandoffRefusedEvent      HandoffRefusalCode = "event"
	HandoffRefusedChronology HandoffRefusalCode = "chronology"
	HandoffRefusedSuperseded HandoffRefusalCode = "superseded"
)

type HandoffRefusal struct {
	Code   HandoffRefusalCode
	Detail string
	Err    error
}

func (r *HandoffRefusal) Error() string {
	s := "technical handoff not proven (" + string(r.Code) + "): " + r.Detail
	if r.Err != nil {
		s += ": " + r.Err.Error()
	}
	return s
}

func (r *HandoffRefusal) Unwrap() error { return r.Err }

func handoffRefuse(code HandoffRefusalCode, format string, args ...any) error {
	return &HandoffRefusal{Code: code, Detail: fmt.Sprintf(format, args...)}
}

type HandoffSource string

const (
	HandoffFromComments HandoffSource = "comments"
	HandoffFromRecord   HandoffSource = "record"
)

type HandoffInput struct {
	Candidate           ResumeCandidate
	History             github.PRHistory
	Label               string
	ConfiguredMaxRounds int
	Record              *store.ReviewRecord
}

type HandoffProof struct {
	Source              HandoffSource
	Label               string
	Round               int
	HeadSHA             string
	EscalationCommentID string
	LabelEventID        string
	Legacy              *LegacyReview
	legacyFix           store.ReviewResumeLegacyFix
}

func ProveTechnicalHandoff(in HandoffInput) (HandoffProof, error) {
	if err := handoffContext(in); err != nil {
		return HandoffProof{}, err
	}
	label := strings.ToLower(in.Label)
	other := needsHumanReviewLabel
	switch label {
	case needsHumanReviewLabel:
		other = automationStoppedLabel
	case automationStoppedLabel:
	default:
		return HandoffProof{}, handoffRefuse(HandoffRefusedLabel, "label is not a hold label")
	}
	ev := in.Candidate.Evidence
	switch {
	case !ev.HasLabel(label):
		return HandoffProof{}, handoffRefuse(HandoffRefusedLabel, "label is not on the pull request")
	case ev.HasLabel(other):
		return HandoffProof{}, handoffRefuse(HandoffRefusedLabel, "both hold labels are on the pull request")
	}

	prove := proveFromComments
	if in.Record != nil {
		prove = proveFromRecord
	}
	proof, at, err := prove(in)
	if err != nil {
		return HandoffProof{}, err
	}
	if proof.Label != label {
		return HandoffProof{}, handoffRefuse(HandoffRefusedLabel, "the escalation announces %s, not %s", proof.Label, label)
	}
	if proof.LabelEventID, err = handoffLabelEvent(in.History, ev.Viewer, label, proof.EscalationCommentID, at); err != nil {
		return HandoffProof{}, err
	}
	if in.Record != nil && in.Record.ResumeHandoff != nil {
		b := in.Record.ResumeHandoff
		if proof.EscalationCommentID != b.EscalationCommentID || proof.LabelEventID != b.LabelEventID {
			return HandoffProof{}, handoffRefuse(HandoffRefusedEvidence, "the escalation comment or label event differs from the original resume handoff")
		}
	}
	return proof, nil
}

func handoffContext(in HandoffInput) error {
	c, h, ev := in.Candidate, in.History, in.Candidate.Evidence
	named := func(repo, url string, number int) bool {
		urlRepo, urlNumber, err := github.ParsePRURL(url)
		return strings.EqualFold(repo, c.Repo) && number == c.Number && err == nil && strings.EqualFold(urlRepo, c.Repo) && urlNumber == c.Number
	}
	switch {
	case ev.Viewer.Login == "" || ev.Viewer.Type == "":
		return handoffRefuse(HandoffRefusedInput, "authenticated account is not identified")
	case h.Viewer == "" || !strings.EqualFold(h.Viewer, ev.Viewer.Login):
		return handoffRefuse(HandoffRefusedInput, "history was read by another account than the evidence")
	case !named(h.Repo, h.URL, h.Number):
		return handoffRefuse(HandoffRefusedInput, "history is for another pull request")
	case !named(ev.Repo, ev.URL, ev.Number):
		return handoffRefuse(HandoffRefusedInput, "evidence is for another pull request")
	case !git.IsCommitID(strings.ToLower(c.Head)):
		return handoffRefuse(HandoffRefusedInput, "expected head is not a full commit")
	case !strings.EqualFold(h.HeadSHA, c.Head) || !strings.EqualFold(ev.HeadSHA, c.Head):
		return handoffRefuse(HandoffRefusedInput, "history and evidence do not both name the expected head")
	}
	ids := map[string]bool{}
	for _, cm := range h.Comments {
		switch {
		case cm.ID == "":
			return handoffRefuse(HandoffRefusedInput, "a comment has no ID")
		case ids[cm.ID]:
			return handoffRefuse(HandoffRefusedInput, "two comments share an ID")
		case cm.CreatedAt.IsZero():
			return handoffRefuse(HandoffRefusedInput, "a comment has no creation time")
		}
		ids[cm.ID] = true
	}
	return nil
}

func proveFromComments(in HandoffInput) (HandoffProof, time.Time, error) {
	lr, err := ParseLegacyReviewPair(LegacyReviewInput{History: in.History, Trusted: in.Candidate.Evidence.Viewer, ConfiguredMaxRounds: in.ConfiguredMaxRounds})
	if err != nil {
		return HandoffProof{}, time.Time{}, &HandoffRefusal{Code: HandoffRefusedEvidence, Detail: "legacy review comments do not prove a technical escalation", Err: err}
	}
	p := HandoffProof{Source: HandoffFromComments, Label: lr.Label, Round: lr.Round, HeadSHA: lr.HeadSHA,
		EscalationCommentID: lr.EscalationCommentID, Legacy: &lr}
	if lr.Failure == LegacyFixFailed {
		p.legacyFix.Label, p.legacyFix.ReviewCommentID = lr.Label, lr.ReviewCommentID
		for _, comment := range in.History.Comments {
			switch comment.ID {
			case lr.ReviewCommentID:
				p.legacyFix.ReviewBodySHA256 = reviewBodyDigest(comment.Body)
			case lr.EscalationCommentID:
				p.legacyFix.EscalationBodySHA256 = reviewBodyDigest(comment.Body)
			}
		}
	}
	return p, lr.EscalatedAt, nil
}

func proveFromRecord(in HandoffInput) (HandoffProof, time.Time, error) {
	rec, c, h := in.Record, in.Candidate, in.History
	refuse := func(detail string) (HandoffProof, time.Time, error) {
		return HandoffProof{}, time.Time{}, handoffRefuse(HandoffRefusedRecord, "%s", detail)
	}
	if problem := recordIdentityProblem(rec, c); problem != "" {
		return refuse(problem)
	}
	switch {
	case rec.Escalation == nil:
		return refuse("record holds no escalation")
	case rec.Escalation.Kind != store.ReviewEscalationTechnical || escalationKind(escalationReason(rec.Escalation.Reason)) != store.ReviewEscalationTechnical:
		return refuse("record escalation is not a known technical failure")
	case !strings.EqualFold(rec.HeadSHA, c.Head):
		return refuse("record is stale: its head is not the current head")
	}
	for _, e := range rec.Effects {
		if (e.Kind == store.ReviewEffectPush || e.Kind == store.ReviewEffectReady) && e.State == store.ReviewEffectPending ||
			e.Kind == store.ReviewEffectPush && e.Target == rec.FixSHA && rec.PreservedFixRef != "" && e.State == store.ReviewEffectAbsent {
			return refuse("record holds an unsettled push or Ready")
		}
	}

	m := ReviewMarker{Repo: rec.Repository, PR: rec.PR, HeadSHA: rec.HeadSHA, Round: rec.Round, Kind: ReviewMarkerEscalation}
	var id string
	key, err := m.Key()
	if err == nil {
		var body string
		if body, err = MarkReviewBody(escalationNote(rec.Round, rec.MaxRounds, escalationReason(rec.Escalation.Reason)), m); err == nil {
			id, err = FindReviewMarker(h, c.Evidence.Viewer, m, body)
		}
	}
	if err != nil {
		return HandoffProof{}, time.Time{}, &HandoffRefusal{Code: HandoffRefusedEvidence, Detail: "escalation marker is not one exact, unedited comment of the authenticated account", Err: err}
	}
	if detail := recordedEffectsProblem(rec, key, id); detail != "" {
		return refuse(detail)
	}
	for _, cm := range h.Comments {
		if cm.ID == id {
			return HandoffProof{Source: HandoffFromRecord, Label: automationStoppedLabel, Round: rec.Round, HeadSHA: rec.HeadSHA, EscalationCommentID: id}, cm.CreatedAt, nil
		}
	}
	return refuse("escalation comment is not in the history")
}

func recordIdentityProblem(rec *store.ReviewRecord, c ResumeCandidate) string {
	if problem := recordBindingProblem(rec, c); problem != "" {
		return problem
	}
	if !rec.ReconciliationCandidate() {
		return "record does not claim coverage of every write"
	}
	return ""
}

func recordBindingProblem(rec *store.ReviewRecord, c ResumeCandidate) string {
	switch {
	case !strings.EqualFold(rec.Repository, c.Repo) || rec.PR != c.Number:
		return "record is for another pull request"
	case rec.Branch != c.Evidence.HeadRef:
		return "record names another branch"
	case c.Claim != (github.PRIssueClaim{}) && rec.Issue != c.Claim.IssueNumber:
		return "record names another issue than the verified claim"
	}
	return ""
}

func recordedEffectsProblem(rec *store.ReviewRecord, commentKey, commentID string) string {
	wantLabel := labelKey(rec.HeadSHA, automationStoppedLabel)
	var comment, label *store.ReviewEffect
	for i, e := range rec.Effects {
		switch {
		case e.Key == commentKey:
			comment = &rec.Effects[i]
		case e.Key == wantLabel:
			label = &rec.Effects[i]
		case e.Kind == store.ReviewEffectLabel && e.Round == rec.Round && e.State != store.ReviewEffectAbsent:
			return "record names another label of this round"
		}
	}
	atRound := func(e *store.ReviewEffect) bool {
		return e.Round == rec.Round && strings.EqualFold(e.HeadSHA, rec.HeadSHA)
	}
	switch {
	case comment == nil:
		return "record does not name the escalation comment"
	case comment.Kind != store.ReviewEffectComment || !atRound(comment):
		return "record names the escalation comment for another effect, round or head"
	case comment.State != store.ReviewEffectConfirmed || comment.CommentID == "":
		return "record did not confirm the escalation comment"
	case comment.CommentID != commentID:
		return "record confirmed another comment than the marked one found"
	case label == nil:
		return "record holds no effect of the label"
	case label.Kind != store.ReviewEffectLabel || label.Target != automationStoppedLabel || !atRound(label):
		return "record names the label effect for another label, round or head"
	case label.State != store.ReviewEffectConfirmed:
		return "record did not confirm the label attach"
	}
	return ""
}

func handoffLabelEvent(h github.PRHistory, trusted github.PRActor, label, id string, at time.Time) (string, error) {
	var holds []github.PRLabelEvent
	for _, e := range h.LabelEvents {
		if strings.EqualFold(e.Label, needsHumanReviewLabel) || strings.EqualFold(e.Label, automationStoppedLabel) {
			holds = append(holds, e)
		}
	}
	switch {
	case len(holds) == 0:
		return "", handoffRefuse(HandoffRefusedEvent, "no event added the label")
	case len(holds) > 1:
		return "", handoffRefuse(HandoffRefusedEvent, "%d hold label events: the label was removed, reapplied or changed", len(holds))
	}
	e := holds[0]
	switch {
	case e.Removed || !strings.EqualFold(e.Label, label):
		return "", handoffRefuse(HandoffRefusedEvent, "the only hold label event is not the addition of the label")
	case e.ID == "":
		return "", handoffRefuse(HandoffRefusedEvent, "the label event has no ID")
	case e.Actor != trusted:
		return "", handoffRefuse(HandoffRefusedEvent, "the label was not added by the authenticated account")
	case e.CreatedAt.IsZero():
		return "", handoffRefuse(HandoffRefusedChronology, "the label event has no creation time")
	}
	switch gap := e.CreatedAt.Sub(at); {
	case gap == 0:
		return "", handoffRefuse(HandoffRefusedChronology, "the label event and the escalation comment share a second, so their order is unknown")
	case gap < 0:
		return "", handoffRefuse(HandoffRefusedChronology, "the label event precedes the escalation comment")
	case gap > handoffLabelWindow:
		return "", handoffRefuse(HandoffRefusedChronology, "the label event is more than %s after the escalation comment", handoffLabelWindow)
	}
	for _, c := range h.Comments {
		switch {
		case c.ID == id:
		case c.CreatedAt.Equal(at):
			return "", handoffRefuse(HandoffRefusedChronology, "another comment shares the second of the escalation comment")
		case c.CreatedAt.After(at):
			return "", handoffRefuse(HandoffRefusedSuperseded, "a comment follows the escalation comment")
		case c.Edited && c.LastEditedAt.IsZero():
			return "", handoffRefuse(HandoffRefusedChronology, "an earlier comment was edited at an unknown time")
		case c.Edited && c.LastEditedAt.Equal(at):
			return "", handoffRefuse(HandoffRefusedChronology, "an earlier comment was edited in the second of the escalation comment")
		case c.Edited && c.LastEditedAt.After(at):
			return "", handoffRefuse(HandoffRefusedSuperseded, "an earlier comment was edited after the escalation comment")
		}
	}
	return e.ID, nil
}
