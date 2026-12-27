package main

import (
	"context"
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/limits"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

//go:embed internal/limits/testdata/claude-usage.jsonl
var claudeUsage string

func claudeUsageProgram(c testcmd.Command) int {
	testcmd.Append(c.File("claude-calls"), strings.Join(c.Args, " ")+"\n")
	c.Input()
	fmt.Print(claudeUsage)
	return 0
}

func TestClaudeLimitsAreReadByDefaultOnlyInContinuousMode(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux XDG paths")
	}
	for _, args := range [][]string{nil, {"--once"}} {
		t.Run(strings.Join(append(args, "run"), " "), func(t *testing.T) {
			dir := t.TempDir()
			writeOnceFixtures(t, dir, 1)
			testcmd.Install(t, filepath.Join(dir, "claude"), "claude-usage")
			st, err := store.Open(dir, "o", "r")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := onceCLICommand(ctx, dir, "empty", args...)
			cmd.Env = append(cmd.Env, "TMPDIR="+dir)
			if len(args) > 0 {
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("%v\n%s", err, out)
				}
				assertResumeCLIAbsent(t, filepath.Join(dir, "claude-calls"))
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
			waitFor(t, "stored Claude limits", func() bool { return testcmd.Exists(st.LimitsPath()) })
			if err := cmd.Process.Signal(os.Interrupt); err != nil {
				t.Fatal(err)
			}
			if err := cmd.Wait(); err != nil {
				t.Fatalf("%v\n%s", err, logText(logs))
			}
			read, err := st.ReadLimits()
			if err != nil || len(read) != 1 || read[0].Provider != "claude" || read[0].Source != limits.SourceClaude ||
				len(read[0].Windows) != 2 || *read[0].Windows[0].UsedPercent != 12 {
				t.Errorf("stored limits = %+v, %v", read, err)
			}
			if calls := testcmd.Read(filepath.Join(dir, "claude-calls")); strings.Count(calls, "\n") != 1 || !strings.HasPrefix(calls, "-p /usage ") {
				t.Errorf("claude calls = %q, want one read", calls)
			}
			if ids, err := st.RunIDs(); err != nil || len(ids) != 0 {
				t.Errorf("the read created runs: %v, %v", ids, err)
			}
			if events, _, err := st.ReadProviderEvents(0); err != nil || len(events) != 0 {
				t.Errorf("the read created provider events: %+v, %v", events, err)
			}
			if strings.Contains(logText(logs), "MARKER-") {
				t.Errorf("the log contains private provider data:\n%s", logText(logs))
			}
		})
	}
}
