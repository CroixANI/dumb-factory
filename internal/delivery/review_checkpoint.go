package delivery

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"time"

	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
)

type reviewCheckpoint struct {
	records        *store.ReviewRecords
	logger         *slog.Logger
	issue          int
	pr             int
	branch         string
	reads          commentReads
	confirmTimeout time.Duration

	rec        store.ReviewRecord
	fixes      []store.ReviewResumeFix
	ready      *pendingWrite
	escalating *store.ReviewEscalation
	disabled   bool
	held       bool
	superseded bool
	warned     bool
	changed    bool

	observe      func(store.ReviewRound)
	started      map[reviewedHead]bool
	commentLinks map[string]string
}

func newReviewCheckpoint(records *store.ReviewRecords, issue int, prURL, branch string, logger *slog.Logger) *reviewCheckpoint {
	if records == nil {
		return nil
	}
	if logger == nil {
		logger = slog.Default()
	}
	repo, pr, err := github.ParsePRURL(prURL)
	if err != nil {
		logger.Warn("review checkpointing disabled for this run: the pull request number is unknown")
		return nil
	}
	if !strings.EqualFold(repo, records.Repository()) {
		logger.Warn("review checkpointing disabled for this run: the pull request belongs to another repository than the records")
		return nil
	}
	return &reviewCheckpoint{records: records, logger: logger, issue: issue, pr: pr, branch: branch}
}

func (c *reviewCheckpoint) roundStarted(round, maxRounds int, head string) {
	if c == nil || c.disabled {
		return
	}
	c.superseded = false
	c.markStarted(round, head)
	c.save(store.ReviewRecord{
		HeadSHA:   strings.ToLower(head),
		Round:     round,
		MaxRounds: maxRounds,
		Phase:     store.ReviewPhaseReview,
		Effects:   c.carried(round),
	})
}

func (c *reviewCheckpoint) observeHead(head string) {
	if c != nil && c.rec.Revision > 0 && head != "" && !strings.EqualFold(head, c.rec.HeadSHA) {
		c.superseded = true
	}
}

func (c *reviewCheckpoint) verdictReached(round, maxRounds int, head, provider, model string, res *runner.ReviewResult) {
	if c == nil || c.disabled || res == nil {
		return
	}
	v := storedResumeVerdict(res, provider, model)
	c.save(store.ReviewRecord{
		HeadSHA:   strings.ToLower(head),
		Round:     round,
		MaxRounds: maxRounds,
		Phase:     store.ReviewPhaseVerdict,
		Verdict:   v,
		Effects:   c.carried(round),
	})
}

func (c *reviewCheckpoint) fixStarted(round int, head string) {
	if c == nil || c.disabled {
		return
	}
	v := c.rec.Verdict
	if c.superseded || c.rec.Revision == 0 || c.rec.Round != round || c.rec.Phase != store.ReviewPhaseVerdict || !strings.EqualFold(c.rec.HeadSHA, head) ||
		v == nil || v.Verdict != store.ReviewVerdictRequestChanges {
		c.stop(unrecordedFix, reasonFixContext)
		return
	}
	rec := c.rec
	rec.Phase = store.ReviewPhaseFix
	rec.Effects = c.carried(round)
	c.save(rec)
}

func (c *reviewCheckpoint) recordsFix() bool {
	return c != nil && !c.disabled && !c.superseded && c.rec.Revision > 0 && c.rec.Phase == store.ReviewPhaseFix
}

var errFixCommentUnread = errors.New("could not read the review comment that authorizes the coder fix")

func (c *reviewCheckpoint) canVerifyFix(round int, head string) bool {
	return c.recordsFix() && c.reads.usable() && c.rec.Round == round && c.rec.HeadSHA == head
}

func confirmedComment(e store.ReviewEffect) bool {
	return e.Kind == store.ReviewEffectComment && e.State == store.ReviewEffectConfirmed && e.CommentID != ""
}

func (c *reviewCheckpoint) authorizesFix(round int, head string) bool {
	return c.canVerifyFix(round, head) && slices.ContainsFunc(c.rec.Effects, func(e store.ReviewEffect) bool {
		return confirmedComment(e) && e.Round == round && e.HeadSHA == head
	})
}

func (c *reviewCheckpoint) verifyFixComment(ctx context.Context, round int, head, visible string) error {
	if !c.canVerifyFix(round, head) {
		return errors.New("missing verified review fix checkpoint")
	}
	rec, err := c.records.Load(c.pr)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(rec, c.rec) || !rec.ReconciliationCandidate() || rec.Escalation != nil || c.unsettled() {
		return errors.New("review fix checkpoint changed or has unsettled effects")
	}
	marker := ReviewMarker{Repo: c.rec.Repository, PR: c.pr, HeadSHA: head, Round: round, Kind: ReviewMarkerReview}
	body, err := MarkReviewBody(visible, marker)
	if err != nil {
		return err
	}
	key, err := marker.Key()
	if err != nil {
		return err
	}
	for _, e := range c.rec.Effects {
		if e.Key == key && confirmedComment(e) {
			readCtx, cancel := context.WithTimeout(ctx, hostcmd.DefaultTimeout)
			defer cancel()
			id, reason := c.findComment(readCtx, &pendingComment{marker: marker, key: key, body: body}, head)
			if reason == "" && id == e.CommentID {
				return nil
			}
			if reason == reasonReadFailed {
				return errFixCommentUnread
			}
			break
		}
	}
	return errors.New("review comment no longer authorizes a coder fix")
}

type pendingPush struct {
	key string
	fix string
}

func pushKey(head, fix string) string { return "push:" + head + ":" + fix }

func (c *reviewCheckpoint) pushIntent(ctx context.Context, local string, readErr error) (string, *pendingPush) {
	if !c.recordsFix() {
		return "", nil
	}
	if ctx.Err() != nil {
		c.disabled = true
		return "", nil
	}
	local = strings.ToLower(local)
	switch {
	case readErr != nil || !git.IsCommitID(local):
		c.stop(unconfirmedPush, reasonLocalHead)
		return "", nil
	case local == c.rec.HeadSHA:
		c.stop(unconfirmedPush, reasonNoFixCommit)
		return "", nil
	}
	key := pushKey(c.rec.HeadSHA, local)
	rec := c.rec
	rec.Phase = store.ReviewPhasePush
	rec.FixSHA = local
	rec.Effects = append(c.carried(c.rec.Round), store.ReviewEffect{
		Key: key, Kind: store.ReviewEffectPush, State: store.ReviewEffectPending, Round: c.rec.Round, HeadSHA: c.rec.HeadSHA, Target: local,
	})
	if c.save(rec); c.disabled {
		return local, nil
	}
	return local, &pendingPush{key: key, fix: local}
}

func (c *reviewCheckpoint) pushed(ctx context.Context, p *pendingPush, head string, pushErr error) {
	if c == nil || p == nil || c.disabled {
		return
	}
	switch {
	case pushErr != nil && ctx.Err() != nil:
		c.disabled = true
	case pushErr != nil:
		c.stop(unconfirmedPush, reasonPushFailed)
	case !strings.EqualFold(head, p.fix):
		c.stop(unconfirmedPush, reasonPushResult)
	default:
		c.confirm(p.key)
		if !c.disabled && len(c.fixes) == c.rec.Round && len(c.rec.Effects) == 2 && c.fixes[c.rec.Round-1].Review == c.rec.Effects[0] {
			c.fixes[c.rec.Round-1].Push = c.rec.Effects[1]
		}
	}
}

func (c *reviewCheckpoint) prepareNextReview() bool {
	if c == nil || c.disabled || c.superseded || len(c.fixes) != c.rec.Round {
		return false
	}
	saved, err := c.records.SaveDrainedReview(c.rec, c.fixes)
	if err != nil {
		c.warn("could not save the next review after shutdown", err)
		return false
	}
	c.rec = saved
	return true
}

func (c *reviewCheckpoint) confirm(key string) {
	rec := c.rec
	rec.Effects = append([]store.ReviewEffect(nil), c.rec.Effects...)
	for i := range rec.Effects {
		if rec.Effects[i].Key == key {
			rec.Effects[i].State = store.ReviewEffectConfirmed
		}
	}
	c.save(rec)
}

func repairKey(previous, head string) string { return "repair:" + previous + ":" + head }

func (c *reviewCheckpoint) repairHook(round, maxRounds int) repairPushHook {
	if c == nil {
		return nil
	}
	return func(ctx context.Context, previous, head string) func(context.Context, string, error) {
		p := c.repairIntent(ctx, round, maxRounds, previous, head)
		if p == nil {
			return nil
		}
		return func(ctx context.Context, pushed string, err error) {
			c.pushed(ctx, p, pushed, err)
			c.superseded = true
		}
	}
}

func (c *reviewCheckpoint) repairIntent(ctx context.Context, round, maxRounds int, previous, head string) *pendingPush {
	if c.disabled {
		return nil
	}
	if ctx.Err() != nil {
		c.disabled = true
		return nil
	}
	previous, head = strings.ToLower(previous), strings.ToLower(head)
	if !git.IsCommitID(previous) || !git.IsCommitID(head) || previous == head {
		c.stop(unrecordedRepair, reasonRepairHeads)
		return nil
	}
	rec := c.rec
	if rec.Revision == 0 {
		rec = store.ReviewRecord{HeadSHA: previous, Round: round, MaxRounds: maxRounds, Phase: store.ReviewPhaseReview}
	} else if previous != c.tip() {
		c.stop(unrecordedRepair, reasonRepairChain)
		return nil
	}
	rec.Effects = append(c.carried(rec.Round), store.ReviewEffect{
		Key: repairKey(previous, head), Kind: store.ReviewEffectPush, State: store.ReviewEffectPending, Round: rec.Round, HeadSHA: previous, Target: head,
	})
	if c.save(rec); c.disabled {
		return nil
	}
	return &pendingPush{key: repairKey(previous, head), fix: head}
}

type pendingWrite struct{ key string }

func readyKey(head string) string { return "ready:" + head }

func labelKey(head, label string) string { return "label:" + head + ":" + label }

func (c *reviewCheckpoint) unsettled() bool {
	for _, e := range c.rec.Effects {
		if e.State == store.ReviewEffectPending {
			return true
		}
	}
	return false
}

func (c *reviewCheckpoint) approvalIntent(round int, head string) {
	if c == nil || c.disabled {
		return
	}
	v := c.rec.Verdict
	switch {
	case c.superseded || c.rec.Revision == 0 || c.rec.Round != round || c.rec.Phase != store.ReviewPhaseVerdict || !strings.EqualFold(c.rec.HeadSHA, head) ||
		v == nil || v.Verdict != store.ReviewVerdictApprove:
		c.stop(unrecordedApproval, reasonApprovalContext)
		return
	case c.unsettled():
		c.stop(unsettledWrite, reasonUnsettled)
		return
	}
	key := readyKey(c.rec.HeadSHA)
	rec := c.rec
	rec.Phase = store.ReviewPhaseApproved
	rec.Effects = append(c.carried(round), store.ReviewEffect{
		Key: key, Kind: store.ReviewEffectReady, State: store.ReviewEffectPending, Round: round, HeadSHA: c.rec.HeadSHA,
	})
	if c.save(rec); !c.disabled {
		c.ready = &pendingWrite{key: key}
	}
}

func (c *reviewCheckpoint) readyConfirmed() {
	if c == nil || c.ready == nil {
		return
	}
	p := c.ready
	c.ready = nil
	if !c.disabled {
		c.confirm(p.key)
	}
}

func (c *reviewCheckpoint) readyUnproven(ctx context.Context) {
	if c == nil || c.ready == nil || c.disabled {
		return
	}
	if ctx.Err() != nil {
		c.disabled = true
		return
	}
	c.stop(unconfirmedReady, reasonReadyUnproven)
}

func (c *reviewCheckpoint) labelIntent(round int, label string) *pendingWrite {
	if c == nil || c.disabled || c.rec.Revision == 0 {
		return nil
	}
	if c.superseded || c.rec.Round != round {
		c.stop(unrecordedLabel, reasonLabelContext)
		return nil
	}
	key := labelKey(c.rec.HeadSHA, label)
	switch {
	case c.unsettled():
		c.stop(unsettledWrite, reasonUnsettled)
		return nil
	case c.hasEffect(key):
		c.stop(unconfirmedLabel, reasonLabelRepeated)
		return nil
	}
	rec := c.rec
	rec.Effects = append(c.carried(round), store.ReviewEffect{
		Key: key, Kind: store.ReviewEffectLabel, State: store.ReviewEffectPending, Round: round, HeadSHA: c.rec.HeadSHA, Target: label,
	})
	if c.save(rec); c.disabled {
		return nil
	}
	return &pendingWrite{key: key}
}

func (c *reviewCheckpoint) labelAttached(ctx context.Context, p *pendingWrite, err error) {
	if c == nil || p == nil || c.disabled {
		return
	}
	switch {
	case err != nil && ctx.Err() != nil:
		c.disabled = true
	case err != nil:
		c.stop(unconfirmedLabel, reasonLabelFailed)
	default:
		c.confirm(p.key)
	}
}

func (c *reviewCheckpoint) escalationIntent(round int, reason escalationReason) {
	if c == nil || c.disabled || c.superseded || c.rec.Revision == 0 || c.rec.Round != round || c.rec.Escalation != nil || c.unsettled() {
		return
	}
	esc := &store.ReviewEscalation{Kind: escalationKind(reason), Reason: string(reason)}
	if c.reads.usable() {
		c.escalating = esc
		return
	}
	rec := c.rec
	rec.Escalation = esc
	rec.Effects = c.carried(round)
	c.save(rec)
}

func escalationKind(reason escalationReason) store.ReviewEscalationKind {
	switch reason {
	case promptFailed, reviewerFailed, reviewerRejected, readyFailed, fixFailed, fixIncomplete, wrongFixBranch, pushFailed, headUnverified, publishedUnread, checksFailed, coderHandoffRefused,
		conflictCheckFailed, conflictMergeFailed, conflictRepairFailed, conflictDraftFailed, conflictPushFailed:
		return store.ReviewEscalationTechnical
	}
	return store.ReviewEscalationHandoff
}

func (c *reviewCheckpoint) hasEffect(key string) bool {
	for _, e := range c.rec.Effects {
		if e.Key == key {
			return true
		}
	}
	return false
}

func (c *reviewCheckpoint) tip() string {
	tip := c.rec.HeadSHA
	for _, e := range c.rec.Effects {
		if e.Kind == store.ReviewEffectPush && e.State == store.ReviewEffectConfirmed {
			tip = e.Target
		}
	}
	return tip
}

func (c *reviewCheckpoint) carried(round int) []store.ReviewEffect {
	if c.rec.Revision == 0 || c.rec.Round != round {
		return nil
	}
	return append([]store.ReviewEffect(nil), c.rec.Effects...)
}

func (c *reviewCheckpoint) finish(outcome reviewOutcome) {
	if c == nil || c.rec.Revision == 0 || c.changed {
		return
	}
	var terminal store.ReviewOutcome
	switch outcome {
	case reviewApproved:
		terminal = store.ReviewOutcomeReady
	case reviewMerged:
		terminal = store.ReviewOutcomeMerged
	case reviewClosed:
		terminal = store.ReviewOutcomeClosed
	default:
		return
	}
	cur, err := c.records.Load(c.pr)
	if errors.Is(err, store.ErrReviewRecordMissing) {
		return
	}
	if err != nil || cur.Revision != c.rec.Revision || !cur.Interim || cur.Issue != c.rec.Issue || cur.Branch != c.rec.Branch {
		c.warn("the review record is not the one this run saved, or cannot be read, and stays in place", err)
		return
	}
	if err := c.records.Retire(c.pr, terminal); err != nil {
		c.warn("the interim review record could not be retired and stays in place", err)
	}
}

type commentReads struct {
	evidence func(ctx context.Context, repo string, number int) (github.PREligibilityEvidence, error)
	history  func(ctx context.Context, repo string, number int, head string) (github.PRHistory, error)
}

func (r commentReads) usable() bool { return r.evidence != nil && r.history != nil }

func productionCommentReads() commentReads {
	c := github.NewClient(nil)
	return commentReads{evidence: c.FetchPREligibilityEvidence, history: c.FetchPRHistory}
}

const (
	reasonUnmarkable = "the comment cannot carry a marker"
	reasonRepeated   = "the record already names this comment"
	reasonPostFailed = "the comment write failed or its outcome is unknown"
	reasonReadFailed = "the comment could not be read back from GitHub"
	reasonTimedOut   = "reading the comment back from GitHub took too long"
	reasonAbsent     = "the comment is not visible in the verified history"
	reasonAmbiguous  = "the comment marker is duplicated, edited or not from the trusted account"
	reasonContext    = "the history does not describe this pull request, account and comment"

	unconfirmedComment = "review checkpointing disabled for this run; a comment stays unconfirmed in the record"
	heldComment        = "review checkpointing stopped by shutdown; the review comment stays pending in the record for a readback by resume"

	reasonFixContext  = "the record does not describe this review fix"
	reasonLocalHead   = "the local fix commit could not be verified"
	reasonNoFixCommit = "the checkout holds no commit beyond the reviewed head"
	reasonPushFailed  = "the push failed or its outcome is unknown"
	reasonPushResult  = "the push did not report the recorded commit"

	reasonRepairHeads = "the repair does not name a new verified commit over a verified head"
	reasonRepairChain = "the repair does not continue the head the record knows"

	reasonApprovalContext = "the record does not describe this approval"
	reasonReadyUnproven   = "marking the pull request ready failed or could not be proven"
	reasonLabelFailed     = "the label write failed or its outcome is unknown"
	reasonLabelRepeated   = "the record already names this label"
	reasonUnsettled       = "an earlier write of the record is not confirmed"
	reasonCommentContext  = "the record does not hold this round and head for the comment"
	reasonLabelContext    = "the record does not hold this round and head for the label"

	unrecordedApproval = "review checkpointing disabled for this run; the approval is not recorded"
	unconfirmedReady   = "review checkpointing disabled for this run; the Ready promotion stays unconfirmed in the record"
	unconfirmedLabel   = "review checkpointing disabled for this run; the label stays unconfirmed in the record"
	unsettledWrite     = "review checkpointing disabled for this run; an earlier write stays unconfirmed in the record"
	unrecordedComment  = "review checkpointing disabled for this run; a comment is posted without a record"
	unrecordedLabel    = "review checkpointing disabled for this run; the label is attached without a record"

	unrecordedFix    = "review checkpointing disabled for this run; the review fix is not recorded"
	unrecordedRepair = "review checkpointing disabled for this run; the conflict repair is not recorded"
	unconfirmedPush  = "review checkpointing disabled for this run; a push stays unconfirmed in the record"
)

type pendingComment struct {
	viewer github.PRActor
	marker ReviewMarker
	key    string
	body   string
}

func (c *reviewCheckpoint) commentIntent(kind ReviewMarkerKind, round int, visible string) (string, *pendingComment) {
	if c == nil || c.disabled || !c.reads.usable() || c.rec.Revision == 0 {
		return visible, nil
	}
	if c.superseded || c.rec.Round != round || (kind == ReviewMarkerReview && c.rec.Phase != store.ReviewPhaseVerdict) {
		c.stop(unrecordedComment, reasonCommentContext)
		return visible, nil
	}
	m := ReviewMarker{Repo: c.records.Repository(), PR: c.pr, HeadSHA: c.rec.HeadSHA, Round: round, Kind: kind}
	key, err := m.Key()
	if err != nil {
		c.stop(unconfirmedComment, reasonUnmarkable)
		return visible, nil
	}
	body, err := MarkReviewBody(visible, m)
	if err != nil {
		c.stop(unconfirmedComment, reasonUnmarkable)
		return visible, nil
	}
	switch {
	case c.hasEffect(key):
		c.stop(unconfirmedComment, reasonRepeated)
		return visible, nil
	case c.unsettled():
		c.stop(unsettledWrite, reasonUnsettled)
		return visible, nil
	}
	rec := c.rec
	if kind == ReviewMarkerEscalation && c.escalating != nil {
		rec.Escalation = c.escalating
	}
	c.escalating = nil
	rec.Effects = append(c.carried(round), store.ReviewEffect{
		Key: key, Kind: store.ReviewEffectComment, State: store.ReviewEffectPending, Round: round, HeadSHA: c.rec.HeadSHA,
	})
	if c.save(rec); c.disabled {
		return body, nil
	}
	return body, &pendingComment{marker: m, key: key, body: body}
}

func (c *reviewCheckpoint) commentPosted(ctx context.Context, p *pendingComment, postErr error) {
	if c == nil || p == nil {
		return
	}
	if ctx.Err() != nil {
		c.disabled = true
		return
	}
	if postErr != nil {
		c.unproven(ctx, p, reasonPostFailed)
		return
	}
	timeout := c.confirmTimeout
	if timeout <= 0 {
		timeout = hostcmd.DefaultTimeout
	}
	readCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	id, reason := c.findComment(readCtx, p, "")
	if reason != "" {
		switch {
		case ctx.Err() != nil:
			c.disabled = true
		case readCtx.Err() != nil:
			c.unproven(ctx, p, reasonTimedOut)
		default:
			c.unproven(ctx, p, reason)
		}
		return
	}
	rec := c.rec
	rec.Effects = append([]store.ReviewEffect(nil), c.rec.Effects...)
	for i := range rec.Effects {
		if rec.Effects[i].Key == p.key {
			rec.Effects[i].State = store.ReviewEffectConfirmed
			rec.Effects[i].CommentID = id
		}
	}
	c.save(rec)
	if !c.disabled && p.marker.Kind == ReviewMarkerReview && len(rec.Effects) == 1 &&
		rec.Verdict != nil && rec.Verdict.Verdict == store.ReviewVerdictRequestChanges && len(c.fixes) == rec.Round-1 {
		c.fixes = append(c.fixes, store.ReviewResumeFix{
			Review: rec.Effects[0], ReviewBodySHA256: reviewBodyDigest(p.body),
			AuthorLogin: p.viewer.Login, AuthorType: p.viewer.Type,
		})
	}
}

func (c *reviewCheckpoint) unproven(ctx context.Context, p *pendingComment, reason string) {
	if p.marker.Kind != ReviewMarkerReview || !shutdown.SchedulingStopped(ctx) {
		c.stop(unconfirmedComment, reason)
		return
	}
	c.disabled, c.held = true, true
	c.warnReason(heldComment, reason)
}

func (c *reviewCheckpoint) holdsComment() bool {
	return c != nil && c.held
}

func (c *reviewCheckpoint) commentNotSent(p *pendingComment) {
	if c == nil || p == nil || c.disabled {
		return
	}
	rec := c.rec
	rec.Effects = append([]store.ReviewEffect(nil), c.rec.Effects...)
	found := false
	for i := range rec.Effects {
		if e := &rec.Effects[i]; e.Key == p.key && e.Kind == store.ReviewEffectComment && e.State == store.ReviewEffectPending {
			e.State, found = store.ReviewEffectAbsent, true
		}
	}
	if !found {
		c.stop(unconfirmedComment, reasonCommentContext)
		return
	}
	c.save(rec)
	c.disabled = true
}

func (c *reviewCheckpoint) findComment(ctx context.Context, p *pendingComment, expectedHead string) (string, string) {
	repo := c.records.Repository()
	ev, err := c.reads.evidence(ctx, repo, c.pr)
	if err != nil {
		return "", reasonReadFailed
	}
	if !strings.EqualFold(ev.Repo, repo) || ev.Number != c.pr || (expectedHead != "" && ev.HeadSHA != expectedHead) {
		return "", reasonContext
	}
	h, err := c.reads.history(ctx, repo, c.pr, ev.HeadSHA)
	if err != nil {
		return "", reasonReadFailed
	}
	if expectedHead != "" && h.HeadSHA != expectedHead {
		return "", reasonContext
	}
	id, err := FindReviewMarker(h, ev.Viewer, p.marker, p.body)
	switch {
	case err == nil:
		for _, cm := range h.Comments {
			if cm.ID == id {
				p.viewer = ev.Viewer
				c.noteCommentLink(id, cm.URL)
			}
		}
		return id, ""
	case errors.Is(err, ErrReviewMarkerAbsent):
		return "", reasonAbsent
	case errors.Is(err, ErrReviewMarkerAmbiguous):
		return "", reasonAmbiguous
	}
	return "", reasonContext
}

func (c *reviewCheckpoint) stop(message, reason string) {
	c.disabled = true
	c.warnReason(message, reason)
	c.lapse()
}

func (c *reviewCheckpoint) lapse() {
	if c.rec.Revision == 0 || c.changed || c.rec.Coverage != store.ReviewCoverageIntentsV1 {
		return
	}
	rec := c.rec
	rec.Coverage = store.ReviewCoverageLapsed
	if saved, err := c.records.Save(rec); err == nil {
		c.rec = saved
	}
}

func (c *reviewCheckpoint) pendingReview(maxRounds int, head string) string {
	if c == nil {
		return "review records are unavailable"
	}
	rec := c.stamp(store.ReviewRecord{
		HeadSHA:   strings.ToLower(head),
		Round:     1,
		MaxRounds: maxRounds,
		Phase:     store.ReviewPhaseReview,
	})
	rec.Coverage, rec.UnstartedReview = store.ReviewCoverageIntentsV1, true
	saved, err := c.records.Save(rec)
	if err != nil {
		c.disabled = true
		return c.reason(err)
	}
	c.rec = saved
	return ""
}

func (c *reviewCheckpoint) stamp(rec store.ReviewRecord) store.ReviewRecord {
	rec.Repository = c.records.Repository()
	rec.Issue = c.issue
	rec.PR = c.pr
	rec.Branch = c.branch
	rec.Interim = true
	rec.Coverage = store.ReviewCoverageNone
	if c.reads.usable() {
		rec.Coverage = store.ReviewCoverageIntentsV1
	}
	rec.Revision = c.rec.Revision
	return rec
}

func (c *reviewCheckpoint) save(rec store.ReviewRecord) {
	rec = c.stamp(rec)
	saved, err := c.records.Save(rec)
	if err != nil {
		c.disabled = true
		c.changed = c.changed || (c.rec.Revision > 0 && errors.Is(err, store.ErrReviewRecordStale))
		c.warn("review checkpointing disabled for this run; the review continues without durable records", err)
		c.lapse()
		return
	}
	c.rec = saved
	c.project(saved)
}

func (c *reviewCheckpoint) warn(message string, err error) {
	c.warnReason(message, c.reason(err))
}

func (c *reviewCheckpoint) warnReason(message, reason string) {
	if c.warned {
		return
	}
	c.warned = true
	c.logger.Warn(message, "pr", c.pr, "reason", reason)
}

func (c *reviewCheckpoint) reason(err error) string {
	switch {
	case err == nil:
		return "the stored record differs from the one this run saved"
	case errors.Is(err, store.ErrReviewRecordStale) && c.rec.Revision == 0:
		return "an earlier review record of this pull request exists and was left untouched"
	case errors.Is(err, store.ErrReviewRecordStale):
		return "the review record changed outside this run"
	case errors.Is(err, store.ErrReviewRecordCorrupt):
		return "the existing review record is corrupt and was left untouched"
	case errors.Is(err, store.ErrReviewRecordVersion):
		return "the existing review record has an unsupported schema version and was left untouched"
	case errors.Is(err, store.ErrReviewRecordIdentity):
		return "the existing review record belongs to another repository or pull request"
	case errors.Is(err, store.ErrReviewRecordUnsafe):
		return "a review record path is not a plain private file"
	case errors.Is(err, store.ErrReviewRecordTooLarge):
		return "the review record exceeds the size limit"
	case errors.Is(err, store.ErrReviewRecordLimit):
		return "the repository has too many review records"
	case errors.Is(err, store.ErrRepoNotOwned):
		return "the repository ownership lock is no longer held"
	case errors.Is(err, store.ErrReviewRecordInvalid):
		return "the review does not fit the record rules or bounds"
	}
	return "the record could not be read, written or removed"
}
