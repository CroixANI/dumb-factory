package delivery

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

const (
	legacyMaxBodyBytes = 64 << 10
	legacyMaxFindings  = 100
	legacyMaxRounds    = 100
)

type LegacyRefusalCode string

const (
	LegacyRefusedInput       LegacyRefusalCode = "input"
	LegacyRefusedNoEvidence  LegacyRefusalCode = "no-evidence"
	LegacyRefusedMalformed   LegacyRefusalCode = "malformed"
	LegacyRefusedEdited      LegacyRefusalCode = "edited"
	LegacyRefusedIncomplete  LegacyRefusalCode = "incomplete"
	LegacyRefusedAmbiguous   LegacyRefusalCode = "ambiguous"
	LegacyRefusedMismatch    LegacyRefusalCode = "mismatch"
	LegacyRefusedExhausted   LegacyRefusalCode = "exhausted"
	LegacyRefusedUnsupported LegacyRefusalCode = "unsupported"
)

type LegacyRefusal struct {
	Code   LegacyRefusalCode
	Detail string
}

func (r *LegacyRefusal) Error() string {
	return "legacy review evidence refused (" + string(r.Code) + "): " + r.Detail
}

func legacyRefuse(code LegacyRefusalCode, format string, args ...any) error {
	return &LegacyRefusal{Code: code, Detail: fmt.Sprintf(format, args...)}
}

type LegacyFailure string

const (
	LegacyFixFailed   LegacyFailure = "fix-failed"
	LegacyReadyFailed LegacyFailure = "ready-failed"
)

type LegacyReviewInput struct {
	History             github.PRHistory
	Trusted             github.PRActor
	ConfiguredMaxRounds int
}

type LegacyReview struct {
	Round, RecordedMax, Max              int
	Failure                              LegacyFailure
	Provider, Model                      string
	HeadSHA                              string
	Verdict                              string
	Summary                              string
	Findings                             []runner.ReviewComment
	Label                                string
	ReviewCommentID, EscalationCommentID string
	EscalatedAt                          time.Time
}

type legacyEscalation struct {
	title, tail, label string
}

var legacyEscalations = []legacyEscalation{
	{
		title: "## Automated review — escalated to human review (round ",
		tail:  "\n\nThe PR is left as a **Draft** and labeled `needs-human-review`. Please review it manually.\n",
		label: "needs-human-review",
	},
	{
		title: "## Automated review — automation stopped (round ",
		tail:  "\n\nThe PR remains a **Draft**. Resolve the cause before resuming automation (`" + automationStoppedLabel + "`).\n",
		label: automationStoppedLabel,
	},
}

const (
	legacyAutomatedPrefix = "## Automated review"
	legacyReviewTitle     = "## Automated review — round "
	legacyEscalationLead  = ")\n\nAutomated review could not approve this pull request: "
	legacyNoFindingsTail  = "\n_No findings._\n"
)

var legacySummaryMarkers = []string{
	"### Findings (", "### Summary", "_No findings._", "## Automated review",
	"**Verdict:**", "**Reviewer:**", "**Reviewed commit:**",
}

type legacyParsedReview struct {
	round, max                    int
	provider, model, sha, verdict string
	summary                       string
	findings                      []runner.ReviewComment
}

type legacyParsedEscalation struct {
	round, max int
	reason     string
	label      string
}

type legacyEntry struct {
	comment github.PRComment
	review  *legacyParsedReview
	esc     *legacyParsedEscalation
}

func ParseLegacyReviewPair(in LegacyReviewInput) (LegacyReview, error) {
	h := in.History
	head := strings.ToLower(h.HeadSHA)
	switch {
	case in.Trusted.Login == "" || in.Trusted.Type == "":
		return LegacyReview{}, legacyRefuse(LegacyRefusedInput, "trusted account is not identified")
	case h.Viewer == "" || !strings.EqualFold(h.Viewer, in.Trusted.Login):
		return LegacyReview{}, legacyRefuse(LegacyRefusedInput, "trusted account is not the authenticated viewer of the history")
	case !git.IsCommitID(head):
		return LegacyReview{}, legacyRefuse(LegacyRefusedInput, "history head is not a full commit")
	case in.ConfiguredMaxRounds <= 0:
		return LegacyReview{}, legacyRefuse(LegacyRefusedInput, "configured round budget is not positive")
	}

	var entries []legacyEntry
	automated := 0
	for _, c := range h.Comments {
		if c.Author != in.Trusted {
			continue
		}
		e := legacyEntry{comment: c}
		if strings.HasPrefix(c.Body, legacyAutomatedPrefix) {
			automated++
			if c.Edited {
				return LegacyReview{}, legacyRefuse(LegacyRefusedEdited, "an automated review comment was edited after it was posted")
			}
			if problem := legacyBodyProblem(c.Body); problem != "" {
				return LegacyReview{}, legacyRefuse(LegacyRefusedMalformed, "an automated review comment %s", problem)
			}
			if strings.HasPrefix(c.Body, legacyReviewTitle) {
				r, problem := parseLegacyReview(c.Body)
				if problem != "" {
					return LegacyReview{}, legacyRefuse(LegacyRefusedMalformed, "a review comment %s", problem)
				}
				e.review = &r
			} else if esc, ok := parseLegacyEscalation(c.Body); ok {
				e.esc = &esc
			} else {
				return LegacyReview{}, legacyRefuse(LegacyRefusedMalformed, "an automated comment is not a known host template")
			}
		}
		entries = append(entries, e)
	}
	if automated == 0 {
		return LegacyReview{}, legacyRefuse(LegacyRefusedNoEvidence, "no automated review comment of the trusted account")
	}

	var reviews []legacyEntry
	escalations, escalationAt, lastReviewAt := 0, -1, -1
	lastAutomated := -1
	for i, e := range entries {
		switch {
		case e.review != nil:
			reviews = append(reviews, e)
			lastReviewAt = i
			lastAutomated = i
		case e.esc != nil:
			escalations++
			escalationAt = i
			lastAutomated = i
		}
	}
	switch {
	case escalations > 1:
		return LegacyReview{}, legacyRefuse(LegacyRefusedAmbiguous, "several escalation comments")
	case escalations == 0:
		return LegacyReview{}, legacyRefuse(LegacyRefusedIncomplete, "no escalation comment follows the review")
	case escalationAt != lastAutomated:
		return LegacyReview{}, legacyRefuse(LegacyRefusedAmbiguous, "a review comment follows the escalation")
	case len(reviews) == 0:
		return LegacyReview{}, legacyRefuse(LegacyRefusedIncomplete, "no review comment precedes the escalation")
	}

	seenSHA := map[string]bool{}
	for i, e := range reviews {
		r := e.review
		if i > 0 {
			prev := reviews[i-1].review
			switch {
			case r.round == prev.round:
				return LegacyReview{}, legacyRefuse(LegacyRefusedAmbiguous, "round %d was reviewed more than once", r.round)
			case r.round < prev.round:
				return LegacyReview{}, legacyRefuse(LegacyRefusedAmbiguous, "review rounds are out of order")
			case r.round > prev.round+1:
				return LegacyReview{}, legacyRefuse(LegacyRefusedIncomplete, "review round %d is missing", prev.round+1)
			}
		}
		if seenSHA[r.sha] {
			return LegacyReview{}, legacyRefuse(LegacyRefusedAmbiguous, "one commit was reviewed in more than one round")
		}
		seenSHA[r.sha] = true
	}
	if reviews[0].review.round != 1 {
		return LegacyReview{}, legacyRefuse(LegacyRefusedIncomplete, "review round 1 is missing")
	}
	last := reviews[len(reviews)-1].review
	for _, e := range reviews {
		if e.review.max != last.max {
			return LegacyReview{}, legacyRefuse(LegacyRefusedMismatch, "the review budget changed between rounds")
		}
		if e.review != last && e.review.verdict != runner.VerdictRequestChanges {
			return LegacyReview{}, legacyRefuse(LegacyRefusedMismatch, "round %d was approved but a later round followed", e.review.round)
		}
	}
	if len(entries)-1 != escalationAt || escalationAt != lastReviewAt+1 {
		return LegacyReview{}, legacyRefuse(LegacyRefusedAmbiguous, "the trusted account wrote another comment after the review")
	}

	esc := entries[escalationAt].esc
	if esc.round != last.round || esc.max != last.max {
		return LegacyReview{}, legacyRefuse(LegacyRefusedMismatch, "the escalation names round %d/%d, the review round %d/%d", esc.round, esc.max, last.round, last.max)
	}
	var failure LegacyFailure
	switch esc.reason {
	case "the coder could not address review findings":
		failure = LegacyFixFailed
	case "the reviewer approved, but marking the PR ready failed":
		failure = LegacyReadyFailed
	case "the reviewer still requests changes after the final round":
		return LegacyReview{}, legacyRefuse(LegacyRefusedExhausted, "the review rounds were exhausted")
	default:
		return LegacyReview{}, legacyRefuse(LegacyRefusedUnsupported, "the escalation is not a fix or Ready failure")
	}
	if (failure == LegacyFixFailed) != (last.verdict == runner.VerdictRequestChanges) {
		return LegacyReview{}, legacyRefuse(LegacyRefusedMismatch, "the failure does not correspond to the verdict of the review")
	}
	if last.sha != head {
		return LegacyReview{}, legacyRefuse(LegacyRefusedMismatch, "the reviewed commit is not the current head")
	}

	budget := min(last.max, in.ConfiguredMaxRounds)
	if failure == LegacyFixFailed && (last.round >= last.max || last.round+1 > budget) {
		return LegacyReview{}, legacyRefuse(LegacyRefusedExhausted, "no review round remains after round %d of %d", last.round, budget)
	}

	review := entries[lastReviewAt].comment
	return LegacyReview{
		Round: last.round, RecordedMax: last.max, Max: budget, Failure: failure,
		Provider: last.provider, Model: last.model, HeadSHA: last.sha, Verdict: last.verdict,
		Summary: last.summary, Findings: append([]runner.ReviewComment(nil), last.findings...),
		Label:           esc.label,
		ReviewCommentID: review.ID, EscalationCommentID: entries[escalationAt].comment.ID,
		EscalatedAt: entries[escalationAt].comment.CreatedAt,
	}, nil
}

func legacyBodyProblem(body string) string {
	switch {
	case len(body) > legacyMaxBodyBytes:
		return "is too large"
	case !utf8.ValidString(body):
		return "is not valid UTF-8"
	}
	for _, r := range body {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return "contains control characters"
		}
	}
	return ""
}

func sameLegacyBody(got, want string) bool {
	return got == want || got+"\n" == want
}

func parseLegacyRounds(s string) (round, limit int, ok bool) {
	r, m, ok := strings.Cut(s, "/")
	if !ok {
		return 0, 0, false
	}
	round, err1 := strconv.Atoi(r)
	limit, err2 := strconv.Atoi(m)
	if err1 != nil || err2 != nil || round < 1 || round > limit || limit > legacyMaxRounds {
		return 0, 0, false
	}
	return round, limit, true
}

func parseLegacyReview(body string) (legacyParsedReview, string) {
	const bad = "is not an exact host review"
	s := body
	if !strings.HasSuffix(s, "\n") {
		s += "\n"
	}
	var r legacyParsedReview
	rest, _ := strings.CutPrefix(s, legacyReviewTitle)
	rounds, rest, ok := strings.Cut(rest, "\n\n**Reviewer:** ")
	if !ok {
		return r, bad
	}
	if r.round, r.max, ok = parseLegacyRounds(rounds); !ok {
		return r, "has an invalid round or budget"
	}
	reviewer, rest, ok := strings.Cut(rest, "\n")
	if !ok {
		return r, bad
	}
	r.provider = reviewer
	if p, m, hasModel := strings.Cut(reviewer, " ("); hasModel {
		model, closed := strings.CutSuffix(m, ")")
		if !closed || model == "" {
			return r, bad
		}
		r.provider, r.model = p, model
	}
	if r.provider == "unknown" || !agentProviderRe.MatchString(r.provider) {
		return r, "does not name its reviewer"
	}
	commit, rest, ok := strings.Cut(rest, "\n")
	if !ok {
		return r, bad
	}
	if sha, found := strings.CutPrefix(commit, "**Reviewed commit:** `"); found {
		r.sha, found = strings.CutSuffix(sha, "`")
		if !found {
			return r, bad
		}
	}
	if !git.IsCommitID(r.sha) {
		return r, "does not name the full reviewed commit"
	}
	verdict, rest, ok := strings.Cut(rest, "\n")
	if !ok {
		return r, bad
	}
	switch verdict {
	case "**Verdict:** ✅ approve":
		r.verdict = runner.VerdictApprove
	case "**Verdict:** ❌ request_changes":
		r.verdict = runner.VerdictRequestChanges
	default:
		return r, "has an unknown verdict"
	}

	tail := rest
	if sum, found := strings.CutPrefix(rest, "\n### Summary\n\n"); found {
		end := -1
		for _, marker := range []string{"\n\n_No findings._\n", "\n\n### Findings ("} {
			if i := strings.Index(sum, marker); i >= 0 && (end < 0 || i < end) {
				end = i
			}
		}
		if end < 0 {
			return r, bad
		}
		r.summary, tail = sum[:end], sum[end+1:]
		for _, m := range legacySummaryMarkers {
			if strings.Contains(r.summary, m) {
				return r, "has a summary that imitates the host format"
			}
		}
	}
	switch counted, found := strings.CutPrefix(tail, "\n### Findings ("); {
	case tail == legacyNoFindingsTail:
	case found:
		num, bullets, ok := strings.Cut(counted, ")\n\n")
		n, err := strconv.Atoi(num)
		if !ok || err != nil || n < 1 || n > legacyMaxFindings {
			return r, "has an invalid findings count"
		}
		lines := strings.Split(strings.TrimSuffix(bullets, "\n"), "\n")
		if !strings.HasSuffix(bullets, "\n") || len(lines) != n {
			return r, "lists a different number of findings than it announces"
		}
		for _, line := range lines {
			f, ok := parseLegacyFinding(line)
			if !ok {
				return r, "has a finding that is not an exact host bullet"
			}
			r.findings = append(r.findings, f)
		}
	default:
		return r, bad
	}
	if !sameLegacyBody(body, formatReviewComment(r.round, r.max, r.provider, r.model, r.sha, r.verdict, r.summary, r.findings)) {
		return r, bad
	}
	return r, ""
}

func parseLegacyFinding(line string) (runner.ReviewComment, bool) {
	var f runner.ReviewComment
	rest, ok := strings.CutPrefix(line, "- **")
	if !ok {
		return f, false
	}
	sev, rest, ok := strings.Cut(rest, "** `")
	if !ok || sev == "" {
		return f, false
	}
	loc, comment, ok := strings.Cut(rest, "` — ")
	if !ok || loc == "" || strings.Contains(loc, "`") {
		return f, false
	}
	f.Severity, f.Comment = sev, comment
	if loc != "general" {
		f.File = loc
		if i := strings.LastIndex(loc, ":"); i >= 0 {
			if n, err := strconv.Atoi(loc[i+1:]); err == nil && n > 0 {
				f.File, f.Line = loc[:i], n
			}
		}
	}
	return f, true
}

func parseLegacyEscalation(body string) (legacyParsedEscalation, bool) {
	s := body
	if !strings.HasSuffix(s, "\n") {
		s += "\n"
	}
	for _, t := range legacyEscalations {
		rest, ok := strings.CutPrefix(s, t.title)
		if !ok {
			continue
		}
		rounds, rest, ok := strings.Cut(rest, legacyEscalationLead)
		if !ok {
			return legacyParsedEscalation{}, false
		}
		reason, ok := strings.CutSuffix(rest, "."+t.tail)
		round, limit, okRounds := parseLegacyRounds(rounds)
		if !ok || !okRounds || reason == "" || strings.Contains(reason, "\n") {
			return legacyParsedEscalation{}, false
		}
		want := fmt.Sprintf("%s%d/%d%s%s.%s", t.title, round, limit, legacyEscalationLead, reason, t.tail)
		if s != want {
			return legacyParsedEscalation{}, false
		}
		return legacyParsedEscalation{round: round, max: limit, reason: reason, label: t.label}, true
	}
	return legacyParsedEscalation{}, false
}
