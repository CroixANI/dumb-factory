package main

import (
	_ "embed"
	"os"
	"strings"
	"testing"

	"dumb-factory/internal/dashboard"
	"dumb-factory/internal/store"
)

//go:embed testdata/claude-rate-limit.json
var claudeRateLimitEvent string

//go:embed testdata/claude-rejected-limit.json
var claudeRejectedLimitEvent string

func assertClaudeLimits(t *testing.T, stateRoot string, usedHours float64, hours string) {
	t.Helper()
	st, err := store.Open(stateRoot, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	limits, err := st.ReadLimits()
	if err != nil {
		t.Fatal(err)
	}
	if len(limits) != 1 || limits[0].Provider != "claude" || len(limits[0].Windows) != 2 {
		t.Fatalf("stored limits = %+v, want both Claude windows", limits)
	}
	for i, want := range []float64{usedHours, 7} {
		if w := limits[0].Windows[i]; w.UsedPercent == nil || *w.UsedPercent != want || w.ResetsAt == nil || w.ResetsAt.Unix() != 1997440400 {
			t.Errorf("stored window = %+v, want %v%%", w, want)
		}
	}
	page, err := os.ReadFile(dashboard.Path(st.Dir()))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(page), hours+` · <span>wk 7%</span></span>`) {
		t.Error("the offline dashboard does not show the reported limits")
	}
}

func assertDailyClaudeUsage(t *testing.T, stateRoot string) {
	t.Helper()
	st, err := store.Open(stateRoot, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	daily, err := store.ReadDaily(st.DailyPath())
	if err != nil {
		t.Fatal(err)
	}
	var steps, hours, weeks int
	for _, day := range daily.Days {
		for _, agent := range day.AgentUsage {
			if agent.Provider == "claude" {
				steps += agent.Usage.Steps
			}
		}
		for _, use := range day.LimitUse {
			if use.Provider != "claude" {
				continue
			}
			switch use.Window {
			case store.LimitWindow5h:
				hours += use.Readings
			case store.LimitWindowWeekly:
				weeks += use.Readings
			}
		}
	}
	if steps < 1 || hours < 1 || weeks < 1 {
		t.Fatalf("daily Claude usage = %d steps, %d 5h readings, %d weekly readings", steps, hours, weeks)
	}
}
