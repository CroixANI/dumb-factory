package store

import (
	"errors"
	"strings"
	"unicode/utf8"

	"dumb-factory/internal/runner"
)

func validateReviewRecord(rec ReviewRecord, repo string) error {
	switch {
	case rec.SchemaVersion != ReviewRecordSchemaVersion:
		return errors.New("schema_version is unsupported")
	case rec.Repository != repo:
		return errors.New("repository does not match the owned repository")
	case rec.Issue < 1:
		return errors.New("issue must be positive")
	case checkReviewPR(rec.PR) != nil:
		return errors.New("pr is out of range")
	case rec.UpdatedAt.IsZero():
		return errors.New("updated_at is missing")
	case !validReviewBranch(rec.Branch):
		return errors.New("branch is empty, too long or has control characters")
	case !validReviewSHA(rec.HeadSHA):
		return errors.New("head_sha is not a full lowercase commit hash")
	case rec.MaxRounds < 1 || rec.MaxRounds > MaxReviewRounds:
		return errors.New("max_rounds is out of range")
	case rec.Round < 1 || rec.Round > rec.MaxRounds:
		return errors.New("round is outside 1..max_rounds")
	}
	if err := validateReviewPhase(rec); err != nil {
		return err
	}
	switch rec.Coverage {
	case ReviewCoverageNone, ReviewCoverageIntentsV1, ReviewCoverageLapsed:
	default:
		return errors.New("coverage is unknown")
	}
	if rec.Escalation != nil {
		if err := validateReviewEscalation(*rec.Escalation); err != nil {
			return err
		}
	}
	if rec.Interim {
		for _, e := range rec.Effects {
			switch {
			case e.Kind == ReviewEffectReady && rec.Phase != ReviewPhaseApproved:
				return errors.New("an interim Ready effect needs the approved phase")
			case e.Kind == ReviewEffectLabel && e.Target == "":
				return errors.New("an interim label effect needs its label")
			}
		}
	}
	if rec.Verdict != nil {
		if err := validateReviewVerdict(*rec.Verdict); err != nil {
			return err
		}
	}
	if err := validateReviewEffects(rec.Effects, rec.Round); err != nil {
		return err
	}
	if rec.PreservedFixRef != "" {
		if rec.Phase != ReviewPhasePush || rec.PreservedFixRef != "refs/dumb-factory/preserved/resume-fix-"+rec.FixSHA ||
			rec.HeadSHA == rec.FixSHA || rec.Round >= rec.MaxRounds || len(rec.Effects) == 0 {
			return errors.New("invalid preserved resume fix")
		}
		push := rec.Effects[len(rec.Effects)-1]
		if push != resumeFixEffect(rec, push.State) {
			return errors.New("the preserved resume fix needs its exact push effect")
		}
	}
	if err := validateFixChecks(rec); err != nil {
		return err
	}
	if p := rec.PreviousRepairedFix; p != nil {
		if rec.Round < 2 || rec.Escalation != nil ||
			!validReviewSHA(p.ReviewedSHA) || !validReviewSHA(p.FixSHA) || p.FixSHA == p.ReviewedSHA ||
			len(p.ReviewBodySHA256) != 64 || !validReviewSHA(p.ReviewBodySHA256) ||
			len(p.Effects) < 3 || p.Effects[len(p.Effects)-1].Target != rec.HeadSHA {
			return errors.New("invalid previous repaired fix")
		}
		if err := validateReviewEffects(p.Effects, rec.Round-1); err != nil {
			return err
		}
		for _, e := range p.Effects {
			if e.State != ReviewEffectConfirmed || e.Kind != ReviewEffectPush && e.Kind != ReviewEffectComment {
				return errors.New("a previous repaired fix needs settled push and review effects")
			}
		}
	}
	if err := validateResumeReview(rec); err != nil {
		return err
	}
	if err := validateUnstartedReview(rec); err != nil {
		return err
	}
	if err := validateLegacyPromotion(rec); err != nil {
		return err
	}
	if err := validateUnheldPromotion(rec); err != nil {
		return err
	}
	if err := validateSuggestionHandoff(rec); err != nil {
		return err
	}
	return validateReviewResumeHandoff(rec)
}

func validateReviewResumeHandoff(rec ReviewRecord) error {
	b := rec.ResumeHandoff
	if b == nil {
		return nil
	}
	for _, id := range []string{b.EscalationCommentID, b.LabelEventID} {
		if id == "" || len(id) > maxReviewTokenBytes || !validReviewToken(id) {
			return errors.New("resume handoff ID is empty, too long or has unsupported characters")
		}
	}
	if p := rec.PreviousRepairedFix; p != nil {
		if b.LandedFix == nil || b.LegacyFix != nil {
			return errors.New("a carried repaired handoff requires a landed record-backed fix")
		}
		if err := validateLandedRepairedHandoff(rec, p); err != nil {
			return err
		}
	}
	if landed := b.LandedFix; landed != nil {
		switch {
		case rec.Round < 2 || rec.HeadSHA != landed.FixSHA || !validReviewSHA(landed.ReviewedSHA) || landed.ReviewedSHA == rec.HeadSHA:
			return errors.New("landed resume fix must link the previous reviewed head to the current head")
		case rec.Phase != ReviewPhaseReview && rec.Phase != ReviewPhaseVerdict || rec.Escalation != nil:
			return errors.New("landed resume fix covers only the next review and its verdict")
		}
		if b.LegacyFix != nil {
			return validateLegacyResumeFix(rec)
		}
		switch {
		case landed.Preserved && (!rec.RecordedPreservedHandoff() ||
			len(rec.Effects) != 0 && !rec.hasHeldReviewIntent()):
			return errors.New("a preserved record-backed handoff permits only its own review comment effect")
		case !landed.Preserved && (len(rec.Effects) != 0 || landed.AuthorLogin != "" || landed.AuthorType != ""):
			return errors.New("a record-backed handoff without preserved provenance permits only a local verdict")
		case landed.ReviewCommentID == "" || landed.ReviewCommentID == b.EscalationCommentID ||
			len(landed.ReviewCommentID) > maxReviewTokenBytes || !validReviewToken(landed.ReviewCommentID):
			return errors.New("landed resume fix has an invalid review comment ID")
		case len(landed.ReviewBodySHA256) != 64 || !validReviewSHA(landed.ReviewBodySHA256):
			return errors.New("landed resume fix has an invalid review body digest")
		}
		return validateReviewEscalation(ReviewEscalation{Kind: ReviewEscalationTechnical, Reason: landed.EscalationReason})
	}
	if b.LegacyFix != nil {
		return validateLegacyResumeFix(rec)
	}
	return validateBoundReviewStop(rec)
}

func validateLegacyResumeFix(rec ReviewRecord) error {
	b := rec.ResumeHandoff
	l := b.LegacyFix
	switch {
	case rec.Coverage != ReviewCoverageNone || rec.Interim || rec.Escalation != nil:
		return errors.New("legacy resume fix must carry only the original comment and label evidence")
	case l.Label != "needs-human-review" && l.Label != "automation-stopped":
		return errors.New("legacy resume fix has an invalid hold label")
	case l.ReviewCommentID == "" || l.ReviewCommentID == b.EscalationCommentID ||
		len(l.ReviewCommentID) > maxReviewTokenBytes || !validReviewToken(l.ReviewCommentID):
		return errors.New("legacy resume fix has an invalid review comment ID")
	case len(l.ReviewBodySHA256) != 64 || !validReviewSHA(l.ReviewBodySHA256) ||
		len(l.EscalationBodySHA256) != 64 || !validReviewSHA(l.EscalationBodySHA256):
		return errors.New("legacy resume fix has an invalid comment digest")
	case b.LandedFix != nil:
		if landed := b.LandedFix; landed.ReviewCommentID != "" || landed.ReviewBodySHA256 != "" || landed.EscalationReason != "" ||
			landed.AuthorLogin != "" || landed.AuthorType != "" {
			return errors.New("legacy landed fix must use the original legacy comment evidence")
		}
		if len(rec.Effects) == 0 || rec.hasHeldReviewIntent() {
			return nil
		}
		return errors.New("a landed legacy fix permits only its own review comment effect")
	case rec.Round >= rec.MaxRounds:
		return errors.New("legacy resume fix needs a round after the fix")
	case rec.Phase == ReviewPhaseFix && len(rec.Effects) == 0:
		return nil
	case rec.Phase == ReviewPhasePush && len(rec.Effects) == 1 &&
		rec.Effects[0] == resumeFixEffect(rec, rec.Effects[0].State) &&
		(rec.PreservedFixRef != "" || rec.Effects[0].State == ReviewEffectPending):
		return nil
	default:
		return errors.New("legacy resume fix permits only its exact fix push")
	}
}

func validateReviewEscalation(e ReviewEscalation) error {
	switch e.Kind {
	case ReviewEscalationTechnical, ReviewEscalationHandoff:
	default:
		return errors.New("escalation kind is unknown")
	}
	if e.Reason == "" || len(e.Reason) > MaxReviewReasonBytes || !validReviewText(e.Reason) {
		return errors.New("escalation reason is empty, too long or has control characters")
	}
	return nil
}

func validateFixChecks(rec ReviewRecord) error {
	c := rec.FixChecks
	if c == nil {
		return nil
	}
	if rec.PreservedFixRef == "" || c.SHA != rec.FixSHA || len(c.Checks) == 0 {
		return errors.New("a check result needs the preserved resume fix it names and at least one check")
	}
	for _, check := range c.Checks {
		if strings.TrimSpace(check.Name) == "" || len(check.Run) == 0 || strings.TrimSpace(check.Run[0]) == "" {
			return errors.New("a saved check needs a name and a program")
		}
	}
	return nil
}

func validateReviewPhase(rec ReviewRecord) error {
	v := rec.Verdict
	if rec.FixSHA != "" && rec.Phase != ReviewPhasePush {
		return errors.New("fix_sha is only valid in the push phase")
	}
	switch rec.Phase {
	case ReviewPhaseReview:
		if v != nil {
			return errors.New("the review phase has no verdict yet")
		}
	case ReviewPhaseVerdict:
		if v == nil {
			return errors.New("the verdict phase needs a verdict")
		}
	case ReviewPhaseFix:
		if v == nil || v.Verdict != ReviewVerdictRequestChanges {
			return errors.New("the fix phase needs a request_changes verdict")
		}
	case ReviewPhasePush:
		if v == nil || v.Verdict != ReviewVerdictRequestChanges {
			return errors.New("the push phase needs a request_changes verdict")
		}
		if !validReviewSHA(rec.FixSHA) || rec.FixSHA == rec.HeadSHA {
			return errors.New("the push phase needs a fix_sha different from head_sha")
		}
	case ReviewPhaseApproved:
		if v == nil || v.Verdict != ReviewVerdictApprove {
			return errors.New("the approved phase needs an approve verdict")
		}
	default:
		return errors.New("phase is unknown")
	}
	return nil
}

func validateReviewVerdict(v ReviewVerdict) error {
	if v.BaseSHA != "" && !validReviewSHA(v.BaseSHA) {
		return errors.New("invalid reviewed base")
	}
	if v.BasePinned && v.BaseSHA == "" {
		return errors.New("a pinned review needs its reviewed base")
	}
	if v.Verdict != ReviewVerdictApprove && v.Verdict != ReviewVerdictRequestChanges {
		return errors.New("verdict is unknown")
	}
	if len(v.Provider) > maxReviewTokenBytes || !validReviewText(v.Provider) ||
		len(v.Model) > maxReviewTokenBytes || !validReviewText(v.Model) {
		return errors.New("reviewer provider or model is too long or has control characters")
	}
	if len(v.Summary) > MaxReviewSummaryBytes || !utf8.ValidString(v.Summary) {
		return errors.New("summary is too long or not UTF-8")
	}
	if len(v.Findings) > MaxReviewFindings {
		return errors.New("too many findings")
	}
	for _, f := range v.Findings {
		switch {
		case len(f.File) > MaxReviewFileBytes || !utf8.ValidString(f.File):
			return errors.New("finding file is too long or not UTF-8")
		case f.Line < 0:
			return errors.New("finding line is negative")
		case len(f.Severity) > maxReviewSeverityBytes || !utf8.ValidString(f.Severity):
			return errors.New("finding severity is too long or not UTF-8")
		case v.Verdict == ReviewVerdictApprove && !runner.IsSuggestionSeverity(f.Severity):
			return errors.New("approval contains a non-suggestion finding")
		case len(f.Comment) > MaxReviewFindingBytes || !utf8.ValidString(f.Comment):
			return errors.New("finding comment is too long or not UTF-8")
		}
	}
	return nil
}

func validateReviewEffects(effects []ReviewEffect, round int) error {
	if len(effects) > MaxReviewEffects {
		return errors.New("too many effects")
	}
	seen := make(map[string]struct{}, len(effects))
	pending := 0
	for _, e := range effects {
		if !validReviewKey(e.Key) {
			return errors.New("effect key is empty, too long or has unsupported characters")
		}
		if _, dup := seen[e.Key]; dup {
			return errors.New("effect keys are not unique")
		}
		seen[e.Key] = struct{}{}
		switch e.Kind {
		case ReviewEffectComment, ReviewEffectPush, ReviewEffectLabel, ReviewEffectReady:
		default:
			return errors.New("effect kind is unknown")
		}
		switch e.State {
		case ReviewEffectPending:
			pending++
		case ReviewEffectConfirmed, ReviewEffectAbsent:
		default:
			return errors.New("effect state is unknown")
		}
		switch {
		case e.Round != round:
			return errors.New("effect names a round other than the record's round")
		case !validReviewSHA(e.HeadSHA):
			return errors.New("effect head_sha is not a full lowercase commit hash")
		case len(e.Target) > maxReviewTokenBytes || !validReviewText(e.Target):
			return errors.New("effect target is too long or has control characters")
		case len(e.CommentID) > maxReviewTokenBytes || !validReviewToken(e.CommentID):
			return errors.New("effect comment_id is too long or has unsupported characters")
		case e.CommentID != "" && (e.Kind != ReviewEffectComment || e.State != ReviewEffectConfirmed):
			return errors.New("only a confirmed comment has a comment_id")
		case e.Kind == ReviewEffectComment && e.State == ReviewEffectConfirmed && e.CommentID == "":
			return errors.New("a confirmed comment needs its comment_id")
		}
	}
	if pending > 1 {
		return errors.New("more than one effect is pending")
	}
	return nil
}

func validReviewSHA(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func validReviewText(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, c := range s {
		if c < 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}

func validReviewBranch(s string) bool {
	return s != "" && len(s) <= maxReviewBranchBytes && validReviewText(s)
}

func validReviewToken(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] <= 0x20 || s[i] >= 0x7f {
			return false
		}
	}
	return true
}

func validReviewKey(s string) bool {
	if s == "" || len(s) > MaxReviewKeyBytes {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.IndexByte("._:/@#=+-", c) >= 0:
		default:
			return false
		}
	}
	return true
}
