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
	"dumb-factory/internal/prompts"
	"dumb-factory/internal/repoid"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

const ResumeRefusedReviewer ResumeRefusalCode = "reviewer"

const (
	resumeSnapshotAttempts = 3
	resumeMaxUnreadable    = 20
)

var errResumeUnstable = errors.New("the pull request changed while its evidence was read")

type ResumeEvidence interface {
	FetchPREligibilityEvidence(ctx context.Context, repo string, number int) (github.PREligibilityEvidence, error)
	VerifyPRIssueClaim(ctx context.Context, repo string, number int, wantHead string) (github.PRIssueClaim, error)
	VerifyListedPRIssueClaim(ctx context.Context, repo string, number int) (github.PRIssueClaim, error)
	FetchPRHistory(ctx context.Context, repo string, number int, wantHead string) (github.PRHistory, error)
	FetchPRClosingEvidence(ctx context.Context, repo string, number int, commentIDs []string) (github.PRClosingEvidence, error)
	GetIssue(ctx context.Context, owner, repo string, number int) (github.Issue, error)
}

type ResumeRecordReader interface {
	Repository() string
	Load(pr int) (store.ReviewRecord, error)
}

type ResumeTarget struct {
	Repo string
	PR   int
	Head string
}

type ResumeAuthorization struct {
	Decision ResumeDecision
	PRURL    string
	Branch   string
	Issue    github.Issue
	Viewer   github.PRActor
	Record   store.ReviewRecord

	commentLinks map[string]string
	history      []prompts.ReviewRound
}

type resumeBinding struct {
	viewer github.PRActor
	url    string
	branch string
	issue  int
}

type ResumeEvidenceAuthorizer struct {
	cfg           *config.Config
	gh            ResumeEvidence
	records       ResumeRecordReader
	target        ResumeTarget
	maxUnreadable int

	mu         sync.Mutex
	bound      *resumeBinding
	unreadable int
}

func NewResumeEvidenceAuthorizer(cfg *config.Config, gh *github.Client, records *store.ReviewRecords, target ResumeTarget) (*ResumeEvidenceAuthorizer, error) {
	if gh == nil || records == nil {
		return nil, errors.New("resume authorizer: the GitHub client and the record store are required")
	}
	return newResumeEvidenceAuthorizer(cfg, gh, records, target)
}

func newResumeEvidenceAuthorizer(cfg *config.Config, gh ResumeEvidence, records ResumeRecordReader, target ResumeTarget) (*ResumeEvidenceAuthorizer, error) {
	_, name, bothPresent := repoid.Split(target.Repo)
	switch {
	case cfg == nil || gh == nil || records == nil:
		return nil, errors.New("resume authorizer: the configuration, the GitHub reads and the records are required")
	case !bothPresent || strings.Contains(name, "/") || !strings.EqualFold(target.Repo, cfg.Repo):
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

func (a *ResumeEvidenceAuthorizer) Authorize(ctx context.Context) (ResumeAuthorization, error) {
	return a.authorize(ctx, true, a.records.Load)
}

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
		Authorize: a.Revalidate, Checkpoint: checkpoint, history: az.history,
	}, nil
}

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
		timelineInput, err := boundTimelineInput(in, d.Handoff)
		if err != nil {
			return ResumeAuthorization{}, a.final(ctx, err)
		}
		if _, err := heldPromotionEvents(timelineInput, snap.promotionEvents, approvalID); err != nil {
			return ResumeAuthorization{}, a.final(ctx, err)
		}
	}
	az := ResumeAuthorization{Decision: d, PRURL: snap.ev.URL, Branch: snap.ev.HeadRef, Viewer: snap.ev.Viewer, commentLinks: commentLinks(snap.history)}
	if snap.recErr == nil {
		az.Record = snap.record
	}
	if withIssue {
		owner, name, _ := repoid.Split(a.target.Repo)
		issue, err := a.gh.GetIssue(ctx, owner, name, snap.claim.IssueNumber)
		if err != nil {
			return ResumeAuthorization{}, a.account(ctx, a.classify(ctx, "the issue of the claim", err))
		}
		if issue.Number != snap.claim.IssueNumber || !strings.EqualFold(issue.State, "OPEN") {
			return ResumeAuthorization{}, a.final(ctx, resumeRefuse(ResumeRefusedClaim, "the issue of the claim is not the open issue it names"))
		}
		az.Issue = issue
		if d.Action == ResumeActionReview {
			az.history = resumeReviewHistory(d.resumeFixes, snap.history)
		}
	}
	if err := ctx.Err(); err != nil {
		return ResumeAuthorization{}, err
	}
	if err := a.bind(snap); err != nil {
		return ResumeAuthorization{}, a.final(ctx, err)
	}
	a.settle()
	return az, nil
}

func (a *ResumeEvidenceAuthorizer) final(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	a.settle()
	return err
}

func (a *ResumeEvidenceAuthorizer) settle() {
	a.mu.Lock()
	a.unreadable = 0
	a.mu.Unlock()
}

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
		return resumeSnapshot{}, errResumeUnstable
	}
	if err != nil {
		return resumeSnapshot{}, a.classify(ctx, "the closing evidence", err)
	}
	if err := a.sameHead(ctx, closing.Evidence.HeadSHA); err != nil {
		return resumeSnapshot{}, err
	}
	if recErr == nil && rec.HeadSHA == t.Head && rec.Verdict != nil && pinsReviewedBase(*rec.Verdict) && rec.Verdict.BaseSHA != closing.Evidence.BaseSHA {
		return resumeSnapshot{}, resumeRefuse(ResumeRefusedBase, "the reviewed base revision changed")
	}
	if !closingMatches(history, closing, ids) {
		return resumeSnapshot{}, errResumeUnstable
	}
	return resumeSnapshot{ev: closing.Evidence, claim: claim, history: history, record: rec, recErr: recErr, promotionEvents: closing.PromotionEvents}, nil
}

func pinsReviewedBase(v store.ReviewVerdict) bool {
	return v.BaseSHA != "" && (v.BasePinned || v.Provider == runner.ProviderAntigravity)
}

func needsRecordedHandoffTimeline(rec store.ReviewRecord) bool {
	if rec.RecordedPreservedHandoff() || continuesReviewerStop(rec) {
		return true
	}
	b := rec.ResumeHandoff
	return b != nil && b.LegacyFix == nil && b.LandedFix == nil && rec.PreservedFixRef != "" && !hasRecordedRepair(rec)
}

func commentIDs(h github.PRHistory) []string {
	ids := make([]string, len(h.Comments))
	for i, c := range h.Comments {
		ids[i] = c.ID
	}
	return ids
}

func resumeReviewHistory(fixes []store.ReviewResumeFix, h github.PRHistory) []prompts.ReviewRound {
	if len(fixes) == 0 {
		return nil
	}
	bodies := make(map[string]string, len(h.Comments))
	for _, c := range h.Comments {
		bodies[c.ID] = c.Body
	}
	var rounds []prompts.ReviewRound
	for _, fix := range fixes {
		body, ok := bodies[fix.Review.CommentID]
		if ok && reviewBodyDigest(body) == fix.ReviewBodySHA256 {
			rounds = append(rounds, prompts.ReviewRound{Round: fix.Review.Round, Head: fix.Review.HeadSHA, Fix: fix.Push.Target, Findings: body})
		}
	}
	return rounds
}

func commentLinks(h github.PRHistory) map[string]string {
	links := make(map[string]string, len(h.Comments))
	for _, c := range h.Comments {
		links[c.ID] = c.URL
	}
	return links
}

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

func (a *ResumeEvidenceAuthorizer) sameHead(ctx context.Context, head string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !strings.EqualFold(head, a.target.Head) {
		return resumeRefuse(ResumeRefusedHeadChanged, "head moved since it was observed")
	}
	return nil
}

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

func (a *ResumeEvidenceAuthorizer) account(ctx context.Context, err error) error {
	var refusal *ResumeRefusal
	a.mu.Lock()
	defer a.mu.Unlock()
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
