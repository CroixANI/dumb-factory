package delivery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"

	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

var (
	ErrResumeRecordUnsupported = errors.New("the resume record checkpoint does not carry this step")
	ErrResumeRecordChanged     = errors.New("the review record or the step is not the authorized one")
	ErrResumeRecordVerdict     = errors.New("the verdict cannot be stored as a publishable review comment")
)

type ResumeRecordStore interface {
	ResumeRecordReader
	Save(rec store.ReviewRecord) (store.ReviewRecord, error)
}

type ResumeRecordCheckpoint struct {
	records   ResumeRecordStore
	authorize ResumeAuthorizer
	decision  ResumeDecision
	viewer    github.PRActor
	pr        int

	commentLinks map[string]string

	mu      sync.Mutex
	state   resumeCheckpointState
	stored  []byte
	create  *store.ReviewRecord
	current store.ReviewRecord
	landed  *store.ReviewRecord
}

type resumeCheckpointState int

const (
	checkpointNew resumeCheckpointState = iota
	checkpointStarted
	checkpointFinished
)

func NewResumeRecordCheckpoint(records ResumeRecordStore, az ResumeAuthorization, revalidate ResumeAuthorizer) (*ResumeRecordCheckpoint, error) {
	if records == nil || revalidate == nil {
		return nil, errors.New("resume checkpoint: the record store and the revalidation are required")
	}
	repo, pr, err := github.ParsePRURL(az.PRURL)
	if err != nil || !strings.EqualFold(repo, records.Repository()) {
		return nil, fmt.Errorf("%w: the pull request does not match the record store", ErrResumeRecordChanged)
	}
	if az.Decision.Legacy && az.Decision.Action == ResumeActionFix {
		return newLegacyFixCheckpoint(records, az, revalidate, pr)
	}
	if err := checkpointRow(az.Decision, az.Record, records.Repository()); err != nil {
		return nil, err
	}
	if pr != az.Record.PR ||
		az.Branch != az.Record.Branch || az.Issue.Number != az.Record.Issue {
		return nil, fmt.Errorf("%w: the record does not match the authorized pull request, branch or issue", ErrResumeRecordChanged)
	}
	stored, err := json.Marshal(az.Record)
	if err != nil {
		return nil, fmt.Errorf("resume checkpoint: encode the authorized record: %w", err)
	}
	return &ResumeRecordCheckpoint{records: records, authorize: revalidate, decision: az.Decision, viewer: az.Viewer, pr: pr, stored: stored, commentLinks: az.commentLinks}, nil
}

func newLegacyFixCheckpoint(records ResumeRecordStore, az ResumeAuthorization, revalidate ResumeAuthorizer, pr int) (*ResumeRecordCheckpoint, error) {
	d := az.Decision
	p := d.Handoff
	switch {
	case d.Action != ResumeActionFix:
		return nil, unsupported("only the legacy fix step can be checkpointed")
	case p == nil || p.Legacy == nil || p.Source != HandoffFromComments || p.Legacy.Failure != LegacyFixFailed ||
		p.Round != d.Round || p.HeadSHA != d.HeadSHA || p.Label != p.legacyFix.Label ||
		p.EscalationCommentID == "" || p.LabelEventID == "" || p.legacyFix.ReviewCommentID == "" ||
		p.legacyFix.ReviewBodySHA256 == "" || p.legacyFix.EscalationBodySHA256 == "":
		return nil, unsupported("a legacy fix needs the exact original request for changes and its automatic hold")
	}
	expected := legacyDecision(*p.Legacy)
	expected.Handoff = p
	if !sameResumeStep(d, expected) {
		return nil, ErrResumeRecordChanged
	}
	binding := p.legacyFix
	want := store.ReviewRecord{
		Repository: records.Repository(), PR: pr, Branch: az.Branch, Issue: az.Issue.Number,
		HeadSHA: d.HeadSHA, Round: d.Round, MaxRounds: d.RecordedMax, Phase: store.ReviewPhaseFix,
		Verdict: storedResumeVerdict(d.Review, d.Provider, d.Model),
		ResumeHandoff: &store.ReviewResumeHandoff{
			EscalationCommentID: p.EscalationCommentID, LabelEventID: p.LabelEventID, LegacyFix: &binding,
		},
	}
	cp := &ResumeRecordCheckpoint{records: records, authorize: revalidate, decision: d, pr: pr, commentLinks: az.commentLinks}
	rec := az.Record
	if rec.Revision == 0 {
		if !reflect.DeepEqual(rec, store.ReviewRecord{}) {
			return nil, ErrResumeRecordChanged
		}
		cp.create = &want
		return cp, nil
	}
	want.SchemaVersion, want.Revision, want.UpdatedAt = rec.SchemaVersion, rec.Revision, rec.UpdatedAt
	if !reflect.DeepEqual(want, rec) {
		return nil, ErrResumeRecordChanged
	}
	var err error
	if cp.stored, err = json.Marshal(rec); err != nil {
		return nil, fmt.Errorf("resume checkpoint: encode the authorized record: %w", err)
	}
	return cp, nil
}

func unsupported(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrResumeRecordUnsupported, fmt.Sprintf(format, args...))
}

func checkpointRow(d ResumeDecision, rec store.ReviewRecord, repo string) error {
	switch {
	case rec.Revision == 0:
		return unsupported("the step needs an existing review record")
	case !strings.EqualFold(rec.Repository, repo):
		return unsupported("the record belongs to another repository than the store")
	case d.Action != ResumeActionReview && d.Action != ResumeActionFix:
		return unsupported("the action is not a local fix or review")
	case d.RecordedMax != rec.MaxRounds || d.MaxRounds > rec.MaxRounds || d.Round > d.MaxRounds:
		return unsupported("the budget of the decision is not the one of the record")
	case rec.PreservedFixRef != "" &&
		(len(rec.Effects) == 0 || rec.Effects[len(rec.Effects)-1].State != store.ReviewEffectConfirmed):
		return unsupported("the preserved fix push needs confirmation before review")
	}
	if b := rec.ResumeHandoff; b != nil && b.LegacyFix != nil {
		return checkpointLegacyReviewRow(d, rec)
	}
	if d.Legacy || !rec.ReconciliationCandidate() {
		return unsupported("the record does not claim coverage of every write")
	}
	key, err := ReviewMarker{Repo: rec.Repository, PR: rec.PR, HeadSHA: rec.HeadSHA, Round: rec.Round, Kind: ReviewMarkerReview}.Key()
	if err != nil {
		return unsupported("the review comment of the round has no key")
	}
	var comment *store.ReviewEffect
	for i := range rec.Effects {
		if rec.Effects[i].Key == key {
			comment = &rec.Effects[i]
		}
	}
	v := rec.Verdict
	confirmedReview := comment != nil && comment.Kind == store.ReviewEffectComment && comment.State == store.ReviewEffectConfirmed &&
		comment.CommentID != "" && comment.Round == rec.Round && comment.HeadSHA == rec.HeadSHA && comment.Target == ""
	if d.Round != rec.Round {
		switch {
		case d.Action != ResumeActionReview || rec.Phase != store.ReviewPhasePush || d.Round != rec.Round+1:
			return unsupported("only the next review after a fix push can advance the round")
		case !confirmedReview || v == nil || v.Verdict != store.ReviewVerdictRequestChanges ||
			d.Review != nil || d.FixSHA != "" || d.Provider != "" || d.Model != "":
			return unsupported("a new round needs a confirmed request for changes from the previous round")
		}
		if d.Handoff == nil && hasRecordedRepair(rec) {
			return checkpointRepairedFix(d, rec, comment.CommentID)
		}
		if d.HeadSHA != rec.FixSHA {
			return unsupported("a new round needs the exact fix head")
		}
		if d.Handoff != nil || rec.Escalation != nil || rec.ResumeHandoff != nil {
			b := rec.ResumeHandoff
			if b == nil || b.LandedFix != nil || !matchesBoundHandoff(b, d.Handoff, rec.Round, rec.HeadSHA) {
				return unsupported("a held next review needs the original bound handoff and its exact fix push")
			}
			if hasRecordedRepair(rec) {
				return checkpointRepairedFix(d, rec, comment.CommentID)
			}
			if !technicalHandoffFix(rec, b.EscalationCommentID) {
				return unsupported("a held next review needs the exact fix push")
			}
		} else if len(rec.Effects) != 2 {
			return unsupported("a new round needs only the review and fix push effects")
		}
		moved, later, err := recordHops(rec, d.HeadSHA)
		if err != nil || len(moved) != 1 || !moved[0].fix || len(later) != 0 {
			return unsupported("a new round needs a single landed fix push from the previous head")
		}
		for _, e := range rec.Effects {
			if e.Kind == store.ReviewEffectPush && (e.Round != rec.Round || e.CommentID != "") {
				return unsupported("the fix push effect does not match the previous round")
			}
		}
		if len(rec.ResumeFixes) != 0 && len(d.resumeFixes) != len(rec.ResumeFixes)+1 {
			return unsupported("the next review needs the confirmed preserved fix provenance")
		}
		return nil
	}
	if d.Action == ResumeActionReview && hasRecordedPush(rec) {
		if d.Review != nil || d.FixSHA != "" || d.Provider != "" || d.Model != "" {
			return unsupported("a repaired review needs a decision without a verdict or fix")
		}
		if d.Handoff != nil {
			if rec.Phase != store.ReviewPhaseReview || d.HeadSHA != rec.HeadSHA {
				return unsupported("a held repaired review needs a verified start at its exact head")
			}
			projected, err := checkpointRepairedHandoff(d, rec)
			if err != nil {
				return err
			}
			if !slices.Equal(d.repairEffects, projected.Effects) {
				return unsupported("the decision does not hold the exact repaired review effects")
			}
			rec = projected
		}
		if _, err := repairedReviewIntent(rec, d.HeadSHA); err != nil {
			return unsupported("%s", err)
		}
		return nil
	}
	if !strings.EqualFold(d.HeadSHA, rec.HeadSHA) {
		return unsupported("the record has no landed repair at the authorized head")
	}
	readback := d.Action == ResumeActionFix && d.reviewCommentID != "" && d.Handoff == nil &&
		rec.Phase == store.ReviewPhaseVerdict && rec.Escalation == nil && rec.ResumeHandoff == nil &&
		(len(rec.Effects) == 0 || len(rec.Effects) == 1 && comment != nil && *comment == (store.ReviewEffect{
			Key: key, Kind: store.ReviewEffectComment, State: store.ReviewEffectPending, Round: rec.Round, HeadSHA: rec.HeadSHA,
		}))
	repairedFix := d.Action == ResumeActionFix && hasRecordedRepair(rec)
	if !repairedFix {
		for _, e := range rec.Effects {
			if e.Kind == store.ReviewEffectPush || e.State == store.ReviewEffectPending && !readback {
				return unsupported("the record holds a push or a pending write")
			}
		}
	}
	if d.Action == ResumeActionReview {
		if rec.Phase != store.ReviewPhaseReview || v != nil || comment != nil || d.Review != nil || d.FixSHA != "" {
			return unsupported("a review needs the review phase with no verdict and no review comment effect")
		}
		if b := rec.ResumeHandoff; b != nil && (b.LandedFix == nil ||
			!matchesBoundHandoff(b, d.Handoff, rec.Round-1, b.LandedFix.ReviewedSHA)) {
			return unsupported("the next review needs its original bound handoff")
		}
		return nil
	}
	switch {
	case rec.Phase != store.ReviewPhaseVerdict && rec.Phase != store.ReviewPhaseFix, v == nil || v.Verdict != store.ReviewVerdictRequestChanges:
		return unsupported("a fix needs the verdict or fix phase of a request for changes")
	case !readback && !repairedFix && (!confirmedReview || comment.CommentID != d.reviewCommentID):
		return unsupported("the fix needs confirmation of the exact review comment")
	case d.FixSHA != "" || d.Provider != v.Provider || d.Model != v.Model || !reflect.DeepEqual(d.Review, reviewResult(v)):
		return unsupported("the decision is not the stored request for changes")
	}
	if repairedFix {
		return checkpointRepairedFix(d, rec, d.reviewCommentID)
	}
	if p := d.Handoff; p != nil {
		if p.Source != HandoffFromRecord || p.Label != automationStoppedLabel || p.Round != rec.Round || p.HeadSHA != rec.HeadSHA ||
			p.LabelEventID == "" || !technicalHandoffFix(rec, p.EscalationCommentID) {
			return unsupported("a technical fix needs the proven original escalation and its confirmed effects")
		}
		if b := rec.ResumeHandoff; b != nil && (p.EscalationCommentID != b.EscalationCommentID || p.LabelEventID != b.LabelEventID) {
			return unsupported("the handoff does not match the stored binding")
		}
	} else if rec.Escalation != nil || rec.ResumeHandoff != nil {
		return unsupported("a fix of an escalated record needs its proven handoff")
	}
	return nil
}

func checkpointRepairedFix(d ResumeDecision, rec store.ReviewRecord, id string) error {
	if d.Action == ResumeActionReview && d.HeadSHA == rec.HeadSHA {
		return unsupported("the next review needs the landed tip of the repaired fix")
	}
	if d.Handoff != nil {
		var err error
		rec, err = checkpointRepairedHandoff(d, rec)
		if err != nil {
			return err
		}
	}
	effects, _, err := repairedFixEffects(rec, d.HeadSHA, id)
	if err != nil {
		return unsupported("%s", err)
	}
	if !slices.Equal(d.repairEffects, effects) {
		return unsupported("the decision does not hold the exact repaired fix effects")
	}
	return nil
}

func checkpointRepairedHandoff(d ResumeDecision, rec store.ReviewRecord) (store.ReviewRecord, error) {
	p := d.Handoff
	b := rec.ResumeHandoff
	if p.Source != HandoffFromRecord || p.Label != automationStoppedLabel || p.Round != rec.Round || p.HeadSHA != rec.HeadSHA ||
		p.LabelEventID == "" || b != nil && !matchesBoundHandoff(b, p, rec.Round, rec.HeadSHA) {
		return store.ReviewRecord{}, unsupported("the repaired round needs its original technical handoff")
	}
	projected, err := repairedHandoffRecord(rec, p.EscalationCommentID)
	if err != nil {
		return store.ReviewRecord{}, unsupported("%s", err)
	}
	return projected, nil
}

func checkpointLegacyReviewRow(d ResumeDecision, rec store.ReviewRecord) error {
	b := rec.ResumeHandoff
	switch {
	case !d.Legacy || d.Action != ResumeActionReview || d.Review != nil || d.FixSHA != "" || d.Provider != "" || d.Model != "":
		return unsupported("a landed legacy fix only authorizes its next local review")
	case b.LandedFix != nil:
		landed := b.LandedFix
		if rec.Phase == store.ReviewPhaseReview && d.Round == rec.Round && d.HeadSHA == rec.HeadSHA &&
			d.HeadSHA == landed.FixSHA && matchesLegacyHandoff(b, d.Handoff, d.Round-1, landed.ReviewedSHA, rec.MaxRounds) {
			return nil
		}
	case rec.Phase == store.ReviewPhasePush:
		if d.Round == rec.Round+1 && d.HeadSHA == rec.FixSHA &&
			matchesLegacyHandoff(b, d.Handoff, rec.Round, rec.HeadSHA, rec.MaxRounds) {
			return nil
		}
	}
	return unsupported("the review needs the exact landed legacy fix and original bound handoff")
}

func matchesBoundHandoff(b *store.ReviewResumeHandoff, p *HandoffProof, round int, head string) bool {
	return b != nil && p != nil && p.Source == HandoffFromRecord && p.Label == automationStoppedLabel && p.Legacy == nil &&
		p.Round == round && p.HeadSHA == head && p.EscalationCommentID == b.EscalationCommentID &&
		p.LabelEventID != "" && p.LabelEventID == b.LabelEventID
}

func (c *ResumeRecordCheckpoint) load(ctx context.Context) (store.ReviewRecord, error) {
	rec, err := c.records.Load(c.pr)
	if err != nil {
		return store.ReviewRecord{}, fmt.Errorf("read the review record: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return store.ReviewRecord{}, err
	}
	if err := c.checkRecord(rec); err != nil {
		return store.ReviewRecord{}, err
	}
	c.current = rec
	return rec, nil
}

func (c *ResumeRecordCheckpoint) checkRecord(rec store.ReviewRecord) error {
	got, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("encode the review record: %w", err)
	}
	if !bytes.Equal(got, c.stored) {
		return fmt.Errorf("%w: the stored record changed since it was authorized", ErrResumeRecordChanged)
	}
	return nil
}

func (c *ResumeRecordCheckpoint) save(ctx context.Context, next store.ReviewRecord) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	saved, err := c.records.Save(next)
	if err != nil {
		return fmt.Errorf("save the review record: %w", err)
	}
	if c.stored, err = json.Marshal(saved); err != nil {
		return fmt.Errorf("encode the saved review record: %w", err)
	}
	c.current = saved
	return nil
}

func (c *ResumeRecordCheckpoint) StepStarted(ctx context.Context, d ResumeDecision) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.start(ctx, d); err != nil {
		return err
	}
	if c.landed != nil {
		traceFrom(ctx).recordedRound(*c.landed, c.commentLinks)
	}
	traceFrom(ctx).recordedRound(c.current, c.commentLinks)
	return nil
}

func (c *ResumeRecordCheckpoint) start(ctx context.Context, d ResumeDecision) error {
	if c.state != checkpointNew {
		return errors.New("the checkpoint was already used")
	}
	c.state = checkpointFinished
	if err := ctx.Err(); err != nil {
		return err
	}
	if !sameResumeStep(c.decision, d) {
		return fmt.Errorf("%w: the step is not the authorized one", ErrResumeRecordChanged)
	}
	if c.create != nil {
		if err := c.revalidate(ctx); err != nil {
			return err
		}
		if err := c.save(ctx, *c.create); err != nil {
			return err
		}
		c.state = checkpointStarted
		return nil
	}
	rec, err := c.load(ctx)
	if err != nil {
		return err
	}
	switch {
	case d.Round != rec.Round:
		if err := c.revalidate(ctx); err != nil {
			return err
		}
		c.landed = withLandedFix(rec)
		b := rec.ResumeHandoff
		var reviewDigest string
		if len(d.repairEffects) > 0 || b != nil && b.LegacyFix == nil {
			m := ReviewMarker{Repo: rec.Repository, PR: rec.PR, HeadSHA: rec.HeadSHA, Round: rec.Round, Kind: ReviewMarkerReview}
			body, err := recordedReviewBody(rec, m)
			if err != nil {
				return ErrResumeRecordVerdict
			}
			reviewDigest = reviewBodyDigest(body)
		}
		rec.PreviousRepairedFix = nil
		rec.ResumeFixes = slices.Clone(d.resumeFixes)
		if len(d.repairEffects) > 0 {
			rec.PreviousRepairedFix = &store.ReviewPreviousRepairedFix{
				ReviewedSHA: rec.HeadSHA, FixSHA: rec.FixSHA,
				ReviewBodySHA256: reviewDigest, Effects: d.repairEffects,
			}
		}
		if b != nil {
			landed := &store.ReviewResumeLandedFix{ReviewedSHA: rec.HeadSHA, FixSHA: rec.FixSHA}
			if b.LegacyFix != nil {
				landed.Preserved = rec.PreservedFixRef != "" && rec.Effects[0].State == store.ReviewEffectConfirmed
			} else {
				landed.ReviewCommentID = rec.Effects[0].CommentID
				if len(d.repairEffects) > 0 {
					landed.ReviewCommentID = d.repairEffects[len(d.repairEffects)-2].CommentID
				}
				landed.ReviewBodySHA256 = reviewDigest
				landed.EscalationReason = rec.Escalation.Reason
				if len(d.repairEffects) == 0 && rec.PreservedFixRef != "" {
					landed.Preserved = true
					landed.AuthorLogin, landed.AuthorType = c.viewer.Login, c.viewer.Type
				}
			}
			b.LandedFix = landed
		}
		rec.HeadSHA, rec.Round, rec.Phase = d.HeadSHA, d.Round, store.ReviewPhaseReview
		rec.Verdict, rec.FixSHA, rec.PreservedFixRef, rec.FixChecks, rec.Effects = nil, "", "", nil, nil
		rec.Escalation = nil
	case d.Action == ResumeActionReview && rec.HeadSHA != d.HeadSHA && hasRecordedPush(rec):
		if err := c.revalidate(ctx); err != nil {
			return err
		}
		rec, err = repairedReviewIntent(rec, d.HeadSHA)
		if err != nil {
			return err
		}
	case d.Handoff != nil && rec.ResumeHandoff == nil && (d.Action == ResumeActionFix || hasRecordedRepair(rec)):
		if err := c.revalidate(ctx); err != nil {
			return err
		}
		if d.Action == ResumeActionFix {
			rec.Phase = store.ReviewPhaseFix
		}
		rec.ResumeHandoff = &store.ReviewResumeHandoff{
			EscalationCommentID: d.Handoff.EscalationCommentID,
			LabelEventID:        d.Handoff.LabelEventID,
		}
	case d.Action == ResumeActionFix && rec.Phase == store.ReviewPhaseVerdict:
		if len(d.repairEffects) > 0 {
			if err := c.revalidate(ctx); err != nil {
				return err
			}
			rec.Effects = d.repairEffects
		} else if len(rec.Effects) == 0 || len(rec.Effects) == 1 && rec.Effects[0].State == store.ReviewEffectPending {
			if err := c.revalidate(ctx); err != nil {
				return err
			}
			key, err := (ReviewMarker{Repo: rec.Repository, PR: rec.PR, HeadSHA: rec.HeadSHA, Round: rec.Round, Kind: ReviewMarkerReview}).Key()
			if err != nil {
				return err
			}
			rec.Effects = []store.ReviewEffect{{
				Key: key, Kind: store.ReviewEffectComment, State: store.ReviewEffectConfirmed,
				Round: rec.Round, HeadSHA: rec.HeadSHA, CommentID: d.reviewCommentID,
			}}
		}
		rec.Phase = store.ReviewPhaseFix
	default:
		c.state = checkpointStarted
		return nil
	}
	if err := c.save(ctx, rec); err != nil {
		return err
	}
	c.state = checkpointStarted
	return nil
}

func withLandedFix(rec store.ReviewRecord) *store.ReviewRecord {
	rec.Effects = slices.Clone(rec.Effects)
	for i := range rec.Effects {
		if rec.Effects[i].Key == pushKey(rec.HeadSHA, rec.FixSHA) {
			rec.Effects[i].State = store.ReviewEffectConfirmed
		}
	}
	return &rec
}

func (c *ResumeRecordCheckpoint) verifyFixIntent(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state != checkpointStarted || c.decision.Action != ResumeActionFix {
		return ErrResumeRecordChanged
	}
	if err := c.revalidate(ctx); err != nil {
		return err
	}
	rec, err := c.load(ctx)
	if err != nil {
		return err
	}
	if rec.Phase != store.ReviewPhaseFix {
		return ErrResumeRecordChanged
	}
	return nil
}

func (c *ResumeRecordCheckpoint) StepDone(ctx context.Context, d ResumeDecision, r ResumeStepResult) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.finish(ctx, d, r); err != nil {
		return err
	}
	traceFrom(ctx).recordedRound(c.current, c.commentLinks)
	return nil
}

func (c *ResumeRecordCheckpoint) finish(ctx context.Context, d ResumeDecision, r ResumeStepResult) error {
	if c.state != checkpointStarted {
		return errors.New("the checkpoint was not started or is finished")
	}
	c.state = checkpointFinished
	if err := ctx.Err(); err != nil {
		return err
	}
	if !sameResumeStep(c.decision, d) || r.Outcome != ResumeStepDone || r.Action != d.Action || r.Round != d.Round ||
		!strings.EqualFold(r.HeadSHA, d.HeadSHA) || r.Retained != nil {
		return fmt.Errorf("%w: the result is not a finished authorized step", ErrResumeRecordChanged)
	}
	fix := strings.ToLower(r.FixSHA)
	var verdict *store.ReviewVerdict
	switch d.Action {
	case ResumeActionReview:
		if r.Review == nil || r.FixSHA != "" || r.Review.Verdict != runner.VerdictApprove && r.Review.Verdict != runner.VerdictRequestChanges {
			return fmt.Errorf("%w: the result holds no valid verdict", ErrResumeRecordChanged)
		}
		var err error
		if verdict, err = c.publishableVerdict(d, r); err != nil {
			return err
		}
	default:
		if r.Review != nil || !git.IsCommitID(fix) || fix != r.FixSHA || strings.EqualFold(fix, d.HeadSHA) || r.PreservedRef != preservedRefPrefix+"resume-fix-"+fix {
			return fmt.Errorf("%w: the result holds no verified fix commit under its exact ref", ErrResumeRecordChanged)
		}
		if (r.CheckedSHA != "" || len(r.Checks) > 0) && (r.CheckedSHA != fix || len(r.Checks) == 0) {
			return fmt.Errorf("%w: the check result does not name the fix commit", ErrResumeRecordChanged)
		}
	}
	if err := c.revalidate(ctx); err != nil {
		return err
	}
	rec, err := c.load(ctx)
	if err != nil {
		return err
	}
	if d.Action == ResumeActionFix {
		rec.Phase, rec.FixSHA = store.ReviewPhasePush, fix
		rec.PreservedFixRef = r.PreservedRef
		rec.FixChecks = storedFixChecks(fix, r.Checks)
		rec.Effects = append(rec.Effects, store.ReviewEffect{
			Key: pushKey(rec.HeadSHA, fix), Kind: store.ReviewEffectPush, State: store.ReviewEffectAbsent, Round: rec.Round, HeadSHA: rec.HeadSHA, Target: fix,
		})
		return c.save(ctx, rec)
	}
	unstarted := rec.UnstartedReview
	rec.Phase, rec.Verdict, rec.UnstartedReview = store.ReviewPhaseVerdict, verdict, false
	b := rec.ResumeHandoff
	suggestionHandoff := suggestionOnlyRequest(r.Review)
	legacyPreserved := b != nil && b.LegacyFix != nil && b.LandedFix != nil && b.LandedFix.Preserved
	heldReview := (legacyPreserved || rec.RecordedPreservedHandoff()) &&
		(verdict.Verdict == store.ReviewVerdictApprove || suggestionHandoff)
	switch {
	case unboundReviewerStop(rec, d.Handoff):
		if rec, err = bindReviewerStop(rec, d.Handoff); err != nil {
			return err
		}
	case unstarted || len(rec.ResumeFixes) != 0 || heldReview:
		effect, err := absentReviewEffect(rec)
		if err != nil {
			return err
		}
		rec.Effects = []store.ReviewEffect{effect}
	}
	return c.save(ctx, rec)
}

func (c *ResumeRecordCheckpoint) revalidate(ctx context.Context) error {
	fresh, err := c.authorize(ctx)
	if err != nil {
		return fmt.Errorf("revalidate the step: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !sameResumeStep(c.decision, fresh) {
		return fmt.Errorf("%w: the fresh decision differs from the authorized step", ErrResumeRecordChanged)
	}
	return nil
}

func (c *ResumeRecordCheckpoint) publishableVerdict(d ResumeDecision, r ResumeStepResult) (*store.ReviewVerdict, error) {
	v := storedResumeVerdict(r.Review, r.Provider, r.Model)
	m := ReviewMarker{Repo: c.records.Repository(), PR: c.pr, HeadSHA: strings.ToLower(d.HeadSHA), Round: d.Round, Kind: ReviewMarkerReview}
	res := reviewResult(v)
	if _, err := MarkReviewBody(formatReviewComment(d.Round, d.RecordedMax, v.Provider, v.Model, m.HeadSHA, v.Verdict, res.Summary, res.Comments), m); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrResumeRecordVerdict, err)
	}
	return v, nil
}

func storedResumeVerdict(r *runner.ReviewResult, provider, model string) *store.ReviewVerdict {
	v := &store.ReviewVerdict{BaseSHA: r.BaseSHA, BasePinned: r.PinnedBase() != "" && provider != runner.ProviderAntigravity, Verdict: r.Verdict, Provider: provider, Model: model, Summary: r.Summary}
	for _, f := range r.Comments {
		v.Findings = append(v.Findings, store.ReviewFinding{File: f.File, Line: f.Line, Severity: f.Severity, Comment: f.Comment})
	}
	return v
}
