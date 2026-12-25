package main

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
)

func TestSlotBoundsBeforeConfigLoad(t *testing.T) {
	for _, value := range []string{"65", strconv.Itoa(math.MaxInt)} {
		runHelperExpectExit(t, []string{"--slots", value}, exitUsage)
	}
}

func TestSlotBoundsResolution(t *testing.T) {
	for _, tc := range []struct {
		stored int
		flag   int
		want   int
	}{
		{-1, 0, 1},
		{64, 0, 64},
		{1, 64, 64},
		{math.MaxInt, 3, 3},
		{65, 0, 0},
		{1, 65, 0},
	} {
		got, err := resolveSlots(tc.flag, tc.flag != 0, &config.Config{Slots: tc.stored})
		if got != tc.want || (err != nil) != (tc.want == 0) {
			t.Errorf("config %d, flag %d: slots = %d, err = %v, want %d", tc.stored, tc.flag, got, err, tc.want)
		}
	}
}

func TestSlotBoundsStartup(t *testing.T) {
	for _, tc := range []struct {
		name      string
		json      string
		input     string
		args      []string
		wantSaved int
		wantError string
	}{
		{name: "config above limit", json: `{"repo":"o/r","slots":65}`},
		{name: "config max int", json: `{"repo":"o/r","slots":` + strconv.Itoa(math.MaxInt) + `}`},
		{name: "valid override", json: `{"repo":"o/r","slots":65}`, args: []string{"--slots", "3"}, wantSaved: 65},
		{name: "setup above limit", input: "65"},
		{name: "setup zero", input: "0"},
		{name: "setup non-numeric", input: "two", wantError: `invalid slots \"two\"`},
		{name: "setup default", wantSaved: 1},
		{name: "setup maximum", input: "64", wantSaved: 64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "config.json")
			writeFixture(t, dir, "dumb-factory", "block repository lock directory creation")
			if tc.json != "" {
				writeFixture(t, dir, "config.json", tc.json)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cmd := onceCLICommand(ctx, dir, "", tc.args...)
			cmd.Env = append(cmd.Env, "LocalAppData="+dir)
			cmd.Stdin = strings.NewReader("o/r\nclaude\nskill.md\n\n\n" + tc.input + "\n")
			out, err := cmd.CombinedOutput()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != exitFailure {
				t.Fatalf("want startup failure, got %v\n%s", err, out)
			}
			if tc.wantSaved == 0 {
				if !strings.Contains(string(out), "slots") || !strings.Contains(string(out), "64") {
					t.Errorf("missing slot limit diagnostic:\n%s", out)
				}
				if !strings.Contains(string(out), tc.wantError) {
					t.Errorf("missing %q diagnostic:\n%s", tc.wantError, out)
				}
				if _, err := os.Stat(path); tc.json == "" && !os.IsNotExist(err) {
					t.Errorf("invalid setup wrote config: %v", err)
				}
				return
			}
			if !strings.Contains(string(out), "repository lock") {
				t.Fatalf("expected startup to reach the repository lock:\n%s", out)
			}
			cfg, err := config.Load(path)
			if err != nil || cfg == nil || cfg.Slots != tc.wantSaved {
				t.Fatalf("want %d slots on disk, got %+v, %v", tc.wantSaved, cfg, err)
			}
		})
	}
}
