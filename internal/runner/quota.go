package runner

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	_ "time/tzdata"
)

const QuotaReasonUsageLimit = "usage_limit"

const (
	maxResetHorizon = 8 * 24 * time.Hour
	resetGrace      = 5 * time.Minute
	resetSettle     = time.Minute
	dstSlack        = 2 * time.Hour
)

type QuotaError struct {
	Provider   string
	Role       string
	Model      string
	Reason     string
	ResetAt    time.Time
	ObservedAt time.Time
	LogFile    string
	Unreaped   bool
}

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

func (e *QuotaError) ResetKnown() bool { return !e.ResetAt.IsZero() }

func AsQuotaError(err error) (*QuotaError, bool) {
	var qe *QuotaError
	if errors.As(err, &qe) {
		return qe, true
	}
	return nil, false
}

type quotaSignal struct {
	rejected bool
	resetAt  time.Time
}

type quotaSignaler interface {
	quotaSignal() quotaSignal
}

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

func detectQuota(provider, role string, run *harnessRun, now time.Time) *QuotaError {
	if run == nil {
		return nil
	}
	var resetAt time.Time
	var ok bool
	switch provider {
	case ProviderClaude:
		if run.outputErr == nil {
			resetAt, ok = detectClaudeQuota(run.output, run.quota, now)
		}
	case ProviderAntigravity:
		resetAt, ok = detectAgyQuota(run.stderr, run.runErr, now)
	}
	if !ok {
		return nil
	}
	return &QuotaError{Provider: provider, Role: role, Reason: QuotaReasonUsageLimit, ResetAt: resetAt, ObservedAt: now, Unreaped: errors.Is(run.runErr, exec.ErrWaitDelay) || run.drainIncomplete}
}

const agyErrorPrefix = "AGY_ERROR:"

var agyResetClause = regexp.MustCompile(`(?i)\bresets in ((?:\d+(?:\.\d+)?(?:h|ms|m|s))+)\.?(?:\s|$)`)

func detectAgyQuota(stderr []byte, runErr error, now time.Time) (time.Time, bool) {
	var exit *exec.ExitError
	if !errors.As(runErr, &exit) || exit.ExitCode() <= 0 {
		return time.Time{}, false
	}
	stderr = bytes.TrimSpace(stderr)
	lastLine := stderr[bytes.LastIndexByte(stderr, '\n')+1:]
	raw, found := bytes.CutPrefix(lastLine, []byte(agyErrorPrefix))
	if !found {
		return time.Time{}, false
	}
	var failure struct {
		Message string `json:"short_error"`
		Status  string `json:"status"`
		Code    int    `json:"error_code"`
	}
	if json.Unmarshal(raw, &failure) != nil || failure.Code != 429 || failure.Status != "RESOURCE_EXHAUSTED" {
		return time.Time{}, false
	}
	return parseAgyReset(failure.Message, now), true
}

func parseAgyReset(message string, now time.Time) time.Time {
	clause := agyResetClause.FindStringSubmatch(message)
	if clause == nil {
		return time.Time{}
	}
	wait, err := time.ParseDuration(clause[1])
	if err != nil {
		return time.Time{}
	}
	resetAt, _ := credibleDeadline(now.Add(wait), now)
	return resetAt
}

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
	claudeEpochLimit  = regexp.MustCompile(`^Claude AI usage limit reached\|(\d{9,11})$`)
	claudeLimitPrefix = regexp.MustCompile(`(?i)^(?:you(?:'|’)ve hit your (?:(?:\d+-hour|five-hour|weekly|daily|session|usage|opus|sonnet)\s+)*limit|(?:\d+-hour|five-hour|weekly|daily|session|opus weekly|sonnet weekly|claude(?: ai)? usage)\s+limit reached)\b`)
	claudeResetClause = regexp.MustCompile(`(?i)^\s*[·∙•|,.:–-]?\s*resets?\s+(?:at\s+)?([^()]+?)\s*(?:\(([^()]+)\))?\s*\.?$`)
	claudeResetSpec   = regexp.MustCompile(`(?i)^(?:([a-z]{3,9})\.?\s+(\d{1,2})(?:\s*,\s*|\s+at\s+|\s+))?(\d{1,2})(?::(\d{2}))?\s*([ap])?\.?(m\.?)?$`)
)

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
	for _, year := range []int{local.Year() - 1, local.Year(), local.Year() + 1} {
		if t, done, ok := resolveReset(year, month, day, hour, minute, loc, now); done {
			return t, ok
		}
	}
	return time.Time{}, false
}

func nextDailyReset(local time.Time, hour, minute int, loc *time.Location, now time.Time) (time.Time, bool) {
	for days := -1; days <= 1; days++ {
		d := local.AddDate(0, 0, days)
		if t, done, ok := resolveReset(d.Year(), d.Month(), d.Day(), hour, minute, loc, now); done {
			return t, ok
		}
	}
	return time.Time{}, false
}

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
