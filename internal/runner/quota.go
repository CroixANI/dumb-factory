package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	// Embed the IANA time zone database so named reset zones resolve the
	// same way on every platform, including hosts without zoneinfo files.
	_ "time/tzdata"
)

// QuotaReasonUsageLimit is the reason category for a provider usage or
// subscription limit.
const QuotaReasonUsageLimit = "usage_limit"

// Reset time plausibility bounds.
const (
	// maxResetHorizon bounds how far ahead a reported reset may lie. The
	// longest known window is weekly; anything later is treated as unknown.
	maxResetHorizon = 8 * 24 * time.Hour
	// resetGrace tolerates clock skew around the reset minute: a reset that
	// passed less than resetGrace ago counts as reached, not as tomorrow's.
	resetGrace = 5 * time.Minute
	// resetSettle is the short delay used for a reset that was just reached.
	resetSettle = time.Minute
	// dstSlack is the largest wall clock shift a DST transition can cause. A
	// nonexistent or ambiguous candidate earlier than this is safely past.
	dstSlack = 2 * time.Hour
)

// QuotaError reports a verified harness quota failure. It is returned by
// SubprocessCoder.Run and SubprocessReviewer.Review in place of the generic
// exit or parse error. It never carries raw harness output or prompts; those
// stay in the private run transcript.
type QuotaError struct {
	// Provider is the canonical harness provider ("claude").
	Provider string
	// Role is "coder" or "reviewer".
	Role string
	// Reason is the failure category, currently QuotaReasonUsageLimit.
	Reason string
	// ResetAt is when the provider reported the quota resets. The zero value
	// means the reset time is unknown or not credible.
	ResetAt time.Time
	// ObservedAt is when the failure was observed.
	ObservedAt time.Time
	// LogFile is the private transcript path, when one was written.
	LogFile string
	// Unreaped reports that the harness process exited but a child still held
	// its output pipes after the wait delay (whatever the exit status), so
	// something may still be running in the working directory. A caller must
	// not reuse or remove it.
	Unreaped bool
}

// Error implements error without exposing provider output.
func (e *QuotaError) Error() string {
	reset := "reset unknown"
	if e.ResetKnown() {
		reset = "resets " + e.ResetAt.UTC().Format(time.RFC3339)
	}
	msg := fmt.Sprintf("%s %s quota reached (%s, %s)", e.Provider, e.Role, e.Reason, reset)
	if e.LogFile != "" {
		msg += " (log=" + e.LogFile + ")"
	}
	return msg
}

// ResetKnown reports whether ResetAt holds a credible reset time.
func (e *QuotaError) ResetKnown() bool { return !e.ResetAt.IsZero() }

// AsQuotaError returns the QuotaError in err's chain, if any.
func AsQuotaError(err error) (*QuotaError, bool) {
	var qe *QuotaError
	if errors.As(err, &qe) {
		return qe, true
	}
	return nil, false
}

// quotaSignal holds machine-readable rate limit data observed in a harness
// stream. It is only a hint: it never classifies a run on its own.
type quotaSignal struct {
	rejected bool
	resetAt  time.Time // zero when not reported
}

// quotaSignaler is implemented by stream decoders that observe
// machine-readable rate limit records.
type quotaSignaler interface {
	quotaSignal() quotaSignal
}

// decodeClaudeRateLimit reads a Claude `rate_limit_event` record. Only a
// rejected status is kept; allowed and warning statuses are informational.
func decodeClaudeRateLimit(b []byte) (quotaSignal, bool) {
	var ev struct {
		Info *struct {
			Status   string          `json:"status"`
			ResetsAt json.RawMessage `json:"resetsAt"`
		} `json:"rate_limit_info"`
	}
	if json.Unmarshal(b, &ev) != nil || ev.Info == nil || !strings.EqualFold(strings.TrimSpace(ev.Info.Status), "rejected") {
		return quotaSignal{}, false
	}
	sig := quotaSignal{rejected: true}
	if secs := optionalCount(ev.Info.ResetsAt); secs != nil && *secs > 0 {
		sig.resetAt = time.Unix(*secs, 0)
	}
	return sig, true
}

// detectQuota classifies a finished harness run as a verified quota failure.
// It runs before generic exit and parse handling. Only provider-specific,
// anchored diagnostics in a confirmed failure count: successful output, model
// text in intermediate records and unrelated errors (for example GitHub API
// throttling reported by the model) never match. Providers without captured
// or documented fixtures (antigravity, codex) are not classified yet.
func detectQuota(provider, role string, run *harnessRun, now time.Time) *QuotaError {
	if run == nil || run.outputErr != nil {
		return nil
	}
	switch provider {
	case ProviderClaude:
		resetAt, ok := detectClaudeQuota(run.output, run.quota, now)
		if !ok {
			return nil
		}
		return &QuotaError{Provider: provider, Role: role, Reason: QuotaReasonUsageLimit, ResetAt: resetAt, ObservedAt: now, Unreaped: errors.Is(run.runErr, exec.ErrWaitDelay) || run.drainIncomplete}
	default:
		return nil
	}
}

// detectClaudeQuota inspects the terminal Claude result envelope. The
// envelope must report is_error=true; its subtype is ignored because Claude
// reports usage limits with subtype "success". The result text must start
// with a known limit message, or the stream must have carried a rejected
// rate_limit_event. Machine-readable reset times are preferred.
func detectClaudeQuota(payload []byte, sig quotaSignal, now time.Time) (time.Time, bool) {
	trimmed := strings.TrimSpace(string(payload))
	idx := strings.Index(trimmed, "{")
	if idx < 0 {
		return time.Time{}, false
	}
	var top map[string]json.RawMessage
	if json.NewDecoder(strings.NewReader(trimmed[idx:])).Decode(&top) != nil {
		return time.Time{}, false
	}
	var env agentEnvelope
	if decodeEnvelope(top, &env) != nil || !env.IsError || env.Type != "result" {
		return time.Time{}, false
	}
	textReset, matched := parseClaudeLimitMessage(env.Result, now)
	if !matched && !sig.rejected {
		return time.Time{}, false
	}
	if sig.rejected && !sig.resetAt.IsZero() {
		if t, ok := credibleDeadline(sig.resetAt, now); ok {
			return t, true
		}
	}
	return textReset, true
}

var (
	// claudeEpochLimit matches the legacy "Claude AI usage limit reached|<unix seconds>".
	claudeEpochLimit = regexp.MustCompile(`^Claude AI usage limit reached\|(\d{9,11})$`)
	// claudeLimitPrefix matches the start of current Claude limit messages,
	// e.g. "You've hit your 5-hour limit" or "Weekly limit reached".
	claudeLimitPrefix = regexp.MustCompile(`(?i)^(?:you(?:'|’)ve hit your (?:(?:\d+-hour|five-hour|weekly|daily|session|usage|opus|sonnet)\s+)*limit|(?:\d+-hour|five-hour|weekly|daily|session|opus weekly|sonnet weekly|claude(?: ai)? usage)\s+limit reached)\b`)
	// claudeResetClause extracts the reset spec and optional zone that follow
	// the limit message, e.g. " · resets 12:20am (Europe/Warsaw)".
	claudeResetClause = regexp.MustCompile(`(?i)^\s*[·∙•|,.:–-]?\s*resets?\s+(?:at\s+)?([^()]+?)\s*(?:\(([^()]+)\))?\s*\.?$`)
	// claudeResetSpec matches "3pm", "12:20am", "15:00", "Dec 17, 3pm" or
	// "Dec 17 at 3:05 PM".
	claudeResetSpec = regexp.MustCompile(`(?i)^(?:([a-z]{3,9})\.?\s+(\d{1,2})(?:\s*,\s*|\s+at\s+|\s+))?(\d{1,2})(?::(\d{2}))?\s*([ap])?\.?(m\.?)?$`)
)

// parseClaudeLimitMessage reports whether text is a Claude limit message and
// returns the parsed reset time, or the zero time when it is missing or not
// credible.
func parseClaudeLimitMessage(text string, now time.Time) (time.Time, bool) {
	text = strings.TrimSpace(text)
	if m := claudeEpochLimit.FindStringSubmatch(text); m != nil {
		secs, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil {
			return time.Time{}, true
		}
		t, _ := credibleDeadline(time.Unix(secs, 0), now)
		return t, true
	}
	loc := claudeLimitPrefix.FindStringIndex(text)
	if loc == nil {
		return time.Time{}, false
	}
	clause := claudeResetClause.FindStringSubmatch(text[loc[1]:])
	if clause == nil {
		return time.Time{}, true
	}
	t, _ := parseClaudeReset(clause[1], clause[2], now)
	return t, true
}

// parseClaudeReset resolves a Claude reset spec in the named IANA zone to the
// next credible occurrence after now. A missing or invalid zone, an
// ambiguous or nonexistent local time (DST transitions) and implausible dates
// yield ok=false.
func parseClaudeReset(spec, zone string, now time.Time) (time.Time, bool) {
	zone = strings.TrimSpace(zone)
	if zone == "" || zone == "Local" {
		return time.Time{}, false
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return time.Time{}, false
	}
	m := claudeResetSpec.FindStringSubmatch(strings.TrimSpace(spec))
	if m == nil {
		return time.Time{}, false
	}
	hour, minute, ok := parseClock(m[3], m[4], m[5], m[6])
	if !ok {
		return time.Time{}, false
	}
	local := now.In(loc)
	if m[1] == "" {
		return nextDailyReset(local, hour, minute, loc, now)
	}
	month, ok := parseMonth(m[1])
	if !ok {
		return time.Time{}, false
	}
	day, err := strconv.Atoi(m[2])
	if err != nil {
		return time.Time{}, false
	}
	// The previous year catches "Dec 31 11:59pm" observed just after the new
	// year within resetGrace.
	for _, year := range []int{local.Year() - 1, local.Year(), local.Year() + 1} {
		if t, done, ok := resolveReset(year, month, day, hour, minute, loc, now); done {
			return t, ok
		}
	}
	return time.Time{}, false
}

// nextDailyReset returns the next occurrence of hour:minute in loc. A time
// that passed within resetGrace counts as reached rather than tomorrow's, so
// skew at the reset minute (including across midnight) never schedules a
// day-long delay.
func nextDailyReset(local time.Time, hour, minute int, loc *time.Location, now time.Time) (time.Time, bool) {
	for days := -1; days <= 1; days++ {
		d := local.AddDate(0, 0, days)
		if t, done, ok := resolveReset(d.Year(), d.Month(), d.Day(), hour, minute, loc, now); done {
			return t, ok
		}
	}
	return time.Time{}, false
}

// resolveReset evaluates the candidate reset at the given local date and
// clock. done=false means the candidate is clearly in the past and the caller
// should try the next date. A candidate that is nonexistent, ambiguous or an
// invalid date is skipped only when it lies in the past even allowing for a
// DST shift; otherwise it resolves to an unknown deadline (done=true,
// ok=false).
func resolveReset(year int, month time.Month, day, hour, minute int, loc *time.Location, now time.Time) (t time.Time, done, ok bool) {
	t, exact := exactLocalTime(year, month, day, hour, minute, loc)
	if !exact {
		approx := time.Date(year, month, day, hour, minute, 0, 0, loc)
		if approx.Before(now.Add(-resetGrace - dstSlack)) {
			return time.Time{}, false, false
		}
		return time.Time{}, true, false
	}
	if t.Before(now.Add(-resetGrace)) {
		return time.Time{}, false, false
	}
	t, ok = credibleDeadline(t, now)
	return t, true, ok
}

// credibleDeadline validates a reset time against now. Stale times (more
// than resetGrace in the past) and times beyond maxResetHorizon are not
// credible. A reset reached within resetGrace (or exactly now) yields
// now+resetSettle.
func credibleDeadline(t, now time.Time) (time.Time, bool) {
	switch {
	case t.Before(now.Add(-resetGrace)), t.After(now.Add(maxResetHorizon)):
		return time.Time{}, false
	case !t.After(now):
		return now.Add(resetSettle), true
	default:
		return t, true
	}
}

// exactLocalTime builds the wall clock time in loc, rejecting dates that
// normalize (e.g. February 30), times skipped by a DST gap and times that
// occur twice when clocks fall back.
func exactLocalTime(year int, month time.Month, day, hour, minute int, loc *time.Location) (time.Time, bool) {
	t := time.Date(year, month, day, hour, minute, 0, 0, loc)
	if t.Year() != year || t.Month() != month || t.Day() != day || t.Hour() != hour || t.Minute() != minute {
		return time.Time{}, false
	}
	for _, shift := range []time.Duration{30 * time.Minute, time.Hour, 2 * time.Hour} {
		for _, other := range []time.Time{t.Add(-shift), t.Add(shift)} {
			o := other.In(loc)
			if o.Year() == year && o.Month() == month && o.Day() == day && o.Hour() == hour && o.Minute() == minute {
				return time.Time{}, false
			}
		}
	}
	return t, true
}

// parseClock converts hour, minute and an optional am/pm marker to a 24-hour
// clock. Without a marker the time must be HH:MM in 24-hour form.
func parseClock(h, m, ampm, suffix string) (int, int, bool) {
	hour, err := strconv.Atoi(h)
	if err != nil {
		return 0, 0, false
	}
	minute := 0
	if m != "" {
		if minute, err = strconv.Atoi(m); err != nil || minute > 59 {
			return 0, 0, false
		}
	}
	switch {
	case ampm == "" && suffix != "":
		return 0, 0, false
	case ampm == "":
		if m == "" || hour > 23 {
			return 0, 0, false
		}
		return hour, minute, true
	case hour < 1 || hour > 12:
		return 0, 0, false
	}
	hour %= 12
	if strings.EqualFold(ampm, "p") {
		hour += 12
	}
	return hour, minute, true
}

// parseMonth maps an English month name or abbreviation to a time.Month.
func parseMonth(s string) (time.Month, bool) {
	s = strings.ToLower(s)
	for m := time.January; m <= time.December; m++ {
		name := strings.ToLower(m.String())
		if s == name || (len(s) >= 3 && strings.HasPrefix(name, s)) {
			return m, true
		}
	}
	return 0, false
}
