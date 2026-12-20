package delivery

import (
	"fmt"
	"strings"
	"time"

	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/store"
)

// handoffLabelWindow bounds how long after the escalation comment the label
// event may stand. It is a deliberately conservative guard, not proof. The
// factory attaches the label right after the comment, and the calls in between
// (post, confirming read, attach) are each bounded by hostcmd.DefaultTimeout,
// so ten minutes covers a slow but ordinary handoff. A label that comes later
// is more likely a person's. Without a record the window, the order, the single
// event and the actor are all that link the label to the comment; with a
// covered record the confirmed label attach is the link and the window only
// adds to it. Refusing a slow legitimate handoff costs a manual step; accepting
// a person's label as the factory's would let automation override a human hold.
const handoffLabelWindow = 10 * time.Minute

// HandoffRefusalCode names why an active hold label is not proven to be the
// automatic technical handoff of the factory. The codes are stable.
type HandoffRefusalCode string

const (
	// HandoffRefusedInput means the pieces of evidence are unusable or describe
	// different repositories, pull requests, heads or accounts.
	HandoffRefusedInput HandoffRefusalCode = "input"
	// HandoffRefusedLabel means the label is not a hold label that stands alone
	// and that the proven escalation announces.
	HandoffRefusedLabel HandoffRefusalCode = "label"
	// HandoffRefusedEvidence means the comments (or the marker of a record) do not
	// prove a technical escalation; the cause is wrapped.
	HandoffRefusedEvidence HandoffRefusalCode = "evidence"
	// HandoffRefusedRecord means the review record is no usable, current claim of
	// a technical escalation.
	HandoffRefusedRecord HandoffRefusalCode = "record"
	// HandoffRefusedEvent means the label events are not exactly one addition of
	// the label by the authenticated account.
	HandoffRefusedEvent HandoffRefusalCode = "event"
	// HandoffRefusedChronology means the order of the escalation and the label
	// cannot be established from the timestamps.
	HandoffRefusedChronology HandoffRefusalCode = "chronology"
	// HandoffRefusedSuperseded means a later comment follows the escalation.
	HandoffRefusedSuperseded HandoffRefusalCode = "superseded"
)

// HandoffRefusal is the error of ProveTechnicalHandoff. Detail is fixed wording
// with counts and never repeats pull request text. Err is the cause of an
// evidence refusal (a *LegacyRefusal or an ErrReviewMarker error).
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

// HandoffSource names which evidence proved the escalation.
type HandoffSource string

const (
	// HandoffFromComments is a legacy or current escalation pair of exact host
	// comments (ParseLegacyReviewPair).
	HandoffFromComments HandoffSource = "comments"
	// HandoffFromRecord is a covered review record whose escalation comment is
	// found by its exact marker (FindReviewMarker).
	HandoffFromRecord HandoffSource = "record"
)

// HandoffInput is the evidence of one proof. History must be the complete
// result of Client.FetchPRHistory and Candidate the evidence of the same pull
// request, read for the same head; the authenticated account is the viewer of
// Candidate.Evidence.
type HandoffInput struct {
	Candidate ResumeCandidate
	History   github.PRHistory
	// Label is the active hold label to prove: needs-human-review or
	// automation-stopped.
	Label string
	// ConfiguredMaxRounds is the review budget configured now. Only the comment
	// source uses it.
	ConfiguredMaxRounds int
	// Record is the readable review record of the pull request, or nil when
	// none exists. A record is never skipped: with one, only the record source is
	// tried, so a record that does not prove the handoff never falls back to
	// comments. The caller must not pass nil for an unreadable record.
	Record *store.ReviewRecord
}

// HandoffProof says which escalation the label belongs to. It authorizes
// nothing: the caller still needs an eligibility check that refuses nothing
// but this label, a person's request and fresh reads before any write.
type HandoffProof struct {
	Source HandoffSource
	// Label is the proven label in its canonical spelling.
	Label string
	// Round and HeadSHA are the round and the full head of the escalation.
	Round   int
	HeadSHA string
	// EscalationCommentID and LabelEventID are the GraphQL IDs of the comment and
	// of the timeline event.
	EscalationCommentID string
	LabelEventID        string
	// Legacy is the parsed review pair of the comment source.
	Legacy *LegacyReview
	// legacyFix binds the unmarked pair byte for byte, including the optional
	// final line feed that the parser accepts.
	legacyFix store.ReviewResumeLegacyFix
}

// ProveTechnicalHandoff proves that an active hold label on a pull request is
// the label the factory attached automatically when a technical failure
// stopped its review. It is pure: it reads no GitHub state, writes nothing,
// removes no label, selects no next action and changes no eligibility result.
// CheckResumeEligibility keeps refusing both labels; this proof is the later
// evidence that refusal asks for.
//
// All of the following must hold, otherwise the refusal says which one:
//   - The history, the eligibility evidence and the caller name the same
//     repository, pull request and full head, and the history was read by the
//     authenticated account (login and type of the evidence).
//   - The label is a hold label, is on the pull request alone (the other hold
//     label is absent) and is the label the escalation announces: the legacy
//     pre-#143 template announces needs-human-review, the current one and every
//     record announce automation-stopped. A person's or risk gate's
//     needs-human-review therefore never matches a current escalation.
//   - The escalation is a technical failure, proven by one of two separate
//     sources. With no record it is the exact legacy pair of
//     ParseLegacyReviewPair. With a record it is a covered one
//     (ReconciliationCandidate) for this repository, pull request, branch and
//     head (and, when the verified claim is present, its issue), holding a
//     technical escalation of a known reason and no pending push or Ready. The
//     escalation comment is found by its exact marker, unedited and unique, and
//     the record confirmed that very comment ID (a deleted comment that was
//     reposted identically has another ID and proves nothing). The record also
//     holds the label effect of automation-stopped for the same round and head,
//     saved as an intent before the attach and CONFIRMED after it succeeded.
//     Anything else (missing, pending, absent, unknown state, another label,
//     round or head) is refused: a missing intent means a person's later label
//     from the same account was not attached by a covered run, and a pending
//     one cannot be told from a crash before the attach followed by such a
//     label. A record that fails never falls back to the comments.
//   - Every comment of the history has a unique ID and a creation time.
//   - The history holds exactly one label event of either hold label: the
//     addition of that label by the authenticated account. It comes strictly
//     after the escalation comment and within handoffLabelWindow. The lists of
//     comments and events are separate, so equal seconds are refused.
//   - No other comment, by anyone, is created at or after the escalation
//     comment, and no earlier comment was edited at, after or at an unknown time
//     relative to it (an edit can turn old text into a later intervention).
//   - The label event has a creation time.
//
// Evidence limits. The authenticated account is usually the operator's own, so
// a label that person attaches in the same position (for example right after
// posting the same escalation text) is indistinguishable. Edits of labels that
// are not hold labels, commits, reviews, the PR body and the Draft state are
// not in the history; the head equality and the eligibility check cover them.
// Timestamps have one-second resolution, a record is only a claim of its
// writer, and refusing every extra comment or hold event costs coverage on
// purpose. That includes a lost attach response: its pending effect is
// refused because it cannot be told from a crash before the attach followed by
// a person's label from the same account. The comment source has no record at
// all and rests on the order, the window and the actor alone.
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

// handoffContext checks that the history and the evidence are one coherent
// snapshot of the requested pull request.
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
	// Every comment needs an identity and a creation time, whichever source
	// proves the escalation: the order below rests on them.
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

// proveFromComments is the source without a record: the exact legacy or
// current escalation pair, nothing else. It sees no intent of the factory, so
// only order, uniqueness, actor and the time window link the label to it.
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

// proveFromRecord is the source of a covered record. Beyond the record's own
// claim it needs the escalation comment, found by its exact marker, to be the
// comment the record confirmed, and the record to confirm the label attach.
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

// recordIdentityProblem returns fixed wording when rec is no covered record of
// the candidate's repository, pull request, branch and, when the verified
// claim is present, issue, or "" when it is one. Coverage is only a claim of
// the writer: it makes the record worth reconciling and proves nothing.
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

// recordedEffectsProblem checks that the record names exactly the writes of
// this handoff: the escalation comment confirmed with the opaque ID that the
// marker lookup found (a comment deleted and reposted gets another ID, so an
// identical repost proves nothing), and the confirmed automation-stopped label
// effect for the same round and head. A covered run saves its intent before
// the attach and confirms it after, so a label the record lacks was not
// attached by a covered run, even right after the comment; a pending effect is
// refused too, since a crash before the attach followed by a person's label
// from the same account looks the same as a lost success. It returns fixed
// wording, or "" when the effects fit.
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

// handoffLabelEvent returns the ID of the one event that added label, after
// checking its actor, its place in time and that nothing follows the escalation
// comment id posted at at: no other comment is created at or after it, and no
// earlier comment was edited at, after or at an unknown time relative to it, as
// an edit can turn old text into a later intervention.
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
