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
