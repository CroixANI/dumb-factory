package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func readClaudeTotalsFixture(t *testing.T, name string) (SessionLogUsage, error) {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", "claude-totals", name))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	return ReadClaudeSessionUsage(f)
}

func mustReadClaudeTotalsFixture(t *testing.T, name string) SessionLogUsage {
	t.Helper()
	got, err := readClaudeTotalsFixture(t, name)
	if err != nil {
		t.Fatalf("ReadClaudeSessionUsage(%s): %v", name, err)
	}
	return got
}

func assertClaudeUsage(t *testing.T, got SessionLogUsage, want SessionLogUsage) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("usage = %s\nwant %s", describeSessionLogUsage(got), describeSessionLogUsage(want))
	}
	record := SessionRecord{
		Version:         SessionRecordVersion,
		Provider:        SessionProviderClaude,
		SessionID:       "synthetic-session",
		Category:        "coding",
		RecordedAt:      time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC),
		Partial:         got.Partial,
		ApproximateDays: got.ApproximateDays,
		Usage:           got.Usage,
	}
	if _, err := EncodeSessionRecord(record); err != nil {
		t.Fatalf("EncodeSessionRecord: %v", err)
	}
}

func describeSessionLogUsage(u SessionLogUsage) string {
	entries := []string{fmt.Sprintf("partial=%t approximate=%t", u.Partial, u.ApproximateDays)}
	for _, entry := range u.Usage {
		values := []string{entry.Day, entry.Model}
		for _, count := range entry.counts() {
			values = append(values, describeOptional(count))
		}
		values = append(values, describeOptional(entry.CostUSD))
		entries = append(entries, strings.Join(values, " "))
	}
	return strings.Join(entries, "; ")
}

func describeOptional[T int64 | float64](value *T) string {
	if value == nil {
		return "-"
	}
	return fmt.Sprint(*value)
}

func TestClaudeTotalsSplitByModelAndUTCDay(t *testing.T) {
	got := mustReadClaudeTotalsFixture(t, "two-days.jsonl")
	assertClaudeUsage(t, got, SessionLogUsage{Usage: []SessionUsage{
		{Day: "2026-12-31", Model: "claude-opus-5-5", SessionTokens: claudeSessionTokens(240, 50, 200, 30), CostUSD: sessionCost(3)},
		{Day: "2027-01-01", Model: "claude-haiku-5-5", SessionTokens: claudeSessionTokens(53, 7, 40, 8), CostUSD: sessionCost(0.25)},
		{Day: "2027-01-01", Model: "claude-opus-5-5", SessionTokens: claudeSessionTokens(210, 30, 200, 0), CostUSD: sessionCost(2)},
	}})
}

func TestClaudeTotalsCountCacheCategoriesOnceInInput(t *testing.T) {
	log := `{"type":"user","timestamp":"2027-01-01T09:00:00Z"}` + "\n" +
		`{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":10,"outputTokens":4,"cacheReadInputTokens":200,"cacheCreationInputTokens":30,"costUSD":0.5}}}` + "\n"
	got, err := ReadClaudeSessionUsage(strings.NewReader(log))
	if err != nil {
		t.Fatal(err)
	}
	assertClaudeUsage(t, got, SessionLogUsage{Usage: []SessionUsage{
		{Day: "2027-01-01", Model: "claude-opus-5-5", SessionTokens: claudeSessionTokens(240, 4, 200, 30), CostUSD: sessionCost(0.5)},
	}})
	if got.Usage[0].ReasoningTokens != nil {
		t.Fatalf("reasoning tokens = %d, want unreported because output already includes thinking", *got.Usage[0].ReasoningTokens)
	}
}

func TestClaudeTotalAcrossMidnightCountsOnLaterDay(t *testing.T) {
	got := mustReadClaudeTotalsFixture(t, "across-midnight.jsonl")
	assertClaudeUsage(t, got, SessionLogUsage{
		ApproximateDays: true,
		Usage: []SessionUsage{
			{Day: "2027-01-01", Model: "claude-opus-5-5", SessionTokens: claudeSessionTokens(40, 20, 0, 0), CostUSD: sessionCost(1.5)},
		},
	})
}

func TestClaudeFallingTotalKeepsHighestAndIsPartial(t *testing.T) {
	got := mustReadClaudeTotalsFixture(t, "falling.jsonl")
	assertClaudeUsage(t, got, SessionLogUsage{
		Partial: true,
		Usage: []SessionUsage{
			{Day: "2027-01-01", Model: "claude-opus-5-5", SessionTokens: claudeSessionTokens(110, 0, 0, 0), CostUSD: sessionCost(1.5)},
		},
	})
}

func TestClaudeTotalWithoutEarlierTimeIsOnlyAStartingPoint(t *testing.T) {
	got := mustReadClaudeTotalsFixture(t, "missing-timestamps.jsonl")
	assertClaudeUsage(t, got, SessionLogUsage{
		Partial: true,
		Usage: []SessionUsage{
			{Day: "2027-01-01", Model: "claude-opus-5-5", SessionTokens: claudeSessionTokens(20, 15, 0, 0), CostUSD: sessionCost(0.5)},
		},
	})
}

func TestClaudeModelMissingFromLaterTotalIsPartial(t *testing.T) {
	log := `{"type":"user","timestamp":"2027-01-01T09:00:00Z"}` + "\n" +
		`{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":10,"outputTokens":1,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":1},"claude-haiku-5-5":{"inputTokens":4,"outputTokens":2,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":0.25}}}` + "\n" +
		`{"type":"assistant","timestamp":"2027-01-01T09:05:00Z"}` + "\n" +
		`{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":15,"outputTokens":3,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":1.5}}}` + "\n"
	got, err := ReadClaudeSessionUsage(strings.NewReader(log))
	if err != nil {
		t.Fatal(err)
	}
	assertClaudeUsage(t, got, SessionLogUsage{
		Partial: true,
		Usage: []SessionUsage{
			{Day: "2027-01-01", Model: "claude-haiku-5-5", SessionTokens: claudeSessionTokens(4, 2, 0, 0), CostUSD: sessionCost(0.25)},
			{Day: "2027-01-01", Model: "claude-opus-5-5", SessionTokens: claudeSessionTokens(15, 3, 0, 0), CostUSD: sessionCost(1.5)},
		},
	})
}

func TestClaudeCostAfterUnreportedCostStaysUnknownForThatDay(t *testing.T) {
	log := `{"type":"user","timestamp":"2026-12-31T10:00:00Z"}` + "\n" +
		`{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":10,"outputTokens":1,"cacheReadInputTokens":0,"cacheCreationInputTokens":0}}}` + "\n" +
		`{"type":"user","timestamp":"2027-01-01T10:00:00Z"}` + "\n" +
		`{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":20,"outputTokens":2,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":5}}}` + "\n" +
		`{"type":"user","timestamp":"2027-01-02T10:00:00Z"}` + "\n" +
		`{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":30,"outputTokens":3,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":7}}}` + "\n"
	got, err := ReadClaudeSessionUsage(strings.NewReader(log))
	if err != nil {
		t.Fatal(err)
	}
	assertClaudeUsage(t, got, SessionLogUsage{Usage: []SessionUsage{
		{Day: "2026-12-31", Model: "claude-opus-5-5", SessionTokens: claudeSessionTokens(10, 1, 0, 0)},
		{Day: "2027-01-01", Model: "claude-opus-5-5", SessionTokens: claudeSessionTokens(10, 1, 0, 0)},
		{Day: "2027-01-02", Model: "claude-opus-5-5", SessionTokens: claudeSessionTokens(10, 1, 0, 0), CostUSD: sessionCost(2)},
	}})
}

func TestClaudeCostAfterUnreportedCostOnSameDayIsRecovered(t *testing.T) {
	log := `{"type":"user","timestamp":"2026-12-31T10:00:00Z"}` + "\n" +
		`{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":10,"outputTokens":1,"cacheReadInputTokens":0,"cacheCreationInputTokens":0}}}` + "\n" +
		`{"type":"user","timestamp":"2026-12-31T11:00:00Z"}` + "\n" +
		`{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":20,"outputTokens":2,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":5}}}` + "\n" +
		`{"type":"user","timestamp":"2027-01-01T10:00:00Z"}` + "\n" +
		`{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":30,"outputTokens":3,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":7}}}` + "\n"
	got, err := ReadClaudeSessionUsage(strings.NewReader(log))
	if err != nil {
		t.Fatal(err)
	}
	assertClaudeUsage(t, got, SessionLogUsage{Usage: []SessionUsage{
		{Day: "2026-12-31", Model: "claude-opus-5-5", SessionTokens: claudeSessionTokens(20, 2, 0, 0), CostUSD: sessionCost(5)},
		{Day: "2027-01-01", Model: "claude-opus-5-5", SessionTokens: claudeSessionTokens(10, 1, 0, 0), CostUSD: sessionCost(2)},
	}})
}

func TestClaudeCostGapWithoutSameDayRecoveryStaysUnknown(t *testing.T) {
	for name, closing := range map[string]string{
		"never reported": `{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":30,"outputTokens":3,"cacheReadInputTokens":0,"cacheCreationInputTokens":0}}}`,
		"falling cost":   `{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":30,"outputTokens":3,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":0.5}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			log := `{"type":"user","timestamp":"2027-01-01T09:00:00Z"}` + "\n" +
				`{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":10,"outputTokens":1,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":1}}}` + "\n" +
				`{"type":"user","timestamp":"2027-01-01T10:00:00Z"}` + "\n" +
				`{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":20,"outputTokens":2,"cacheReadInputTokens":0,"cacheCreationInputTokens":0}}}` + "\n" +
				`{"type":"user","timestamp":"2027-01-01T11:00:00Z"}` + "\n" +
				closing + "\n"
			got, err := ReadClaudeSessionUsage(strings.NewReader(log))
			if err != nil {
				t.Fatal(err)
			}
			assertClaudeUsage(t, got, SessionLogUsage{
				Partial: name == "falling cost",
				Usage: []SessionUsage{
					{Day: "2027-01-01", Model: "claude-opus-5-5", SessionTokens: claudeSessionTokens(30, 3, 0, 0)},
				},
			})
		})
	}
}

func TestClaudeModelRecoveredOnLaterDayHasApproximateDays(t *testing.T) {
	for name, gapEntry := range map[string]string{
		"missing": ``,
		"invalid": `,"claude-haiku-5-5":{"inputTokens":-1,"outputTokens":2,"cacheReadInputTokens":0,"cacheCreationInputTokens":0}`,
	} {
		t.Run(name, func(t *testing.T) {
			log := `{"type":"user","timestamp":"2026-12-31T09:00:00Z"}` + "\n" +
				`{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":10,"outputTokens":1,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":1},"claude-haiku-5-5":{"inputTokens":4,"outputTokens":2,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":0.25}}}` + "\n" +
				`{"type":"assistant","timestamp":"2026-12-31T12:00:00Z"}` + "\n" +
				`{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":15,"outputTokens":3,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":1.5}` + gapEntry + `}}` + "\n" +
				`{"type":"assistant","timestamp":"2027-01-01T09:00:00Z"}` + "\n" +
				`{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":15,"outputTokens":3,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":1.5},"claude-haiku-5-5":{"inputTokens":9,"outputTokens":4,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":0.5}}}` + "\n"
			got, err := ReadClaudeSessionUsage(strings.NewReader(log))
			if err != nil {
				t.Fatal(err)
			}
			assertClaudeUsage(t, got, SessionLogUsage{
				Partial:         true,
				ApproximateDays: true,
				Usage: []SessionUsage{
					{Day: "2026-12-31", Model: "claude-haiku-5-5", SessionTokens: claudeSessionTokens(4, 2, 0, 0), CostUSD: sessionCost(0.25)},
					{Day: "2026-12-31", Model: "claude-opus-5-5", SessionTokens: claudeSessionTokens(15, 3, 0, 0), CostUSD: sessionCost(1.5)},
					{Day: "2027-01-01", Model: "claude-haiku-5-5", SessionTokens: claudeSessionTokens(5, 2, 0, 0), CostUSD: sessionCost(0.25)},
				},
			})
		})
	}
}

func TestClaudeModelUnreadableInTotalWithoutReadableModelsHasApproximateDays(t *testing.T) {
	log := `{"type":"user","timestamp":"2026-12-31T09:00:00Z"}` + "\n" +
		`{"type":"cost-state","modelUsage":{"claude-haiku-5-5":{"inputTokens":-1,"outputTokens":2,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":0.25}}}` + "\n" +
		`{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":10,"outputTokens":1,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":1}}}` + "\n" +
		`{"type":"assistant","timestamp":"2027-01-01T09:00:00Z"}` + "\n" +
		`{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":10,"outputTokens":1,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":1},"claude-haiku-5-5":{"inputTokens":9,"outputTokens":4,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":0.5}}}` + "\n"
	got, err := ReadClaudeSessionUsage(strings.NewReader(log))
	if err != nil {
		t.Fatal(err)
	}
	assertClaudeUsage(t, got, SessionLogUsage{
		Partial:         true,
		ApproximateDays: true,
		Usage: []SessionUsage{
			{Day: "2026-12-31", Model: "claude-opus-5-5", SessionTokens: claudeSessionTokens(10, 1, 0, 0), CostUSD: sessionCost(1)},
			{Day: "2027-01-01", Model: "claude-haiku-5-5", SessionTokens: claudeSessionTokens(9, 4, 0, 0), CostUSD: sessionCost(0.5)},
		},
	})
}

func TestClaudeInvalidModelTotalIsLeftOutAndPartial(t *testing.T) {
	log := `{"type":"user","timestamp":"2027-01-01T09:00:00Z"}` + "\n" +
		`{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":10,"outputTokens":1,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":1},"../model":{"inputTokens":4,"outputTokens":2,"cacheReadInputTokens":0,"cacheCreationInputTokens":0},"claude-haiku-5-5":{"inputTokens":-1,"outputTokens":2,"cacheReadInputTokens":0,"cacheCreationInputTokens":0}}}` + "\n"
	got, err := ReadClaudeSessionUsage(strings.NewReader(log))
	if err != nil {
		t.Fatal(err)
	}
	assertClaudeUsage(t, got, SessionLogUsage{
		Partial: true,
		Usage: []SessionUsage{
			{Day: "2027-01-01", Model: "claude-opus-5-5", SessionTokens: claudeSessionTokens(10, 1, 0, 0), CostUSD: sessionCost(1)},
		},
	})
}

func TestClaudeLogWithoutTotalsCountsMessagesWithUnknownCost(t *testing.T) {
	got := mustReadClaudeTotalsFixture(t, "no-totals.jsonl")
	assertClaudeUsage(t, got, SessionLogUsage{
		Partial: true,
		Usage:   []SessionUsage{{Day: "2027-01-01", Model: "claude-opus-5-5", SessionTokens: claudeSessionTokens(10, 5, 0, 0)}},
	})
}

func TestClaudeTotalsWithoutAnyTimeHaveNoUsage(t *testing.T) {
	log := `{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":10,"outputTokens":1,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":1}}}` + "\n"
	_, err := ReadClaudeSessionUsage(strings.NewReader(log))
	if !errors.Is(err, ErrNoSessionUsage) || !strings.Contains(err.Error(), "Claude Code") {
		t.Fatalf("err = %v, want %v naming Claude Code", err, ErrNoSessionUsage)
	}
}

func TestClaudeMalformedTotalsPreservePriorUsage(t *testing.T) {
	const first = `{"type":"user","timestamp":"2027-01-01T09:00:00Z"}
{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":10,"outputTokens":1,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":1}}}
`
	for name, entry := range map[string]string{
		"array":     `{"type":"cost-state","modelUsage":[]}`,
		"string":    `{"type":"cost-state","modelUsage":"invalid"}`,
		"null":      `{"type":"cost-state","modelUsage":null}`,
		"missing":   `{"type":"cost-state"}`,
		"unrelated": `{"type":"user","modelUsage":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			got, err := ReadClaudeSessionUsage(strings.NewReader(first + entry + "\n"))
			if err != nil {
				t.Fatal(err)
			}
			assertClaudeUsage(t, got, SessionLogUsage{
				Partial: name != "unrelated",
				Usage:   []SessionUsage{{Day: "2027-01-01", Model: "claude-opus-5-5", SessionTokens: claudeSessionTokens(10, 1, 0, 0), CostUSD: sessionCost(1)}},
			})
		})
	}
}

func TestClaudeMalformedTotalKeepsUnresolvedDay(t *testing.T) {
	got := mustReadClaudeTotalsFixture(t, "malformed-total.jsonl")
	assertClaudeUsage(t, got, SessionLogUsage{
		Partial: true, ApproximateDays: true,
		Usage: []SessionUsage{
			{Day: "2027-01-01", Model: "claude-opus-5-5", SessionTokens: claudeSessionTokens(10, 1, 0, 0), CostUSD: sessionCost(1)},
			{Day: "2027-01-02", Model: "claude-opus-5-5", SessionTokens: claudeSessionTokens(5, 2, 0, 0), CostUSD: sessionCost(0.5)},
		},
	})
}
