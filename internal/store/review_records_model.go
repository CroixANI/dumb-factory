package store

import (
	"errors"
	"slices"
	"time"
)

const (
	ReviewRecordsDirName      = "review-records"
	ReviewRecordSchemaVersion = 1

	MaxReviewRecordBytes  = 1 << 20
	MaxReviewRecords      = 256
	MaxReviewPR           = 1<<31 - 1
	MaxReviewRounds       = 20
	MaxReviewFindings     = 100
	MaxReviewEffects      = 32
	MaxReviewSummaryBytes = 8 << 10
	MaxReviewFindingBytes = 4 << 10
	MaxReviewFileBytes    = 512
	MaxReviewKeyBytes     = 200
	MaxReviewReasonBytes  = 256

	maxReviewBranchBytes   = 255
	maxReviewSeverityBytes = 32
	maxReviewTokenBytes    = 128
	reviewRecordPrefix     = "pr-"
	reviewRecordSuffix     = ".json"
)

var (
	ErrReviewRecordMissing  = errors.New("review record not found")
	ErrReviewRecordCorrupt  = errors.New("review record is corrupt")
	ErrReviewRecordVersion  = errors.New("review record has an unsupported schema version")
	ErrReviewRecordIdentity = errors.New("review record belongs to another repository or pull request")
	ErrReviewRecordUnsafe   = errors.New("review record path is not a plain private file")
	ErrReviewRecordTooLarge = errors.New("review record exceeds the size limit")
	ErrReviewRecordInvalid  = errors.New("invalid review record")
	ErrReviewRecordStale    = errors.New("review record changed since it was read")
	ErrReviewRecordLimit    = errors.New("too many review records")
)

type ReviewPhase string

const (
	ReviewPhaseReview   ReviewPhase = "review"
	ReviewPhaseVerdict  ReviewPhase = "verdict"
	ReviewPhaseFix      ReviewPhase = "fix"
	ReviewPhasePush     ReviewPhase = "push"
	ReviewPhaseApproved ReviewPhase = "approved"
)

const (
	ReviewVerdictApprove        = "approve"
	ReviewVerdictRequestChanges = "request_changes"
)

type ReviewEffectKind string

const (
	ReviewEffectComment ReviewEffectKind = "comment"
	ReviewEffectPush    ReviewEffectKind = "push"
	ReviewEffectLabel   ReviewEffectKind = "label"
	ReviewEffectReady   ReviewEffectKind = "ready"
)

type ReviewEffectState string

const (
	ReviewEffectPending   ReviewEffectState = "pending"
	ReviewEffectConfirmed ReviewEffectState = "confirmed"
	ReviewEffectAbsent    ReviewEffectState = "absent"
)

type ReviewOutcome string

const (
	ReviewOutcomeReady  ReviewOutcome = "ready"
	ReviewOutcomeMerged ReviewOutcome = "merged"
	ReviewOutcomeClosed ReviewOutcome = "closed"
)

type ReviewCoverage string

const (
	ReviewCoverageNone      ReviewCoverage = ""
	ReviewCoverageIntentsV1 ReviewCoverage = "intents-v1"
	ReviewCoverageLapsed    ReviewCoverage = "lapsed"
)

type ReviewEscalationKind string

const (
	ReviewEscalationTechnical ReviewEscalationKind = "technical"
	ReviewEscalationHandoff   ReviewEscalationKind = "handoff"
)

type ReviewEscalation struct {
	Kind   ReviewEscalationKind `json:"kind"`
	Reason string               `json:"reason"`
}

type ReviewResumeHandoff struct {
	EscalationCommentID string                 `json:"escalation_comment_id"`
	LabelEventID        string                 `json:"label_event_id"`
	LandedFix           *ReviewResumeLandedFix `json:"landed_fix,omitempty"`
	LegacyFix           *ReviewResumeLegacyFix `json:"legacy_fix,omitempty"`
}

type ReviewResumeLegacyFix struct {
	Label                string `json:"label"`
	ReviewCommentID      string `json:"review_comment_id"`
	ReviewBodySHA256     string `json:"review_body_sha256"`
	EscalationBodySHA256 string `json:"escalation_body_sha256"`
}

type ReviewResumeLandedFix struct {
	ReviewedSHA      string `json:"reviewed_sha"`
	FixSHA           string `json:"fix_sha"`
	ReviewCommentID  string `json:"review_comment_id,omitempty"`
	ReviewBodySHA256 string `json:"review_body_sha256,omitempty"`
	EscalationReason string `json:"escalation_reason,omitempty"`
	Preserved        bool   `json:"preserved,omitempty"`
	AuthorLogin      string `json:"author_login,omitempty"`
	AuthorType       string `json:"author_type,omitempty"`
}

type ReviewPreviousRepairedFix struct {
	ReviewedSHA      string         `json:"reviewed_sha"`
	FixSHA           string         `json:"fix_sha"`
	ReviewBodySHA256 string         `json:"review_body_sha256"`
	Effects          []ReviewEffect `json:"effects"`
}

type ReviewResumeFix struct {
	Review           ReviewEffect `json:"review"`
	Push             ReviewEffect `json:"push"`
	ReviewBodySHA256 string       `json:"review_body_sha256"`
	AuthorLogin      string       `json:"author_login"`
	AuthorType       string       `json:"author_type"`
}

type ReviewFixChecks struct {
	SHA    string        `json:"sha"`
	Checks []ReviewCheck `json:"checks"`
}

type ReviewCheck struct {
	Name string   `json:"name"`
	Run  []string `json:"run"`
}

func (c *ReviewFixChecks) clone() *ReviewFixChecks {
	if c == nil {
		return nil
	}
	out := &ReviewFixChecks{SHA: c.SHA, Checks: make([]ReviewCheck, len(c.Checks))}
	for i, check := range c.Checks {
		out.Checks[i] = ReviewCheck{Name: check.Name, Run: slices.Clone(check.Run)}
	}
	return out
}

type ReviewFinding struct {
	File     string `json:"file,omitempty"`
	Line     int    `json:"line"`
	Severity string `json:"severity,omitempty"`
	Comment  string `json:"comment"`
}

type ReviewVerdict struct {
	BaseSHA    string          `json:"base_sha,omitempty"`
	BasePinned bool            `json:"base_pinned,omitempty"`
	Verdict    string          `json:"verdict"`
	Provider   string          `json:"provider,omitempty"`
	Model      string          `json:"model,omitempty"`
	Summary    string          `json:"summary,omitempty"`
	Findings   []ReviewFinding `json:"findings,omitempty"`
}

type ReviewEffect struct {
	Key       string            `json:"key"`
	Kind      ReviewEffectKind  `json:"kind"`
	State     ReviewEffectState `json:"state"`
	Round     int               `json:"round"`
	HeadSHA   string            `json:"head_sha"`
	Target    string            `json:"target,omitempty"`
	CommentID string            `json:"comment_id,omitempty"`
}

type ReviewRecord struct {
	SchemaVersion       int                        `json:"schema_version"`
	Revision            uint64                     `json:"revision"`
	Repository          string                     `json:"repository"`
	Issue               int                        `json:"issue"`
	PR                  int                        `json:"pr"`
	Branch              string                     `json:"branch"`
	HeadSHA             string                     `json:"head_sha"`
	Round               int                        `json:"round"`
	MaxRounds           int                        `json:"max_rounds"`
	Phase               ReviewPhase                `json:"phase"`
	Verdict             *ReviewVerdict             `json:"verdict,omitempty"`
	FixSHA              string                     `json:"fix_sha,omitempty"`
	PreservedFixRef     string                     `json:"preserved_fix_ref,omitempty"`
	FixChecks           *ReviewFixChecks           `json:"fix_checks,omitempty"`
	Effects             []ReviewEffect             `json:"effects,omitempty"`
	Escalation          *ReviewEscalation          `json:"escalation,omitempty"`
	SuggestionHandoff   *ReviewSuggestionHandoff   `json:"suggestion_handoff,omitempty"`
	ResumeHandoff       *ReviewResumeHandoff       `json:"resume_handoff,omitempty"`
	LegacyPromotion     *ReviewLegacyPromotion     `json:"legacy_promotion,omitempty"`
	PreviousRepairedFix *ReviewPreviousRepairedFix `json:"previous_repaired_fix,omitempty"`
	ResumeFixes         []ReviewResumeFix          `json:"resume_fixes,omitempty"`
	ResumedApproval     bool                       `json:"resumed_approval,omitempty"`
	UnheldReadyAt       *time.Time                 `json:"unheld_ready_at,omitempty"`
	UnstartedReview     bool                       `json:"unstarted_review,omitempty"`
	Coverage            ReviewCoverage             `json:"coverage,omitempty"`
	Interim             bool                       `json:"interim,omitempty"`
	UpdatedAt           time.Time                  `json:"updated_at"`
}

func (r ReviewRecord) ReconciliationCandidate() bool { return r.Coverage == ReviewCoverageIntentsV1 }

func resumeFixEffect(rec ReviewRecord, state ReviewEffectState) ReviewEffect {
	return ReviewEffect{Key: "push:" + rec.HeadSHA + ":" + rec.FixSHA, Kind: ReviewEffectPush,
		State: state, Round: rec.Round, HeadSHA: rec.HeadSHA, Target: rec.FixSHA}
}

func cloneReviewRecord(rec ReviewRecord) ReviewRecord {
	if rec.Verdict != nil {
		v := *rec.Verdict
		v.Findings = append([]ReviewFinding(nil), v.Findings...)
		rec.Verdict = &v
	}
	rec.Effects = append([]ReviewEffect(nil), rec.Effects...)
	rec.FixChecks = rec.FixChecks.clone()
	rec.ResumeFixes = append([]ReviewResumeFix(nil), rec.ResumeFixes...)
	if rec.PreviousRepairedFix != nil {
		p := *rec.PreviousRepairedFix
		p.Effects = slices.Clone(p.Effects)
		rec.PreviousRepairedFix = &p
	}
	if rec.Escalation != nil {
		e := *rec.Escalation
		rec.Escalation = &e
	}
	if rec.SuggestionHandoff != nil {
		h := *rec.SuggestionHandoff
		rec.SuggestionHandoff = &h
	}
	if rec.ResumeHandoff != nil {
		b := *rec.ResumeHandoff
		if b.LegacyFix != nil {
			fix := *b.LegacyFix
			b.LegacyFix = &fix
		}
		if b.LandedFix != nil {
			fix := *b.LandedFix
			b.LandedFix = &fix
		}
		rec.ResumeHandoff = &b
	}
	if rec.LegacyPromotion != nil {
		p := *rec.LegacyPromotion
		if p.ReadyAt != nil {
			at := *p.ReadyAt
			p.ReadyAt = &at
		}
		rec.LegacyPromotion = &p
	}
	if rec.UnheldReadyAt != nil {
		at := *rec.UnheldReadyAt
		rec.UnheldReadyAt = &at
	}
	return rec
}
