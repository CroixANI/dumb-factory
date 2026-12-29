package runner

import (
	"context"
	_ "embed"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

//go:embed testdata/claude-rate-limits.jsonl
var claudeRateLimitsJSONL string

func limitWindow(length time.Duration, used *float64, reset *time.Time) LimitWindow {
	return LimitWindow{Length: length, UsedPercent: used, ResetsAt: reset}
}

func unixUTC(seconds int64) *time.Time { return ptr(time.Unix(seconds, 0).UTC()) }

func rateLimitEvent(windows string) string {
	return `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","unifiedWindows":` + windows + `}}`
}

func TestDecodeClaudeLimits(t *testing.T) {
	fiveHourReset, weeklyReset := unixUTC(1798175400), unixUTC(1798160400)
	for _, tc := range []struct {
		name, windows string
		want          []LimitWindow
	}{
		{"both windows", `{"five_hour":{"utilization":0.15,"resetsAt":1798175400},"seven_day":{"utilization":0.07,"resetsAt":1798160400}}`,
			[]LimitWindow{limitWindow(LimitLength5h, ptr(15.0), fiveHourReset), limitWindow(LimitLengthWeekly, ptr(7.0), weeklyReset)}},
		{"measured zero", `{"five_hour":{"utilization":0,"resetsAt":1798175400}}`,
			[]LimitWindow{limitWindow(LimitLength5h, ptr(0.0), fiveHourReset)}},
		{"fully used", `{"five_hour":{"utilization":1,"resetsAt":1798175400}}`,
			[]LimitWindow{limitWindow(LimitLength5h, ptr(100.0), fiveHourReset)}},
		{"above the limit", `{"five_hour":{"utilization":1.01,"resetsAt":1798175400}}`,
			[]LimitWindow{limitWindow(LimitLength5h, ptr(100.0), fiveHourReset)}},
		{"twice the limit", `{"five_hour":{"utilization":2,"resetsAt":1798175400}}`,
			[]LimitWindow{limitWindow(LimitLength5h, ptr(100.0), fiveHourReset)}},
		{"no five-hour window", `{"seven_day":{"utilization":0.07,"resetsAt":1798160400}}`,
			[]LimitWindow{limitWindow(LimitLengthWeekly, ptr(7.0), weeklyReset)}},
		{"null five-hour window", `{"five_hour":null,"seven_day":{"utilization":0.07,"resetsAt":1798160400}}`,
			[]LimitWindow{limitWindow(LimitLengthWeekly, ptr(7.0), weeklyReset)}},
		{"no five-hour share", `{"five_hour":{"resetsAt":1798175400},"seven_day":{"utilization":0.07,"resetsAt":1798160400}}`,
			[]LimitWindow{limitWindow(LimitLength5h, nil, fiveHourReset), limitWindow(LimitLengthWeekly, ptr(7.0), weeklyReset)}},
		{"no reset", `{"five_hour":{"utilization":0.5}}`, []LimitWindow{limitWindow(LimitLength5h, ptr(50.0), nil)}},
		{"zero reset", `{"five_hour":{"utilization":0.5,"resetsAt":0}}`, []LimitWindow{limitWindow(LimitLength5h, ptr(50.0), nil)}},
		{"unknown window", `{"five_hour":{"utilization":0.5},"one_day":{"utilization":"high"}}`, []LimitWindow{limitWindow(LimitLength5h, ptr(50.0), nil)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := decodeClaudeLimits([]byte(rateLimitEvent(tc.windows)))
			if !ok || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("windows = %+v, %v, want %+v", got, ok, tc.want)
			}
		})
	}
}

var malformedLimitEvents = map[string]string{
	"no information":            `{"type":"rate_limit_event"}`,
	"null information":          `{"type":"rate_limit_event","rate_limit_info":null}`,
	"text information":          `{"type":"rate_limit_event","rate_limit_info":"allowed"}`,
	"no windows":                `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","resetsAt":1798175400}}`,
	"empty windows":             rateLimitEvent(`{}`),
	"window list":               rateLimitEvent(`[{"utilization":0.5}]`),
	"only unknown windows":      rateLimitEvent(`{"one_day":{"utilization":0.5}}`),
	"no share in any window":    rateLimitEvent(`{"five_hour":{"resetsAt":1798175400},"seven_day":{}}`),
	"text share":                rateLimitEvent(`{"five_hour":{"utilization":"0.5"},"seven_day":{"utilization":0.07}}`),
	"negative share":            rateLimitEvent(`{"five_hour":{"utilization":-0.5},"seven_day":{"utilization":0.07}}`),
	"more than twice the limit": rateLimitEvent(`{"five_hour":{"utilization":2.01},"seven_day":{"utilization":0.07}}`),
	"percentage":                rateLimitEvent(`{"five_hour":{"utilization":15},"seven_day":{"utilization":0.07}}`),
	"share out of float range":  rateLimitEvent(`{"five_hour":{"utilization":1e999}}`),
	"text reset":                rateLimitEvent(`{"five_hour":{"utilization":0.5,"resetsAt":"2026-12-26T12:00:00Z"}}`),
	"negative reset":            rateLimitEvent(`{"five_hour":{"utilization":0.5,"resetsAt":-1}}`),
	"reset in milliseconds":     rateLimitEvent(`{"five_hour":{"utilization":0.5,"resetsAt":1798175400000}}`),
}

func TestMalformedClaudeLimitsRecordNothing(t *testing.T) {
	result := claudeResult("", approvePayload)
	for name, event := range malformedLimitEvents {
		t.Run(name, func(t *testing.T) {
			var readings []LimitReading
			dec := &claudeDecoder{onLimits: func(r LimitReading) { readings = append(readings, r) }}
			res, err := parseStream(dec, event+"\n"+result+"\n", ParseReviewOutput)
			if err != nil || res.Verdict != VerdictApprove {
				t.Fatalf("result = %+v, %v", res, err)
			}
			if len(readings) != 0 {
				t.Errorf("readings = %+v, want none", readings)
			}
		})
	}
}

func TestClaudeRunsReportLimits(t *testing.T) {
	for _, role := range []string{"coder", "reviewer"} {
		t.Run(role, func(t *testing.T) {
			dir := t.TempDir()
			binary := writeFakeBinary(t, dir, "claude", "claude-stream", claudeRateLimitsJSONL)
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			var readings []LimitReading
			record := func(r LimitReading) { readings = append(readings, r) }
			before := time.Now()
			var err error
			if role == "coder" {
				c := &SubprocessCoder{Binary: binary, LogDir: filepath.Join(dir, "logs"), Logger: logger, SuppressStderr: true, OnLimits: record}
				_, err = c.Run(context.Background(), "p", dir)
			} else {
				r := &SubprocessReviewer{Binary: binary, LogDir: filepath.Join(dir, "logs"), Logger: logger, SuppressStderr: true, OnLimits: record}
				_, err = r.Review(context.Background(), "p", dir)
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(readings) != 2 {
				t.Fatalf("readings = %+v, want one per event", readings)
			}
			for _, r := range readings {
				if r.Provider != ProviderClaude || r.Source != LimitSourceClaudeStream || r.ObservedAt.Before(before) || r.ObservedAt.After(time.Now()) {
					t.Errorf("reading = %+v", r)
				}
			}
			if w := readings[0].Windows; len(w) != 2 || *w[0].UsedPercent != 15 || *w[1].UsedPercent != 7 {
				t.Errorf("first reading = %+v", w)
			}
			if w := readings[1].Windows; len(w) != 1 || w[0].Length != LimitLengthWeekly || *w[0].UsedPercent != 8 {
				t.Errorf("reading without a five-hour window = %+v", w)
			}
		})
	}
}

func TestLimitsDoNotChangeQuotaDetection(t *testing.T) {
	reset := time.Now().Add(2 * time.Hour).Unix()
	limit := `{"type":"result","subtype":"success","is_error":true,"session_id":"s1","result":"You've hit your 5-hour limit"}`
	for _, tc := range []struct {
		name, role, windows string
		readings            int
	}{
		{"coder above the limit", "coder", fmt.Sprintf(`{"five_hour":{"utilization":1.01,"resetsAt":%d}}`, reset+60), 1},
		{"reviewer above the limit", "reviewer", fmt.Sprintf(`{"five_hour":{"utilization":1.01,"resetsAt":%d}}`, reset+60), 1},
		{"malformed window", "coder", `{"five_hour":{"utilization":"full"}}`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var readings []LimitReading
			event := fmt.Sprintf(`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":%d,"unifiedWindows":%s}}`, reset, tc.windows)
			_, err := failedAgentRun{role: tc.role, mode: "claude-stream-failed", output: event + "\n" + limit + "\n", ctx: context.Background(),
				limits: func(r LimitReading) { readings = append(readings, r) }}.run(t)
			quota, ok := AsQuotaError(err)
			if !ok || quota.ResetAt.Unix() != reset {
				t.Fatalf("error = %v, want a quota error with the reset of the rejection", err)
			}
			if len(readings) != tc.readings {
				t.Fatalf("readings = %+v, want %d", readings, tc.readings)
			}
			for _, r := range readings {
				if len(r.Windows) != 1 || *r.Windows[0].UsedPercent != 100 {
					t.Errorf("windows = %+v, want a full five-hour window", r.Windows)
				}
			}
		})
	}
	t.Run("full window without a rejection", func(t *testing.T) {
		var readings int
		dec := &claudeDecoder{onLimits: func(LimitReading) { readings++ }}
		dec.line([]byte(rateLimitEvent(`{"five_hour":{"utilization":1}}`)))
		if dec.quotaSignal() != (quotaSignal{}) || readings != 1 {
			t.Errorf("signal = %+v after %d readings", dec.quotaSignal(), readings)
		}
	})
}

func TestOtherProvidersReportNoLimits(t *testing.T) {
	for _, provider := range []string{ProviderCodex, ProviderAntigravity} {
		dec := newStreamDecoder(&harnessInvocation{provider: provider}, nil, func(r LimitReading) { t.Errorf("%s reported %+v", provider, r) }, nil)
		for _, line := range strings.Split(strings.TrimSpace(claudeRateLimitsJSONL), "\n") {
			dec.line([]byte(line))
		}
	}
}
