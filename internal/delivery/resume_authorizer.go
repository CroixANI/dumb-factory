package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/store"
)

// ResumeRefusedReviewer means no reviewer is configured, so no automated review
// can be continued. The code is stable.
const ResumeRefusedReviewer ResumeRefusalCode = "reviewer"

// Bounds of the evidence authorizer.
const (
	// resumeSnapshotAttempts bounds the reads of one decision when the pull
	// request changes while its evidence is read.
	resumeSnapshotAttempts = 3
	// resumeMaxUnreadable is how many consecutive unreadable results turn into a
	// final refusal. A read failure carries no proof of being permanent (a
	// history beyond the bounds of the adapter looks like a truncated page), so a
	// caller that repeats an unreadable state, as ResumeStep does while a quota
	// pause ends, stops after this many reads in a row.
	resumeMaxUnreadable = 20
)

// errResumeUnstable reports that the pull request changed while its evidence was
// read, so the reads do not form one snapshot. It is not a refusal.
var errResumeUnstable = errors.New("the pull request changed while its evidence was read")

// ResumeEvidence is the read-only GitHub side of the authorizer; *github.Client
// satisfies it. Nothing in it writes.
type ResumeEvidence interface {
	FetchPREligibilityEvidence(ctx context.Context, repo string, number int) (github.PREligibilityEvidence, error)
	VerifyPRIssueClaim(ctx context.Context, repo string, number int, wantHead string) (github.PRIssueClaim, error)
	FetchPRHistory(ctx context.Context, repo string, number int, wantHead string) (github.PRHistory, error)
	FetchPRClosingEvidence(ctx context.Context, repo string, number int, commentIDs []string) (github.PRClosingEvidence, error)
	GetIssue(ctx context.Context, owner, repo string, number int) (github.Issue, error)
}

// ResumeRecordReader is the read-only record side of the authorizer;
// *store.ReviewRecords satisfies it. It must be the store of Repository().
type ResumeRecordReader interface {
	Repository() string
	Load(pr int) (store.ReviewRecord, error)
}

// ResumeTarget is the pull request the operator authorized: its repository, its
// number and the full head commit the operator observed. Every read of the
// authorizer is bound to all three.
type ResumeTarget struct {
	Repo string
	PR   int
	Head string
}

// ResumeAuthorization is the initial decision with the identity it is bound to:
// the pull request URL, its head branch, the issue of its verified claim (with
// the issue text, which is data for the prompt) and the authenticated account.
type ResumeAuthorization struct {
	Decision ResumeDecision
	PRURL    string
	Branch   string
	Issue    github.Issue
	Viewer   github.PRActor
	// Record is the review record the decision was derived from, or the zero
	// record (Revision 0) when only the legacy comments decided. RecordCheckpoint
	// binds a step to exactly this record.
	Record store.ReviewRecord
}

// resumeBinding is what the first authorization fixed and every later read must
// still show.
type resumeBinding struct {
	viewer github.PRActor
	url    string
	branch string
	issue  int
}

// ResumeEvidenceAuthorizer is the read-only authorizer of one explicit resume:
// it reads fresh evidence for one operator-authorized target, decides with
// DecideResume and binds the result to what it read. Authorize makes the initial
// decision and StepInput turns it into the input of ResumeStep; Revalidate is
// the ResumeAuthorizer of that step. It writes nothing, starts no harness and
// does not change the decision policy. It is safe for concurrent use.
//
// One decision reads, in this order: the eligibility evidence (only to refuse a
// moved head before the long reads), the complete history once, the review
// record, the issue claim at the observed head, and last a compact closing read.
// The closing read is one request that returns the eligibility evidence the
// decision uses (so a Draft promoted, a hold label or a closed pull request
// during the long reads is seen as it stands then) together with the identities
// that bind the history to that moment: the comment count and newest comment,
// the label event count and newest label event (a person who removed and added
// the hold label again leaves the same label set but another newest event), and
// the version data of every comment, whoever wrote it (the handoff proof refuses
// an edit of any earlier comment made after the escalation), which an edit
// changes while the counts stay the same. Anything that differs from the
// history read, a comment deleted meanwhile included, means the reads are no
// snapshot, and the whole read is repeated (a bounded number of times, then an
// unreadable state). A history with more than github.ClosingMaxComments
// comments refuses, since the closing read cannot bind it. The claim follows the
// long history read, so a competing claim that lands during it is seen. The
// record is read after the history, so every effect the history shows has its
// intent in the record. The reads are not atomic and nothing rereads without
// bound: a change after the closing read is seen by the next revalidation at
// the latest.
//
// A head other than the observed one refuses (head-changed) wherever it shows;
// the authorizer never decides for another head. Once an authorization
// succeeded, the authenticated account, the pull request URL, its branch and
// the issue of its claim are fixed: a later read that shows another one refuses
// instead of authorizing a different pull request. The record is never assumed:
// Only a missing record permits adopting the legacy comments (DecideResume).
// An adopted record pins the original pair and label event for later
// revalidation. A corrupt, foreign or otherwise unreadable record refuses.
//
// Errors: a *ResumeRefusal is final (ResumeStep does not retry it). Anything
// else means the state could not be read (a failed gh call, an incomplete,
// inconsistent or unstable read, a canceled context), which fails closed and
// which ResumeStep retries while a quota pause ends. Typed permanent GitHub
// conditions (a moved head, a closed pull request, a contended or unverified
// claim, an unsupported host) are refusals, and so is an unreadable state that
// repeated resumeMaxUnreadable times in a row. A canceled context never
// becomes a refusal and returns no decision.
type ResumeEvidenceAuthorizer struct {
	cfg     *config.Config
	gh      ResumeEvidence
	records ResumeRecordReader
	target  ResumeTarget
	// maxUnreadable is resumeMaxUnreadable; tests lower it.
	maxUnreadable int

	mu         sync.Mutex
	bound      *resumeBinding
	unreadable int
}

// NewResumeEvidenceAuthorizer returns the production authorizer on the real
// GitHub client and the record store of the repository this process owns. The
// store must belong to the target repository.
func NewResumeEvidenceAuthorizer(cfg *config.Config, gh *github.Client, records *store.ReviewRecords, target ResumeTarget) (*ResumeEvidenceAuthorizer, error) {
	if gh == nil || records == nil {
		return nil, errors.New("resume authorizer: the GitHub client and the record store are required")
	}
	return newResumeEvidenceAuthorizer(cfg, gh, records, target)
}

func newResumeEvidenceAuthorizer(cfg *config.Config, gh ResumeEvidence, records ResumeRecordReader, target ResumeTarget) (*ResumeEvidenceAuthorizer, error) {
	owner, name, ok := strings.Cut(target.Repo, "/")
	switch {
	case cfg == nil || gh == nil || records == nil:
		return nil, errors.New("resume authorizer: the configuration, the GitHub reads and the records are required")
	case !ok || owner == "" || name == "" || strings.Contains(name, "/") || !strings.EqualFold(target.Repo, cfg.Repo):
		return nil, errors.New("resume authorizer: the target is not the configured repository")
	case target.PR <= 0:
		return nil, errors.New("resume authorizer: the pull request number is not positive")
	case !git.IsCommitID(strings.ToLower(target.Head)):
		return nil, errors.New("resume authorizer: the target head is not a full commit")
	case !strings.EqualFold(records.Repository(), target.Repo):
		return nil, errors.New("resume authorizer: the record store belongs to another repository")
	}
	target.Head = strings.ToLower(target.Head)
	return &ResumeEvidenceAuthorizer{cfg: cfg, gh: gh, records: records, target: target, maxUnreadable: resumeMaxUnreadable}, nil
}

// Authorize reads fresh evidence and returns the initial decision with the
// identity it is bound to. The first success fixes the binding; a later call
// must show the same identity. It also reads the issue of the claim, which must
// be that claim's open issue.
func (a *ResumeEvidenceAuthorizer) Authorize(ctx context.Context) (ResumeAuthorization, error) {
	return a.authorize(ctx, true, a.records.Load)
}

// Revalidate is a ResumeAuthorizer: a fresh decision for the authorized target,
// refused when the identity of the first authorization changed. It fails closed
// (a refusal, not a decision) before Authorize succeeded.
func (a *ResumeEvidenceAuthorizer) Revalidate(ctx context.Context) (ResumeDecision, error) {
	if a.binding() == nil {
		return ResumeDecision{}, resumeRefuse(ResumeRefusedEvidence, "the target was not authorized before it was revalidated")
	}
	az, err := a.authorize(ctx, false, a.records.Load)
	if err != nil {
		return ResumeDecision{}, err
	}
	return az.Decision, nil
}

// StepInput returns the input of ResumeStep for az, which must be an
// authorization of this authorizer: the pull request, branch, issue and account
// must be the bound ones and the decision must be for the authorized head. Its
// Authorize is Revalidate.
func (a *ResumeEvidenceAuthorizer) StepInput(az ResumeAuthorization, checkpoint ResumeCheckpoint) (ResumeStepInput, error) {
	if checkpoint == nil {
		return ResumeStepInput{}, errors.New("resume authorizer: a checkpoint is required")
	}
	if err := a.owns(az); err != nil {
		return ResumeStepInput{}, err
	}
	issue := az.Issue
	return ResumeStepInput{
		Decision: az.Decision, PRURL: az.PRURL, Branch: az.Branch, Issue: &issue,
		Authorize: a.Revalidate, Checkpoint: checkpoint,
	}, nil
}

// RecordCheckpoint returns the production checkpoint of az (see
// ResumeRecordCheckpoint), bound to the record of the authorization and
// revalidating through this authorizer. The record store of the authorizer must
// be writable (*store.ReviewRecords is). A step the checkpoint does not carry is
// refused with ErrResumeRecordUnsupported and nothing is written. Pass the
// result to StepInput.
func (a *ResumeEvidenceAuthorizer) RecordCheckpoint(az ResumeAuthorization) (*ResumeRecordCheckpoint, error) {
	if err := a.owns(az); err != nil {
		return nil, err
	}
	records, ok := a.records.(ResumeRecordStore)
	if !ok {
		return nil, errors.New("resume authorizer: the record store cannot save")
	}
	return NewResumeRecordCheckpoint(records, az, a.Revalidate)
}

// owns reports whether az is an authorization of this authorizer: the pull
// request, branch, issue and account are the bound ones and the decision is for
// the authorized head.
func (a *ResumeEvidenceAuthorizer) owns(az ResumeAuthorization) error {
	b := a.binding()
	switch {
	case b == nil || az.PRURL != b.url || az.Branch != b.branch || az.Issue.Number != b.issue || az.Viewer != b.viewer:
		return errors.New("resume authorizer: the authorization is not the one this authorizer bound")
	case !strings.EqualFold(az.Decision.HeadSHA, a.target.Head):
		return errors.New("resume authorizer: the decision is not for the authorized head")
	}
	return nil
}

func (a *ResumeEvidenceAuthorizer) binding() *resumeBinding {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.bound
}

// resumeSnapshot is one bracketed read.
type resumeSnapshot struct {
	ev              github.PREligibilityEvidence
	claim           github.PRIssueClaim
	history         github.PRHistory
	record          store.ReviewRecord
	recErr          error
	promotionEvents []github.PRPromotionEvent
}

type resumeClosingRead func(context.Context, string, int, []string) (github.PRClosingEvidence, error)

func (s resumeSnapshot) input(t ResumeTarget, maxRounds int) ResumeInput {
	return ResumeInput{
		Candidate: ResumeCandidate{Repo: t.Repo, Number: t.PR, Head: t.Head, Evidence: s.ev, Claim: s.claim},
		History:   s.history, Record: s.record, RecordErr: s.recErr, ConfiguredMaxRounds: maxRounds,
	}
}

// loadRecord is the live store read, or the exact stored revision while a
// dispatch already holds the record lock.
func (a *ResumeEvidenceAuthorizer) authorize(ctx context.Context, withIssue bool, loadRecord func(int) (store.ReviewRecord, error)) (ResumeAuthorization, error) {
	if err := ctx.Err(); err != nil {
		return ResumeAuthorization{}, err
	}
	if !reviewEnabled(a.cfg) {
		return ResumeAuthorization{}, resumeRefuse(ResumeRefusedReviewer, "no reviewer is configured")
	}
	maxRounds := a.cfg.Reviewer.EffectiveMaxRounds()

	snap, err := a.snapshot(ctx, loadRecord, nil)
	if err != nil {
		return ResumeAuthorization{}, a.account(ctx, err)
	}
	if err := a.checkBinding(snap); err != nil {
		return ResumeAuthorization{}, a.final(ctx, err)
	}
	in := snap.input(a.target, maxRounds)
	d, err := DecideResume(in)
	if err != nil {
		return ResumeAuthorization{}, a.final(ctx, err)
	}
	if snap.recErr == nil && needsRecordedHandoffTimeline(snap.record) {
		if !promotionLabelsMatch(in.History.LabelEvents, snap.promotionEvents) {
			return ResumeAuthorization{}, a.final(ctx, resumeRefuse(ResumeRefusedEvidence, "promotion timeline and label history disagree"))
		}
		var approvalID string
		if d.Action == ResumeActionPromote {
			approvalID = d.reviewCommentID
		}
		if _, err := heldPromotionEvents(in, snap.promotionEvents, approvalID); err != nil {
			return ResumeAuthorization{}, a.final(ctx, err)
		}
	}
	az := ResumeAuthorization{Decision: d, PRURL: snap.ev.URL, Branch: snap.ev.HeadRef, Viewer: snap.ev.Viewer}
	if snap.recErr == nil {
		az.Record = snap.record
	}
	if withIssue {
		owner, name, _ := strings.Cut(a.target.Repo, "/")
		issue, err := a.gh.GetIssue(ctx, owner, name, snap.claim.IssueNumber)
		if err != nil {
			return ResumeAuthorization{}, a.account(ctx, a.classify(ctx, "the issue of the claim", err))
		}
		if issue.Number != snap.claim.IssueNumber || !strings.EqualFold(issue.State, "OPEN") {
			return ResumeAuthorization{}, a.final(ctx, resumeRefuse(ResumeRefusedClaim, "the issue of the claim is not the open issue it names"))
		}
		az.Issue = issue
	}
	if err := ctx.Err(); err != nil {
		return ResumeAuthorization{}, err
	}
	if err := a.bind(snap); err != nil {
		return ResumeAuthorization{}, a.final(ctx, err)
	}
	// Only a complete authorization ends a run of unreadable results: a good
	// snapshot followed by a failing issue read is still one failure.
	a.settle()
	return az, nil
}

// final returns a decision-level refusal, or the cancellation that outranks it.
func (a *ResumeEvidenceAuthorizer) final(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	a.settle()
	return err
}

// settle ends the run of unreadable results.
func (a *ResumeEvidenceAuthorizer) settle() {
	a.mu.Lock()
	a.unreadable = 0
	a.mu.Unlock()
}

// snapshot reads the bracketed evidence, repeating the whole read a bounded
// number of times when the pull request changes meanwhile.
func (a *ResumeEvidenceAuthorizer) snapshot(ctx context.Context, loadRecord func(int) (store.ReviewRecord, error), closeRead resumeClosingRead) (resumeSnapshot, error) {
	for attempt := 1; ; attempt++ {
		snap, err := a.read(ctx, loadRecord, closeRead)
		if errors.Is(err, errResumeUnstable) && attempt < resumeSnapshotAttempts && ctx.Err() == nil {
			continue
		}
		return snap, err
	}
}

func (a *ResumeEvidenceAuthorizer) read(ctx context.Context, loadRecord func(int) (store.ReviewRecord, error), closeRead resumeClosingRead) (resumeSnapshot, error) {
	t := a.target
	// A cheap read that refuses a moved head before the long reads start.
	early, err := a.gh.FetchPREligibilityEvidence(ctx, t.Repo, t.PR)
	if err != nil {
		return resumeSnapshot{}, a.classify(ctx, "the eligibility evidence", err)
	}
	if err := a.sameHead(ctx, early.HeadSHA); err != nil {
		return resumeSnapshot{}, err
	}
	history, err := a.gh.FetchPRHistory(ctx, t.Repo, t.PR, t.Head)
	if err != nil {
		return resumeSnapshot{}, a.classify(ctx, "the history", err)
	}
	rec, recErr := loadRecord(t.PR)
	if err := ctx.Err(); err != nil {
		return resumeSnapshot{}, err
	}
	if closeRead == nil {
		closeRead = a.gh.FetchPRClosingEvidence
		if recErr == nil && needsRecordedHandoffTimeline(rec) {
			reader, ok := a.gh.(promotionEvidenceReader)
			if !ok {
				return resumeSnapshot{}, unsupported("the GitHub client cannot verify the held timeline")
			}
			closeRead = reader.FetchPRPromotionClosingEvidence
		}
	}
	// The claim follows the long history read, so a competitor that claimed the
	// issue meanwhile contends with this pull request.
	claim, err := a.gh.VerifyPRIssueClaim(ctx, t.Repo, t.PR, t.Head)
	if err != nil {
		return resumeSnapshot{}, a.classify(ctx, "the issue claim", err)
	}
	ids := commentIDs(history)
	if len(ids) > github.ClosingMaxComments {
		return resumeSnapshot{}, resumeRefuse(ResumeRefusedEvidence, "the history has %d comments, more than the %d the closing read binds", len(ids), github.ClosingMaxComments)
	}
	closing, err := closeRead(ctx, t.Repo, t.PR, ids)
	if errors.Is(err, github.ErrCommentMissing) && ctx.Err() == nil {
		// A comment of the history was deleted since it was read: the history is
		// stale, and reading it again settles that. Any other incomplete or
		// inconsistent closing evidence stays an unreadable state.
		return resumeSnapshot{}, errResumeUnstable
	}
	if err != nil {
		return resumeSnapshot{}, a.classify(ctx, "the closing evidence", err)
	}
	if err := a.sameHead(ctx, closing.Evidence.HeadSHA); err != nil {
		return resumeSnapshot{}, err
	}
	if recErr == nil && rec.HeadSHA == t.Head && rec.Verdict != nil && rec.Verdict.BaseSHA != "" && rec.Verdict.BaseSHA != closing.Evidence.BaseSHA {
		return resumeSnapshot{}, resumeRefuse(ResumeRefusedBase, "the reviewed base revision changed")
	}
	if !closingMatches(history, closing, ids) {
		return resumeSnapshot{}, errResumeUnstable
	}
	return resumeSnapshot{ev: closing.Evidence, claim: claim, history: history, record: rec, recErr: recErr, promotionEvents: closing.PromotionEvents}, nil
}

// Start requiring the timeline at the preserved push, before the next
// round can acquire publication provenance.
func needsRecordedHandoffTimeline(rec store.ReviewRecord) bool {
	if rec.RecordedPreservedHandoff() {
		return true
	}
	b := rec.ResumeHandoff
	return b != nil && b.LegacyFix == nil && b.LandedFix == nil && rec.PreservedFixRef != "" && !hasRecordedRepair(rec)
}

// commentIDs are the IDs of every comment of the history, in order. The decision
// relies on all of them: it parses the account's, and the handoff proof refuses
// an edit of any earlier comment, whoever wrote it, made after the escalation.
func commentIDs(h github.PRHistory) []string {
	ids := make([]string, len(h.Comments))
	for i, c := range h.Comments {
		ids[i] = c.ID
	}
	return ids
}

// closingMatches reports whether the closing read describes the history that was
// read: the same counts and newest items, and for each comment the same author,
// creation and last edit.
func closingMatches(h github.PRHistory, c github.PRClosingEvidence, ids []string) bool {
	lastComment, lastEvent := "", ""
	if n := len(h.Comments); n > 0 {
		lastComment = h.Comments[n-1].ID
	}
	if n := len(h.LabelEvents); n > 0 {
		lastEvent = h.LabelEvents[n-1].ID
	}
	if c.CommentCount != len(h.Comments) || c.LastCommentID != lastComment ||
		c.LabelEventCount != len(h.LabelEvents) || c.LastLabelEventID != lastEvent || len(c.Comments) != len(ids) {
		return false
	}
	byID := make(map[string]github.PRComment, len(h.Comments))
	for _, cm := range h.Comments {
		byID[cm.ID] = cm
	}
	for i, v := range c.Comments {
		cm, ok := byID[ids[i]]
		if !ok || v.ID != cm.ID || v.Author != cm.Author || !v.CreatedAt.Equal(cm.CreatedAt) ||
			v.Edited != cm.Edited || !v.LastEditedAt.Equal(cm.LastEditedAt) {
			return false
		}
	}
	return true
}

// sameHead refuses a head other than the observed one.
func (a *ResumeEvidenceAuthorizer) sameHead(ctx context.Context, head string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !strings.EqualFold(head, a.target.Head) {
		return resumeRefuse(ResumeRefusedHeadChanged, "head moved since it was observed")
	}
	return nil
}

// classify turns a failed read into a final refusal, for the conditions the
// adapters type, or into the unreadable state that a caller may retry. The
// refusal wording is fixed: it never repeats a message of gh.
func (a *ResumeEvidenceAuthorizer) classify(ctx context.Context, what string, err error) error {
	var (
		moved     *github.HeadMismatchError
		notOpen   *github.PRNotOpenError
		contended *github.ClaimContendedError
	)
	switch {
	case ctx.Err() != nil:
		return fmt.Errorf("read %s: %w", what, ctx.Err())
	case errors.As(err, &moved):
		return resumeRefuse(ResumeRefusedHeadChanged, "head moved since it was observed")
	case errors.As(err, &notOpen):
		return resumeRefuse(ResumeRefusedNotOpen, "pull request is not open")
	case errors.As(err, &contended), errors.Is(err, github.ErrUnverifiedClaim):
		return resumeRefuse(ResumeRefusedClaim, "issue claim is not verified")
	case errors.Is(err, github.ErrUnsupported):
		return resumeRefuse(ResumeRefusedEvidence, "the host cannot read the evidence this resume needs")
	}
	return fmt.Errorf("read %s of the pull request: %w", what, err)
}

// account counts consecutive unreadable results (one per call that ended in
// one, however much it read) and makes the last one of a long run final. A
// cancellation is not counted, and a refusal ends the run. Only a complete
// authorization ends it otherwise (settle).
func (a *ResumeEvidenceAuthorizer) account(ctx context.Context, err error) error {
	var refusal *ResumeRefusal
	a.mu.Lock()
	defer a.mu.Unlock()
	// A canceled context outranks everything and leaves the run as it was: it
	// says nothing about the evidence, whatever the read that it cut short
	// classified.
	if cerr := ctx.Err(); cerr != nil {
		return cerr
	}
	if errors.As(err, &refusal) {
		a.unreadable = 0
		return err
	}
	a.unreadable++
	if a.unreadable < a.maxUnreadable {
		return err
	}
	r := resumeRefuse(ResumeRefusedEvidence, "the evidence stayed unreadable for %d consecutive reads", a.unreadable)
	switch {
	case errors.Is(err, github.ErrIncomplete):
		r.Err = github.ErrIncomplete
	case errors.Is(err, github.ErrInconsistent):
		r.Err = github.ErrInconsistent
	case errors.Is(err, errResumeUnstable):
		r.Err = errResumeUnstable
	}
	return r
}

// checkBinding refuses a read of another account, pull request URL, branch or
// issue than the ones the first authorization fixed.
func (a *ResumeEvidenceAuthorizer) checkBinding(s resumeSnapshot) error {
	b := a.binding()
	if b == nil {
		return nil
	}
	switch {
	case s.ev.Viewer != b.viewer:
		return resumeRefuse(ResumeRefusedAuthor, "the authenticated account changed since the authorization")
	case s.ev.URL != b.url:
		return resumeRefuse(ResumeRefusedIdentity, "the pull request URL changed since the authorization")
	case s.ev.HeadRef != b.branch:
		return resumeRefuse(ResumeRefusedBranch, "the head branch changed since the authorization")
	case s.claim.IssueNumber != b.issue:
		return resumeRefuse(ResumeRefusedClaim, "the issue claim changed since the authorization")
	}
	return nil
}

// bind fixes the binding on the first success; a concurrent success must agree.
func (a *ResumeEvidenceAuthorizer) bind(s resumeSnapshot) error {
	a.mu.Lock()
	if a.bound == nil {
		a.bound = &resumeBinding{viewer: s.ev.Viewer, url: s.ev.URL, branch: s.ev.HeadRef, issue: s.claim.IssueNumber}
		a.mu.Unlock()
		return nil
	}
	a.mu.Unlock()
	return a.checkBinding(s)
}
