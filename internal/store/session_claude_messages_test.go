package store

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

const claudeSecret = "synthetic-secret-7f3a"

func claudeFixtureText(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "claude-totals", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func mustReadClaudeUsage(t *testing.T, log string) SessionLogUsage {
	t.Helper()
	got, err := ReadClaudeSessionUsage(strings.NewReader(log))
	if err != nil {
		t.Fatalf("ReadClaudeSessionUsage: %v", err)
	}
	return got
}

var claudeFallbackUsage = SessionLogUsage{
	Partial: true,
	Usage: []SessionUsage{
		{Day: "2026-12-31", Model: "claude-opus-5-5", SessionTokens: claudeSessionTokens(130, 8, 100, 20)},
		{Day: "2027-01-01", Model: "claude-haiku-5-5", SessionTokens: claudeSessionTokens(4, 2, 0, 0)},
	},
}

func TestClaudeMessagesWithoutTotalsCountEachMessageOnce(t *testing.T) {
	got := mustReadClaudeTotalsFixture(t, "messages-without-totals.jsonl")
	assertClaudeUsage(t, got, claudeFallbackUsage)
}

func TestClaudeLaterTotalReplacesMessageFallback(t *testing.T) {
	log := claudeFixtureText(t, "messages-without-totals.jsonl") +
		`{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":12,"outputTokens":9,"cacheReadInputTokens":150,"cacheCreationInputTokens":20,"costUSD":1.25}}}` + "\n"
	assertClaudeUsage(t, mustReadClaudeUsage(t, log), SessionLogUsage{
		ApproximateDays: true,
		Usage: []SessionUsage{
			{Day: "2027-01-01", Model: "claude-opus-5-5", SessionTokens: claudeSessionTokens(182, 9, 150, 20), CostUSD: sessionCost(1.25)},
		},
	})
}

var claudeUnusableTotals = map[string]string{
	"empty":           `{"type":"cost-state","modelUsage":{}}`,
	"malformed model": `{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":-1,"outputTokens":2,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":1}}}`,
	"missing counts":  `{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":5,"costUSD":1}}}`,
	"invalid name":    `{"type":"cost-state","modelUsage":{"../model":{"inputTokens":5,"outputTokens":2,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":1}}}`,
}

func TestClaudeUnusableTotalKeepsMessageFallback(t *testing.T) {
	later := `{"type":"assistant","timestamp":"2027-01-01T00:20:00.000Z","message":{"id":"msg_8","model":"claude-haiku-5-5","usage":{"input_tokens":6,"output_tokens":1}}}` + "\n"
	for name, total := range claudeUnusableTotals {
		t.Run(name, func(t *testing.T) {
			log := claudeFixtureText(t, "messages-without-totals.jsonl") + total + "\n" + later
			assertClaudeUsage(t, mustReadClaudeUsage(t, log), SessionLogUsage{
				Partial: true,
				Usage: []SessionUsage{
					{Day: "2026-12-31", Model: "claude-opus-5-5", SessionTokens: claudeSessionTokens(130, 8, 100, 20)},
					{Day: "2027-01-01", Model: "claude-haiku-5-5", SessionTokens: claudeSessionTokens(10, 3, 0, 0)},
				},
			})
		})
	}
}

func TestClaudeValidTotalAfterUnusableTotalReplacesFallback(t *testing.T) {
	valid := `{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":12,"outputTokens":9,"cacheReadInputTokens":150,"cacheCreationInputTokens":20,"costUSD":1.25}}}` + "\n"
	for name, total := range claudeUnusableTotals {
		t.Run(name, func(t *testing.T) {
			log := claudeFixtureText(t, "messages-without-totals.jsonl") + total + "\n" + valid
			assertClaudeUsage(t, mustReadClaudeUsage(t, log), SessionLogUsage{
				Partial:         true,
				ApproximateDays: true,
				Usage: []SessionUsage{
					{Day: "2027-01-01", Model: "claude-opus-5-5", SessionTokens: claudeSessionTokens(182, 9, 150, 20), CostUSD: sessionCost(1.25)},
				},
			})
		})
	}
}

func TestClaudeRecordFromLaterTotalReplacesFallbackRecord(t *testing.T) {
	l := mustAcquireSession(t, t.TempDir(), SessionProviderClaude, repeatSessionID)
	fallback := mustReadClaudeTotalsFixture(t, "messages-without-totals.jsonl")
	first := mustRecordSession(t, l, SessionReading{
		Category:   "coding",
		RecordedAt: repeatRecordedAt,
		Partial:    fallback.Partial,
		Usage:      fallback.Usage,
	}).Record
	if !first.Partial || first.Usage[0].CostUSD != nil {
		t.Fatalf("fallback record = %#v, want partial with unknown cost", first)
	}
	totals := mustReadClaudeUsage(t, claudeFixtureText(t, "messages-without-totals.jsonl")+
		`{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":20,"outputTokens":9,"cacheReadInputTokens":150,"cacheCreationInputTokens":20,"costUSD":1.25},"claude-haiku-5-5":{"inputTokens":4,"outputTokens":2,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":0.5}}}`+"\n")
	result := mustRecordSession(t, l, SessionReading{
		RecordedAt:      repeatRecordedAt.Add(time.Hour),
		Partial:         totals.Partial,
		ApproximateDays: totals.ApproximateDays,
		Usage:           totals.Usage,
	})
	if result.KeptEarlierUsage || result.Record.Partial || result.Record.Category != "coding" {
		t.Fatalf("record after a complete total = %#v, want complete totals in the stored category", result)
	}
	assertClaudeUsage(t, SessionLogUsage{Usage: result.Record.Usage, ApproximateDays: result.Record.ApproximateDays}, SessionLogUsage{
		ApproximateDays: true,
		Usage: []SessionUsage{
			{Day: "2027-01-01", Model: "claude-haiku-5-5", SessionTokens: claudeSessionTokens(4, 2, 0, 0), CostUSD: sessionCost(0.5)},
			{Day: "2027-01-01", Model: "claude-opus-5-5", SessionTokens: claudeSessionTokens(190, 9, 150, 20), CostUSD: sessionCost(1.25)},
		},
	})
}

func TestClaudeMessagesAfterLastTotalWaitForTheNextTotal(t *testing.T) {
	first := `{"type":"user","timestamp":"2027-01-01T09:00:00Z"}` + "\n" +
		`{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":10,"outputTokens":1,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":1}}}` + "\n" +
		`{"type":"assistant","timestamp":"2027-01-01T09:05:00Z","message":{"id":"msg_9","model":"claude-opus-5-5","usage":{"input_tokens":500,"output_tokens":50}}}` + "\n"
	want := SessionLogUsage{Usage: []SessionUsage{
		{Day: "2027-01-01", Model: "claude-opus-5-5", SessionTokens: claudeSessionTokens(10, 1, 0, 0), CostUSD: sessionCost(1)},
	}}
	assertClaudeUsage(t, mustReadClaudeUsage(t, first), want)
	later := first + `{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":510,"outputTokens":51,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":3}}}` + "\n"
	assertClaudeUsage(t, mustReadClaudeUsage(t, later), SessionLogUsage{Usage: []SessionUsage{
		{Day: "2027-01-01", Model: "claude-opus-5-5", SessionTokens: claudeSessionTokens(510, 51, 0, 0), CostUSD: sessionCost(3)},
	}})
}

func TestClaudeCutLastLineIsLeftOut(t *testing.T) {
	totals := `{"type":"user","timestamp":"2027-01-01T09:00:00Z"}` + "\n" +
		`{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":10,"outputTokens":1,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":1}}}` + "\n" +
		`{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":90,"outputTokens":9,"cacheRe`
	assertClaudeUsage(t, mustReadClaudeUsage(t, totals), SessionLogUsage{Usage: []SessionUsage{
		{Day: "2027-01-01", Model: "claude-opus-5-5", SessionTokens: claudeSessionTokens(10, 1, 0, 0), CostUSD: sessionCost(1)},
	}})
	messages := claudeFixtureText(t, "messages-without-totals.jsonl") +
		`{"type":"assistant","timestamp":"2027-01-01T00:10:00.000Z","message":{"id":"msg_7","model":"claude-opus-5-5","usage":{"input_tokens":50,"output_tok`
	assertClaudeUsage(t, mustReadClaudeUsage(t, messages), claudeFallbackUsage)
}

func TestClaudeVeryLongLinesAreRead(t *testing.T) {
	long := strings.Repeat("x", 4<<20)
	totals := `{"type":"user","timestamp":"2027-01-01T09:00:00Z","message":{"role":"user","content":"` + long + `"}}` + "\n" +
		`{"type":"cost-state","modelUsage":{"claude-opus-5-5":{"inputTokens":10,"outputTokens":1,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":1}}}` + "\n"
	assertClaudeUsage(t, mustReadClaudeUsage(t, totals), SessionLogUsage{Usage: []SessionUsage{
		{Day: "2027-01-01", Model: "claude-opus-5-5", SessionTokens: claudeSessionTokens(10, 1, 0, 0), CostUSD: sessionCost(1)},
	}})
	messages := `{"type":"assistant","timestamp":"2027-01-01T09:00:00Z","message":{"id":"msg_1","model":"claude-opus-5-5","content":[{"type":"text","text":"` + long + `"}],"usage":{"input_tokens":10,"output_tokens":4}}}` + "\n"
	assertClaudeUsage(t, mustReadClaudeUsage(t, messages), SessionLogUsage{
		Partial: true,
		Usage:   []SessionUsage{{Day: "2027-01-01", Model: "claude-opus-5-5", SessionTokens: claudeSessionTokens(10, 4, 0, 0)}},
	})
}

func TestClaudeUnknownFormatNamesHarnessWithoutLogContents(t *testing.T) {
	for name, log := range map[string]string{
		"empty":          ``,
		"unknown fields": `{"type":"turn","timestamp":"2027-01-01T09:00:00Z","usage":{"tokens":10},"text":"` + claudeSecret + `"}` + "\n",
		"unknown usage":  `{"type":"assistant","timestamp":"2027-01-01T09:00:00Z","message":{"id":"msg_1","model":"claude-opus-5-5","usage":{"in":10,"out":4},"content":"` + claudeSecret + `"}}` + "\n",
		"not json":       claudeSecret + "\n",
		"cut only":       `{"type":"assistant","timestamp":"2027-01-01T09:00:00Z","message":{"id":"` + claudeSecret,
		"only zero":      `{"type":"assistant","timestamp":"2027-01-01T09:00:00Z","message":{"id":"` + claudeSecret + `","model":"claude-opus-5-5","usage":{"input_tokens":0,"output_tokens":0}}}` + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ReadClaudeSessionUsage(strings.NewReader(log))
			if !errors.Is(err, ErrNoSessionUsage) || !strings.Contains(err.Error(), "Claude Code") {
				t.Fatalf("err = %v, want %v naming Claude Code", err, ErrNoSessionUsage)
			}
			if strings.Contains(err.Error(), claudeSecret) {
				t.Fatalf("err = %q quotes the log", err)
			}
		})
	}
}

func TestClaudeReadFailureQuotesNoLogContents(t *testing.T) {
	failure := errors.New("synthetic read failure")
	log := io.MultiReader(
		strings.NewReader(`{"type":"user","timestamp":"2027-01-01T09:00:00Z","message":{"content":"`+claudeSecret),
		iotest.ErrReader(failure),
	)
	_, err := ReadClaudeSessionUsage(log)
	if !errors.Is(err, failure) || !strings.Contains(err.Error(), "Claude Code") {
		t.Fatalf("err = %v, want the read failure naming Claude Code", err)
	}
	if strings.Contains(err.Error(), claudeSecret) {
		t.Fatalf("err = %q quotes the log", err)
	}
}
