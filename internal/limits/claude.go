package limits

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"time"

	"dumb-factory/internal/store"
)

const (
	SourceClaude = "claude_usage"

	claudeResultRecord  = "result"
	claudeSuccess       = "success"
	claudeSessionWindow = "session"
	claudeWeeklyWindow  = "weekly_all"
)

var claudeUsageArgs = []string{
	"-p", "/usage",
	"--output-format", "stream-json", "--verbose",
	"--no-session-persistence",
	"--tools", "",
	"--strict-mcp-config",
	"--max-budget-usd", "0.01",
	"--safe-mode",
}

type claudeRecord struct {
	Type   string             `json:"type"`
	Report *claudeUsageReport `json:"usage_report"`
}

type claudeResult struct {
	Subtype string   `json:"subtype"`
	IsError *bool    `json:"is_error"`
	Turns   *float64 `json:"num_turns"`
	CostUSD *float64 `json:"total_cost_usd"`
}

func (r claudeResult) succeededWithoutModel() bool {
	return r.Subtype == claudeSuccess && r.IsError != nil && !*r.IsError &&
		r.Turns != nil && *r.Turns == 0 && r.CostUSD != nil && *r.CostUSD == 0
}

type claudeUsageReport struct {
	RateLimits struct {
		Limits []claudeLimit `json:"limits"`
	} `json:"rate_limits"`
}

type claudeLimit struct {
	Kind     string          `json:"kind"`
	Percent  json.RawMessage `json:"percent"`
	ResetsAt json.RawMessage `json:"resets_at"`
}

func readClaude(ctx context.Context, program Program) ([]store.ProviderLimits, Reason) {
	var report *claudeUsageReport
	reason := program.converse(ctx, func(in io.Writer, out io.Reader) (reason Reason) {
		if input, ok := in.(io.Closer); !ok || input.Close() != nil {
			return ReasonError
		}
		report, reason = decodeClaudeUsage(out)
		return reason
	}, claudeUsageArgs...)
	if reason != "" {
		return nil, reason
	}
	return report.entries()
}

func decodeClaudeUsage(out io.Reader) (*claudeUsageReport, Reason) {
	var report *claudeUsageReport
	answered := false
	lines := outputLines(out)
	for lines.Scan() {
		if len(bytes.TrimSpace(lines.Bytes())) == 0 {
			continue
		}
		var record claudeRecord
		if json.Unmarshal(lines.Bytes(), &record) != nil {
			return nil, ReasonMalformed
		}
		if record.Report != nil {
			report = record.Report
		}
		if record.Type != claudeResultRecord {
			continue
		}
		var result claudeResult
		if json.Unmarshal(lines.Bytes(), &result) != nil {
			return nil, ReasonMalformed
		}
		if !result.succeededWithoutModel() {
			return nil, ReasonError
		}
		answered = true
	}
	switch {
	case lines.Err() != nil || !answered:
		return nil, ReasonError
	case report == nil:
		return nil, ReasonUnsupported
	}
	return report, ""
}

func (r *claudeUsageReport) entries() ([]store.ProviderLimits, Reason) {
	entry := store.ProviderLimits{Source: SourceClaude}
	measured := false
	for _, limit := range r.RateLimits.Limits {
		var window store.LimitWindow
		switch limit.Kind {
		case claudeSessionWindow:
			window.Kind, window.DurationSeconds = store.LimitWindow5h, store.LimitWindow5hSeconds
		case claudeWeeklyWindow:
			window.Kind, window.DurationSeconds = store.LimitWindowWeekly, store.LimitWindowWeeklySeconds
		default:
			continue
		}
		if hasWindow(entry.Windows, window.Kind) || !limit.measure(&window) {
			return nil, ReasonMalformed
		}
		entry.Windows = append(entry.Windows, window)
		measured = measured || window.UsedPercent != nil
	}
	if !measured {
		return nil, ReasonUnsupported
	}
	return []store.ProviderLimits{entry}, ""
}

func (l claudeLimit) measure(window *store.LimitWindow) (valid bool) {
	var percent *float64
	var reset *time.Time
	if len(l.Percent) > 0 && json.Unmarshal(l.Percent, &percent) != nil {
		return false
	}
	if len(l.ResetsAt) > 0 && json.Unmarshal(l.ResetsAt, &reset) != nil {
		return false
	}
	if percent != nil && (*percent < 0 || *percent > 100) {
		return false
	}
	window.UsedPercent = percent
	if reset != nil && reset.Unix() != 0 {
		if reset.Unix() < 0 || reset.Unix() > maxResetUnixSeconds {
			return false
		}
		utc := reset.UTC()
		window.ResetsAt = &utc
	}
	return true
}
