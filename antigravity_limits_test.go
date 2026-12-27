package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

func TestAntigravityLimitsAreReadOnlyWhenListed(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux XDG paths")
	}
	for name, tc := range map[string]struct {
		limits *config.ProviderLimitsConfig
		listed bool
	}{
		"roles only":     {nil, false},
		"interval only":  {&config.ProviderLimitsConfig{}, false},
		"listed":         {&config.ProviderLimitsConfig{Providers: []string{"codex", "antigravity"}}, true},
		"listed by name": {&config.ProviderLimitsConfig{Providers: []string{"codex", "agy"}}, true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeOnceFixtures(t, dir, 1)
			editCLIConfig(t, dir, func(cfg *config.Config) {
				cfg.Coder = config.AgentConfig{Provider: "codex"}
				cfg.Reviewer = &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: "antigravity"}}
				cfg.ProviderLimits = tc.limits
			})
			testcmd.Install(t, filepath.Join(dir, "codex"), "codex-limits")
			calls := filepath.Join(dir, "agy-calls")
			testcmd.Install(t, filepath.Join(dir, "agy"), "record", calls, "started")
			temporary := filepath.Join(dir, "tmp")
			if err := os.Mkdir(temporary, 0o700); err != nil {
				t.Fatal(err)
			}
			st, err := store.Open(dir, "o", "r")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := onceCLICommand(ctx, dir, "empty")
			cmd.Env = append(cmd.Env, "TMPDIR="+temporary)
			cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
			cmd.WaitDelay = 5 * time.Second
			logs := &syncBuffer{}
			cmd.Stdout, cmd.Stderr = logs, logs
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "limit reads", func() bool {
				return testcmd.Exists(st.LimitsPath()) && (!tc.listed || testcmd.Exists(calls))
			})
			if err := cmd.Process.Signal(os.Interrupt); err != nil {
				t.Fatal(err)
			}
			if err := cmd.Wait(); err != nil {
				t.Fatalf("%v\n%s", err, logText(logs))
			}
			if !tc.listed {
				assertResumeCLIAbsent(t, calls)
				return
			}
			if got := testcmd.Read(calls); got != "started\n" {
				t.Errorf("agy calls = %q, want one read", got)
			}
		})
	}
}
