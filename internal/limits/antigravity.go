package limits

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"slices"
	"strings"
	"time"

	"dumb-factory/internal/store"
)

const (
	SourceAntigravity = "agy_usage"

	agySignedOut        = "please sign in to view account usage"
	agyPercentPrecision = 1e9
	maxDiagnosticTail   = 64 << 10
)

var agyGroups = []struct{ prefix, group, label string }{
	{"gemini-", "gemini", "Gemini"},
	{"3p-", "claude-gpt", "Claude/GPT"},
}

var agyWindows = map[string]store.LimitWindow{
	"5h":     {Kind: store.LimitWindow5h, DurationSeconds: store.LimitWindow5hSeconds},
	"weekly": {Kind: store.LimitWindowWeekly, DurationSeconds: store.LimitWindowWeeklySeconds},
}

type agyUsage struct {
	Command struct {
		Data struct {
			Groups []struct {
				Buckets []agyBucket `json:"buckets"`
			} `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

type agyBucket struct {
	ID        string     `json:"id"`
	Window    string     `json:"window"`
	Remaining *float64   `json:"remaining_fraction"`
	ResetTime *time.Time `json:"reset_time"`
}

type diagnosticTail struct{ data []byte }

func (t *diagnosticTail) Write(p []byte) (int, error) {
	t.data = append(t.data, p...)
	if excess := len(t.data) - maxDiagnosticTail; excess > 0 {
		t.data = t.data[:copy(t.data, t.data[excess:])]
	}
	return len(p), nil
}

func (t *diagnosticTail) reportsSignedOut() bool {
	return bytes.Contains(bytes.ToLower(t.data), []byte(agySignedOut))
}

func readAntigravity(ctx context.Context, program Program) ([]store.ProviderLimits, Reason) {
	diagnostics := &diagnosticTail{}
	program.stderr = diagnostics
	output, reason := program.output(ctx, "usage", "--json")
	var entries []store.ProviderLimits
	if reason == "" {
		entries, reason = decodeAgyUsage(output)
	}
	if reason != "" && diagnostics.reportsSignedOut() {
		reason = ReasonNotSignedIn
	}
	return entries, reason
}

func decodeAgyUsage(output []byte) ([]store.ProviderLimits, Reason) {
	if len(bytes.TrimSpace(output)) == 0 {
		return nil, ReasonError
	}
	var answer *agyUsage
	if json.Unmarshal(output, &answer) != nil || answer == nil {
		return nil, ReasonMalformed
	}
	return answer.entries()
}

func (u agyUsage) entries() ([]store.ProviderLimits, Reason) {
	var buckets []agyBucket
	for _, group := range u.Command.Data.Groups {
		buckets = append(buckets, group.Buckets...)
	}
	var entries []store.ProviderLimits
	for _, quota := range agyGroups {
		entry := store.ProviderLimits{Group: quota.group, Label: quota.label, Source: SourceAntigravity}
		for _, bucket := range buckets {
			window, known := agyWindows[bucket.Window]
			if !known || !strings.HasPrefix(bucket.ID, quota.prefix) {
				continue
			}
			window, valid := bucket.measure(window)
			if !valid || hasWindow(entry.Windows, window.Kind) {
				return nil, ReasonMalformed
			}
			entry.Windows = append(entry.Windows, window)
		}
		entry.Windows = slices.DeleteFunc(entry.Windows, func(w store.LimitWindow) bool {
			return w.UsedPercent == nil && w.ResetsAt == nil
		})
		if len(entry.Windows) > 0 {
			entries = append(entries, entry)
		}
	}
	if len(entries) == 0 {
		return nil, ReasonUnsupported
	}
	return entries, ""
}

func (b agyBucket) measure(window store.LimitWindow) (store.LimitWindow, bool) {
	if remaining := b.Remaining; remaining != nil {
		if *remaining < 0 || *remaining > 1 {
			return window, false
		}
		used := math.Round((1-*remaining)*100*agyPercentPrecision) / agyPercentPrecision
		window.UsedPercent = &used
	}
	if b.ResetTime != nil && b.ResetTime.Unix() > 0 {
		if b.ResetTime.Unix() > maxResetUnixSeconds {
			return window, false
		}
		reset := b.ResetTime.UTC()
		window.ResetsAt = &reset
	}
	return window, true
}
