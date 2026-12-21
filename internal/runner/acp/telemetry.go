package acp

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"

	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

// Report contains the measurements collected during one invocation of Review.
type Report struct {
	Attempt store.ACPAttempt
	Metrics runner.Metrics
	Model   string
}

var label = regexp.MustCompile(`^[a-zA-Z0-9._:+-]{1,128}$`)

func metricLabel(s string) string {
	if label.MatchString(s) {
		return s
	}
	return ""
}

// IDs are opaque provider data. Hash them for correlation without recording paths.
func correlationID(s string) string {
	if s == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

type usage struct {
	InputTokens, OutputTokens, CachedReadTokens, CachedWriteTokens, ThoughtTokens, TotalTokens json.RawMessage
}

func updateCount(dst **int64, raw json.RawMessage) {
	if len(raw) == 0 {
		return
	}
	var n *int64
	if json.Unmarshal(raw, &n) == nil && n != nil && *n >= 0 {
		*dst = n
	}
}

// Provider usage is cumulative within this turn. Replace individual reported
// counters; never add snapshots or infer spend from context occupancy.
func (r *Report) usage(u usage) {
	updateCount(&r.Metrics.InputTokens, u.InputTokens)
	updateCount(&r.Metrics.OutputTokens, u.OutputTokens)
	updateCount(&r.Attempt.CachedReadTokens, u.CachedReadTokens)
	updateCount(&r.Attempt.CachedWriteTokens, u.CachedWriteTokens)
	updateCount(&r.Attempt.ThoughtTokens, u.ThoughtTokens)
	updateCount(&r.Attempt.TotalTokens, u.TotalTokens)
}

type cost struct {
	Amount   *float64
	Currency string
}

func (r *Report) cost(c cost) {
	if c.Currency == "USD" && c.Amount != nil && *c.Amount >= 0 {
		r.Metrics.CostUSD = c.Amount
	}
}
