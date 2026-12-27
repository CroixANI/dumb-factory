package main

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

type waitClock struct {
	now   time.Time
	waits chan time.Duration
}

type waitTimer struct{}

func (c waitClock) Now() time.Time { return c.now }

func (c waitClock) NewTimer(d time.Duration) runner.Timer {
	c.waits <- d
	return waitTimer{}
}

func (waitTimer) C() <-chan time.Time { return nil }
func (waitTimer) Stop() bool          { return true }

func TestAntigravityLimitsAreReadOnlyWhenListed(t *testing.T) {
	shortInterval := 5
	for name, tc := range map[string]struct {
		limits   *config.ProviderLimitsConfig
		interval time.Duration
		calls    string
	}{
		"roles only":     {nil, 10 * time.Minute, ""},
		"interval only":  {&config.ProviderLimitsConfig{PollMinutes: &shortInterval}, 5 * time.Minute, ""},
		"listed":         {&config.ProviderLimitsConfig{Providers: []string{"codex", "antigravity"}}, 10 * time.Minute, "started\n"},
		"listed by name": {&config.ProviderLimitsConfig{Providers: []string{"codex", "agy"}}, 10 * time.Minute, "started\n"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			calls := filepath.Join(dir, "agy-calls")
			cfg := &config.Config{
				Coder: config.AgentConfig{Provider: "codex", Binary: testcmd.Install(t, filepath.Join(dir, "codex"), "codex-limits")},
				Reviewer: &config.ReviewerConfig{AgentConfig: config.AgentConfig{
					Provider: "antigravity", Binary: testcmd.Install(t, filepath.Join(dir, "agy"), "record", calls, "started"),
				}},
				ProviderLimits: tc.limits,
			}
			t.Setenv("PATH", dir)
			st, err := store.Open(dir, "o", "r")
			if err != nil {
				t.Fatal(err)
			}
			writer, err := store.NewWriter(st, store.Recovery{}, store.WriterOptions{Repository: "o/r", Slots: 1})
			if err != nil {
				t.Fatal(err)
			}
			tele := &telemetry{w: writer, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
			clock := waitClock{now: time.Now(), waits: make(chan time.Duration, 16)}
			stop := tele.collectLimits(context.Background(), cfg, dir, clock)
			deadline := time.After(30 * time.Second)
			for finished := false; !finished; {
				select {
				case wait := <-clock.waits:
					finished = wait == tc.interval
				case <-deadline:
					t.Fatalf("the reads did not finish within an interval of %s", tc.interval)
				}
			}
			stop()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := writer.Close(ctx); err != nil {
				t.Fatal(err)
			}
			if read, err := st.ReadLimits(); err != nil || len(read) != 1 || read[0].Provider != "codex" {
				t.Errorf("stored limits = %+v, %v, want the Codex reading", read, err)
			}
			if tc.calls == "" {
				assertResumeCLIAbsent(t, calls)
			} else if got := testcmd.Read(calls); got != tc.calls {
				t.Errorf("agy calls = %q, want one read", got)
			}
		})
	}
}
