package store

import (
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"dumb-factory/internal/runner"
)

const (
	MaxReviewRoundSummaries = 64

	maxReviewRoundLabelBytes = 128
	reviewStageID            = "review"
	fixStageID               = "fix"
	issueCommentAnchor       = "#issuecomment-"
	prCommitsPath            = "/commits/"
)

const (
	ReviewRoundPending          = "pending"
	ReviewRoundApproved         = "approved"
	ReviewRoundChangesRequested = "changes_requested"
	ReviewRoundFailed           = "failed"
	ReviewRoundStopped          = "stopped"
)

type ReviewSeverities struct {
	Blocker    int `json:"blocker,omitempty"`
	Critical   int `json:"critical,omitempty"`
	Major      int `json:"major,omitempty"`
	Minor      int `json:"minor,omitempty"`
	Suggestion int `json:"suggestion,omitempty"`
	Other      int `json:"other,omitempty"`
}

type ReviewRoundExecutions struct {
	Executions   int      `json:"executions"`
	Running      int      `json:"running,omitempty"`
	Failed       int      `json:"failed,omitempty"`
	Measured     int      `json:"measured,omitempty"`
	DurationMS   int64    `json:"duration_ms,omitempty"`
	CostUSD      *float64 `json:"cost_usd,omitempty"`
	InputTokens  *int64   `json:"input_tokens,omitempty"`
	OutputTokens *int64   `json:"output_tokens,omitempty"`
}

type ReviewRound struct {
	PRURL      string                `json:"pr_url,omitempty"`
	Round      int                   `json:"round"`
	MaxRounds  int                   `json:"max_rounds,omitempty"`
	HeadSHA    string                `json:"head_sha"`
	StartedAt  time.Time             `json:"started_at"`
	UpdatedAt  time.Time             `json:"updated_at"`
	VerdictAt  *time.Time            `json:"verdict_at,omitempty"`
	Outcome    string                `json:"outcome"`
	Verdict    string                `json:"verdict,omitempty"`
	Provider   string                `json:"provider,omitempty"`
	Model      string                `json:"model,omitempty"`
	Findings   int                   `json:"findings"`
	Severities ReviewSeverities      `json:"severities"`
	Files      int                   `json:"files"`
	Escalation ReviewEscalationKind  `json:"escalation,omitempty"`
	FixSHA     string                `json:"fix_sha,omitempty"`
	FixURL     string                `json:"fix_url,omitempty"`
	ReviewURL  string                `json:"review_url,omitempty"`
	Review     ReviewRoundExecutions `json:"review"`
	Fix        ReviewRoundExecutions `json:"fix"`
}

func ProjectReviewRound(rec ReviewRecord, reviewURL string) (ReviewRound, bool) {
	head := strings.ToLower(strings.TrimSpace(rec.HeadSHA))
	if rec.Round < 1 || !validReviewSHA(head) {
		return ReviewRound{}, false
	}
	out := ReviewRound{
		PRURL:     reviewPRLink(rec.Repository, rec.PR),
		Round:     rec.Round,
		MaxRounds: max(rec.MaxRounds, 0),
		HeadSHA:   head,
	}
	if v := rec.Verdict; v != nil && knownReviewVerdict(v.Verdict) {
		out.Verdict = v.Verdict
		out.Provider = boundReviewLabel(v.Provider)
		out.Model = boundReviewLabel(v.Model)
		out.Findings, out.Severities, out.Files = countFindings(v.Findings)
	}
	if e := rec.Escalation; e != nil && (e.Kind == ReviewEscalationTechnical || e.Kind == ReviewEscalationHandoff) {
		out.Escalation = e.Kind
	}
	if rec.SuggestionHandoff != nil {
		out.Escalation = ReviewEscalationHandoff
	}
	if fix := confirmedFix(rec, head); fix != "" {
		out.FixSHA = fix
		if out.PRURL != "" {
			out.FixURL = out.PRURL + prCommitsPath + fix
		}
	}
	out.ReviewURL = reviewCommentLink(out.PRURL, reviewURL)
	out.Outcome = reviewRoundOutcome(out)
	return out, true
}

func knownReviewVerdict(v string) bool {
	return v == ReviewVerdictApprove || v == ReviewVerdictRequestChanges
}

func boundReviewLabel(s string) string {
	return truncateUTF8(safeText(s), maxReviewRoundLabelBytes)
}

func countFindings(findings []ReviewFinding) (int, ReviewSeverities, int) {
	var sev ReviewSeverities
	files := map[string]struct{}{}
	for _, f := range findings {
		switch runner.CanonicalSeverity(f.Severity) {
		case "blocker":
			sev.Blocker++
		case "critical":
			sev.Critical++
		case "major":
			sev.Major++
		case "minor":
			sev.Minor++
		case "suggestion":
			sev.Suggestion++
		default:
			sev.Other++
		}
		if name := findingFile(f.File); name != "" {
			files[name] = struct{}{}
		}
	}
	return len(findings), sev, len(files)
}

func findingFile(file string) string {
	name := strings.ReplaceAll(strings.TrimSpace(file), "\\", "/")
	if name == "" {
		return ""
	}
	return strings.TrimPrefix(path.Clean("/"+name), "/")
}

func confirmedFix(rec ReviewRecord, head string) string {
	fix := strings.ToLower(strings.TrimSpace(rec.FixSHA))
	if !validReviewSHA(fix) || fix == head {
		return ""
	}
	key := "push:" + head + ":" + fix
	for _, e := range rec.Effects {
		if e.Key == key && e.Kind == ReviewEffectPush && e.State == ReviewEffectConfirmed {
			return fix
		}
	}
	return ""
}

func reviewPRLink(repo string, pr int) string {
	name, ok := parseReviewRepository(repo)
	if !ok || checkReviewPR(pr) != nil {
		return ""
	}
	return githubLinkPrefix + name + prPathMarker + strconv.Itoa(pr)
}

func reviewCommentLink(prURL, link string) string {
	link = strings.TrimSpace(link)
	if prURL == "" || len(link) <= len(prURL) || !strings.EqualFold(link[:len(prURL)], prURL) {
		return ""
	}
	id, ok := strings.CutPrefix(link[len(prURL):], issueCommentAnchor)
	if !ok || id == "" || len(id) > 20 {
		return ""
	}
	for _, c := range id {
		if c < '0' || c > '9' {
			return ""
		}
	}
	return prURL + issueCommentAnchor + id
}

func reviewRoundOutcome(r ReviewRound) string {
	switch {
	case r.Verdict == ReviewVerdictApprove:
		return ReviewRoundApproved
	case r.Verdict == ReviewVerdictRequestChanges:
		return ReviewRoundChangesRequested
	case r.Escalation == ReviewEscalationTechnical:
		return ReviewRoundFailed
	case r.Escalation == ReviewEscalationHandoff:
		return ReviewRoundStopped
	}
	return ReviewRoundPending
}

func (r *RunSummary) RecordReviewRound(o ReviewRound) (ReviewRound, bool) {
	o.HeadSHA = strings.ToLower(strings.TrimSpace(o.HeadSHA))
	if o.Round < 1 || o.HeadSHA == "" || o.UpdatedAt.IsZero() {
		return o, false
	}
	o.UpdatedAt = o.UpdatedAt.UTC()
	o.Review, o.Fix = ReviewRoundExecutions{}, ReviewRoundExecutions{}
	i := r.reviewRoundIndex(o.PRURL, o.Round, o.HeadSHA)
	if i < 0 {
		o.StartedAt = o.UpdatedAt
		o.VerdictAt = nil
		if o.Verdict != "" && r.Kind != KindResume {
			at := o.UpdatedAt
			o.VerdictAt = &at
		}
		o.Outcome = reviewRoundOutcome(o)
		rounds := slices.Clone(r.ReviewRounds)
		if extra := len(rounds) - MaxReviewRoundSummaries + 1; extra > 0 {
			rounds = slices.Delete(rounds, 0, extra)
		}
		r.ReviewRounds = append(rounds, o)
		return cloneReviewRound(o), true
	}
	prev := r.ReviewRounds[i]
	merged := mergeReviewRound(prev, o)
	if sameReviewObservation(prev, merged) {
		return cloneReviewRound(prev), false
	}
	rounds := slices.Clone(r.ReviewRounds)
	rounds[i] = merged
	r.ReviewRounds = rounds
	return cloneReviewRound(merged), true
}

func (r *RunSummary) reviewRoundIndex(prURL string, round int, head string) int {
	pr := canonicalPRURL(prURL)
	for i := len(r.ReviewRounds) - 1; i >= 0; i-- {
		rr := r.ReviewRounds[i]
		if rr.Round == round && rr.HeadSHA == head && (pr == "" || rr.PRURL == "" || canonicalPRURL(rr.PRURL) == pr) {
			return i
		}
	}
	return -1
}

func mergeReviewRound(prev, next ReviewRound) ReviewRound {
	out := next
	out.StartedAt = prev.StartedAt
	out.VerdictAt = clonePtr(prev.VerdictAt)
	out.Review, out.Fix = prev.Review, prev.Fix
	if out.PRURL == "" {
		out.PRURL = prev.PRURL
	}
	if out.MaxRounds == 0 {
		out.MaxRounds = prev.MaxRounds
	}
	if out.Verdict == "" && prev.Verdict != "" {
		out.Verdict, out.Provider, out.Model = prev.Verdict, prev.Provider, prev.Model
		out.Findings, out.Severities, out.Files = prev.Findings, prev.Severities, prev.Files
	}
	if out.Verdict != "" && prev.Verdict == "" {
		at := next.UpdatedAt
		out.VerdictAt = &at
	}
	if out.Escalation == "" {
		out.Escalation = prev.Escalation
	}
	if out.FixSHA == "" {
		out.FixSHA, out.FixURL = prev.FixSHA, prev.FixURL
	}
	if out.ReviewURL == "" {
		out.ReviewURL = prev.ReviewURL
	}
	out.Outcome = reviewRoundOutcome(out)
	return out
}

func mergeRunRounds(prev, next ReviewRound) ReviewRound {
	out := mergeReviewRound(prev, next)
	if prev.Verdict == "" || next.VerdictAt != nil {
		out.VerdictAt = clonePtr(next.VerdictAt)
	}
	out.Review, out.Fix = prev.Review.plus(next.Review), prev.Fix.plus(next.Fix)
	return out
}

func (e ReviewRoundExecutions) plus(o ReviewRoundExecutions) ReviewRoundExecutions {
	return ReviewRoundExecutions{
		Executions: e.Executions + o.Executions, Running: e.Running + o.Running, Failed: e.Failed + o.Failed,
		Measured: e.Measured + o.Measured, DurationMS: e.DurationMS + o.DurationMS,
		CostUSD:     addFloat(e.CostUSD, o.CostUSD),
		InputTokens: addInt(e.InputTokens, o.InputTokens), OutputTokens: addInt(e.OutputTokens, o.OutputTokens),
	}
}

func sameReviewObservation(a, b ReviewRound) bool {
	a.UpdatedAt, b.UpdatedAt = time.Time{}, time.Time{}
	a.Review, b.Review = ReviewRoundExecutions{}, ReviewRoundExecutions{}
	a.Fix, b.Fix = ReviewRoundExecutions{}, ReviewRoundExecutions{}
	if !a.StartedAt.Equal(b.StartedAt) || (a.VerdictAt == nil) != (b.VerdictAt == nil) ||
		(a.VerdictAt != nil && !a.VerdictAt.Equal(*b.VerdictAt)) {
		return false
	}
	a.StartedAt, b.StartedAt = time.Time{}, time.Time{}
	a.VerdictAt, b.VerdictAt = nil, nil
	return a == b
}

func reconcileReviewRounds(r *RunSummary) {
	if len(r.ReviewRounds) == 0 {
		return
	}
	rounds := make([]ReviewRound, len(r.ReviewRounds))
	for i, rr := range r.ReviewRounds {
		rr = cloneReviewRound(rr)
		end := nextRoundStart(r.ReviewRounds, i)
		rr.Review = roundExecutions(r, reviewStageID, rr.Round, rr.StartedAt, end)
		rr.Fix = roundExecutions(r, fixStageID, rr.Round, rr.StartedAt, end)
		rounds[i] = rr
	}
	r.ReviewRounds = rounds
}

func nextRoundStart(rounds []ReviewRound, i int) *time.Time {
	cur := rounds[i]
	for _, rr := range rounds[i+1:] {
		if rr.Round == cur.Round && canonicalPRURL(rr.PRURL) == canonicalPRURL(cur.PRURL) && rr.StartedAt.After(cur.StartedAt) {
			at := rr.StartedAt
			return &at
		}
	}
	return nil
}

func roundExecutions(r *RunSummary, stageID string, round int, start time.Time, end *time.Time) ReviewRoundExecutions {
	var out ReviewRoundExecutions
	within := func(s Step) bool {
		return s.StageID == stageID && s.Round == round && s.StartedAt != nil && !s.StartedAt.Before(start) &&
			(end == nil || s.StartedAt.Before(*end))
	}
	for _, s := range r.Steps {
		if !within(s) {
			continue
		}
		out.Executions++
		out.DurationMS += max(s.DurationMS, 0)
		if s.Status == StepStatusFailed || s.Status == StepStatusError {
			out.Failed++
		}
		if s.CostUSD == nil && s.InputTokens == nil && s.OutputTokens == nil {
			continue
		}
		out.Measured++
		out.CostUSD = addFloat(out.CostUSD, s.CostUSD)
		out.InputTokens = addInt(out.InputTokens, s.InputTokens)
		out.OutputTokens = addInt(out.OutputTokens, s.OutputTokens)
	}
	if a := r.ActiveStep; a != nil && within(*a) {
		out.Executions++
		out.Running++
	}
	return out
}

func addFloat(sum, v *float64) *float64 {
	if v == nil {
		return sum
	}
	total := *v
	if sum != nil {
		total += *sum
	}
	return &total
}

func addInt(sum, v *int64) *int64 {
	if v == nil {
		return sum
	}
	total := *v
	if sum != nil {
		total += *sum
	}
	return &total
}

func cloneReviewRound(r ReviewRound) ReviewRound {
	r.StartedAt = r.StartedAt.UTC()
	r.UpdatedAt = r.UpdatedAt.UTC()
	if r.VerdictAt != nil {
		at := r.VerdictAt.UTC()
		r.VerdictAt = &at
	}
	r.Review = cloneRoundExecutions(r.Review)
	r.Fix = cloneRoundExecutions(r.Fix)
	return r
}

func cloneRoundExecutions(e ReviewRoundExecutions) ReviewRoundExecutions {
	e.CostUSD = clonePtr(e.CostUSD)
	e.InputTokens = clonePtr(e.InputTokens)
	e.OutputTokens = clonePtr(e.OutputTokens)
	return e
}

func cloneReviewRounds(rounds []ReviewRound) []ReviewRound {
	if rounds == nil {
		return nil
	}
	out := make([]ReviewRound, len(rounds))
	for i, r := range rounds {
		out[i] = cloneReviewRound(r)
	}
	return out
}
