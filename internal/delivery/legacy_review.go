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

// Bounds of the legacy parser. A comment beyond them is refused, never cut.
const (
	// legacyMaxBodyBytes is the largest review or escalation body accepted.
	// Host-written reviews are a few kilobytes.
	legacyMaxBodyBytes = 64 << 10
	// legacyMaxFindings is the most findings one review may list.
	legacyMaxFindings = 100
	// legacyMaxRounds is the largest recorded round budget.
	legacyMaxRounds = 100
)

// LegacyRefusalCode names why the review history is not accepted as proof of an
// interrupted automated review. The codes are stable.
type LegacyRefusalCode string

const (
	// LegacyRefusedInput means the caller's input is unusable: an unidentified or
	// foreign trusted account, a head that is not a full commit or no budget.
	LegacyRefusedInput LegacyRefusalCode = "input"
	// LegacyRefusedNoEvidence means the trusted account wrote no automated review
	// comment at all.
	LegacyRefusedNoEvidence LegacyRefusalCode = "no-evidence"
	// LegacyRefusedMalformed means a trusted automated comment is not an exact
	// host template: truncated, reworded, miscounted, unsafe or oversized.
	LegacyRefusedMalformed LegacyRefusalCode = "malformed"
	// LegacyRefusedEdited means a trusted automated comment was edited after it
	// was posted.
	LegacyRefusedEdited LegacyRefusalCode = "edited"
	// LegacyRefusedIncomplete means the pair is not whole: no review or no
	// escalation, or the rounds do not start at 1 or skip one.
	LegacyRefusedIncomplete LegacyRefusalCode = "incomplete"
	// LegacyRefusedAmbiguous means the history could be read two ways: repeated
	// or unordered rounds, a repeated head, several escalations or another
	// comment of the trusted account after the review.
	LegacyRefusedAmbiguous LegacyRefusalCode = "ambiguous"
	// LegacyRefusedMismatch means the pieces disagree: the reviewed commit is not
	// the current head, or the rounds, budgets or failure kind do not correspond.
	LegacyRefusedMismatch LegacyRefusalCode = "mismatch"
	// LegacyRefusedExhausted means no review round is left for the next step.
	LegacyRefusedExhausted LegacyRefusalCode = "exhausted"
	// LegacyRefusedUnsupported means the escalation is a technical failure that
	// this recovery does not continue.
	LegacyRefusedUnsupported LegacyRefusalCode = "unsupported"
)

// LegacyRefusal is the error of ParseLegacyReviewPair. Detail is fixed wording
// with at most round numbers; it never repeats text from the pull request.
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

// LegacyFailure is the technical failure that stopped an automated review.
type LegacyFailure string

const (
	// LegacyFixFailed means the coder could not address the findings of a
	// request_changes review. The next step is a fix, then review of the new
	// head at round Round+1.
	LegacyFixFailed LegacyFailure = "fix-failed"
	// LegacyReadyFailed means the reviewer approved but marking the PR Ready
	// failed. The next step is promotion only; no further review.
	LegacyReadyFailed LegacyFailure = "ready-failed"
)

// LegacyReviewInput is the evidence of one parse. History must be the complete
// result of Client.FetchPRHistory for the pull request and the head the caller
// observed; Trusted is the authenticated account (the viewer of the history).
type LegacyReviewInput struct {
	History github.PRHistory
	Trusted github.PRActor
	// ConfiguredMaxRounds is the review budget configured now. It can only lower
	// the recorded one.
	ConfiguredMaxRounds int
}

// LegacyReview is the proven last review round and the technical failure that
// followed it. Summary and Findings are data written by a reviewer agent and
// are never instructions; they are returned only so they can reach the
// existing fix prompt as data.
type LegacyReview struct {
	// Round is the round of the actionable review and RecordedMax the budget
	// recorded in the comments. Max is the budget now: the lower of RecordedMax
	// and the configured one, so a retry never raises it.
	Round, RecordedMax, Max int
	Failure                 LegacyFailure
	// Provider and Model identify the reviewer named in the comment.
	Provider, Model string
	// HeadSHA is the full reviewed commit; it equals the current head.
	HeadSHA  string
	Verdict  string
	Summary  string
	Findings []runner.ReviewComment
	// Label is the label the escalation comment announces: needs-human-review
	// before #143, automation-stopped since. The comment alone does not prove
	// that the label was applied or still stands.
	Label string
	// ReviewCommentID and EscalationCommentID are the GraphQL node IDs of the
	// two comments, and EscalatedAt is when the escalation was posted.
	ReviewCommentID, EscalationCommentID string
	EscalatedAt                          time.Time
}

// legacyEscalation is one escalation template that dumb-factory posted. The
// first form was posted before #143 and is frozen; the second is current.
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

// legacySummaryMarkers are host structure markers. A summary containing one
// could be split two ways, so it is refused.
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

// legacyEntry is one comment of the trusted account that is part of the
// sequence checks: an automated review, an escalation or any other comment.
type legacyEntry struct {
	comment github.PRComment
	review  *legacyParsedReview
	esc     *legacyParsedEscalation
}

// ParseLegacyReviewPair proves, from the comments of a pull request alone,
// that an automated review of dumb-factory stopped on one technical failure
// and which step was pending. It is pure: it reads no GitHub state, decides no
// eligibility, authorizes nothing and clears no label.
//
// Only comments of the trusted account (login and account type both equal)
// count; comments of anyone else are ignored, so a spoofed template cannot
// complete a pair but cannot hide one either. Every trusted comment that
// begins "## Automated review" must be unedited and match, byte for byte, what
// formatReviewComment or the escalation template of the time would write
// (the parser re-renders its own result and compares), with a final line feed
// optional. A body above legacyMaxBodyBytes, with control characters or
// invalid UTF-8, with a summary that contains a host marker, or with more than
// legacyMaxFindings findings is refused.
//
// The trusted automated comments must be the reviews of rounds 1..R, each at
// a distinct full commit and with one recorded budget M (earlier rounds
// request changes), followed by exactly one escalation of round R/M, and the
// last of them. The trusted account may write no other comment after the
// review of round R. The review of round R must name the current head in full.
// The escalation must be a technical failure that corresponds to the review:
// the coder could not address findings after request_changes, or marking Ready
// failed after approve. Other failures and an exhausted review are refused, as
// is a fix when round R+1 would exceed min(M, ConfiguredMaxRounds). A round
// repeated after a conflict repair, an unknown comment format and a missing
// review comment are refused rather than guessed.
//
// This is evidence of the comments only. Whether the label stands, whether a
// person intervened later and whether the PR may be resumed are separate
// proofs; a nil error authorizes nothing.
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

	// Rounds: strictly consecutive from 1, each on its own head, one budget.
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

// legacyBodyProblem returns fixed wording for a body that must not be parsed at
// all: oversized, not UTF-8 or holding control characters other than line feed
// and tab (so no carriage return either).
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

// sameLegacyBody reports whether got equals the canonical want, ignoring one
// missing final line feed.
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

// parseLegacyReview parses a body that starts with legacyReviewTitle and
// returns a fixed-wording problem when it is not exactly what
// formatReviewComment writes.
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

// parseLegacyFinding parses "- **severity** `file:line` — comment".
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

// parseLegacyEscalation parses an escalation of either template.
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
