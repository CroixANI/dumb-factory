package main

import (
	"bufio"
	"context"
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/limits"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

//go:embed internal/limits/testdata/codex-weekly.json
var codexWeeklyLimits string

func codexLimitsServer(c testcmd.Command) int {
	testcmd.Append(c.File("codex-calls"), strings.Join(c.Args, " ")+"\n")
	input := bufio.NewReader(os.Stdin)
	for {
		request, err := input.ReadString('\n')
		switch {
		case err != nil:
			return 0
		case strings.Contains(request, `"id":1,`):
			fmt.Println(`{"id":1,"result":{}}`)
		case strings.Contains(request, `"id":2,`):
			fmt.Print(codexWeeklyLimits)
		}
	}
}

func TestLimitPrograms(t *testing.T) {
	cfg := &config.Config{
		Coder:          config.AgentConfig{Provider: "codex", Binary: filepath.Join("tools", "codex")},
		Reviewer:       &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: "agy"}},
		ProviderLimits: &config.ProviderLimitsConfig{Providers: []string{"claude", "codex", "agy"}},
	}
	root := t.TempDir()
	want := map[string]limits.Program{
		"claude": {Binary: "claude"}, "codex": {Binary: filepath.Join(root, "tools", "codex")}, "antigravity": {Binary: "agy"},
	}
	if got := limitPrograms(cfg, root); !reflect.DeepEqual(got, want) {
		t.Errorf("programs = %v, want %v", got, want)
	}
	cfg.ProviderLimits = nil
	if got := limitPrograms(cfg, root); len(got) != 1 || got["codex"] != want["codex"] {
		t.Errorf("default programs = %v, want only codex", got)
	}
}

func TestCodexLimitsAreReadOnlyInContinuousMode(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux XDG paths")
	}
	for _, args := range [][]string{nil, {"--once"}} {
		t.Run(strings.Join(append(args, "run"), " "), func(t *testing.T) {
			dir := t.TempDir()
			writeOnceFixtures(t, dir, 1)
			editCLIConfig(t, dir, func(cfg *config.Config) {
				cfg.ProviderLimits = &config.ProviderLimitsConfig{Providers: []string{"codex"}}
			})
			testcmd.Install(t, filepath.Join(dir, "codex"), "codex-limits")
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
			cmd := onceCLICommand(ctx, dir, "empty", args...)
			cmd.Env = append(cmd.Env, "TMPDIR="+temporary)
			if len(args) > 0 {
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("%v\n%s", err, out)
				}
				assertResumeCLIAbsent(t, filepath.Join(dir, "codex-calls"))
				assertResumeCLIAbsent(t, st.LimitsPath())
				return
			}
			cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
			cmd.WaitDelay = 5 * time.Second
			logs := &syncBuffer{}
			cmd.Stdout, cmd.Stderr = logs, logs
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "stored Codex limits", func() bool { return testcmd.Exists(st.LimitsPath()) })
			if err := cmd.Process.Signal(os.Interrupt); err != nil {
				t.Fatal(err)
			}
			if err := cmd.Wait(); err != nil {
				t.Fatalf("%v\n%s", err, logText(logs))
			}
			read, err := st.ReadLimits()
			if err != nil || len(read) != 1 || read[0].Provider != "codex" || len(read[0].Windows) != 1 || *read[0].Windows[0].UsedPercent != 12 {
				t.Errorf("stored limits = %+v, %v", read, err)
			}
			if calls := testcmd.Read(filepath.Join(dir, "codex-calls")); calls != "app-server\n" {
				t.Errorf("codex calls = %q, want one read", calls)
			}
			if entries, err := os.ReadDir(temporary); err != nil || len(entries) != 0 {
				t.Errorf("temporary files left: %v, %v", entries, err)
			}
		})
	}
}

func TestInvalidProviderLimitsStopStartup(t *testing.T) {
	for name, args := range map[string][]string{"startup": nil, "resume": {"resume", "--pr=42"}} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeFixture(t, dir, "config.json", `{"repo":"o/r","provider_limits":{"providers":["codex","cursor"]}}`)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cmd := onceCLICommand(ctx, dir, "", args...)
			out, err := cmd.CombinedOutput()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != exitFailure || !strings.Contains(string(out), "provider_limits.providers: unknown provider") {
				t.Fatalf("exit = %v, want a configuration error\n%s", err, out)
			}
			assertResumeCLIAbsent(t, filepath.Join(dir, "dumb-factory"))
		})
	}
}
