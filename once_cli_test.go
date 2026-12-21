package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCLIRejectsUnexpectedPositionals(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux shell and XDG paths")
	}
	for _, tc := range []struct {
		name          string
		args          []string
		wantArg       string
		missingConfig bool
	}{
		{name: "misspelled resume", args: []string{"resmue", "--pr", "116"}, wantArg: `"resmue"`, missingConfig: true},
		{name: "extra after once", args: []string{"--once", "extra"}, wantArg: `"extra"`},
		{name: "after separator", args: []string{"--debug", "--", "--once"}, wantArg: `"--once"`},
		{name: "empty", args: []string{""}, wantArg: `""`},
		{name: "empty after separator", args: []string{"--", ""}, wantArg: `""`},
		{name: "control character", args: []string{"typo\nsecond line"}, wantArg: `"typo\nsecond line"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			configPath := filepath.Join(dir, "config.json")
			if !tc.missingConfig {
				if err := os.WriteFile(configPath, []byte(`{"repo":"o/r","workflow_skill":"skill.md","coder":"claude"}`), 0600); err != nil {
					t.Fatal(err)
				}
			}
			for _, name := range []string{"git", "gh", "claude"} {
				script := "#!/bin/sh\nprintf '%s\\n' \"$0\" >> \"$EVENTS\"\nexit 99\n"
				if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0700); err != nil {
					t.Fatal(err)
				}
			}

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cmd := onceCLICommand(ctx, dir, "", tc.args...)
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != exitUsage {
				t.Errorf("exit = %v, want %d\nstdout: %s\nstderr: %s", err, exitUsage, &stdout, &stderr)
			}
			if stdout.Len() != 0 {
				t.Errorf("expected empty stdout, got %q", &stdout)
			}
			for _, want := range []string{"unknown command or unexpected argument " + tc.wantArg, "Usage of dumb-factory:", "resume --pr <number>"} {
				if !strings.Contains(stderr.String(), want) {
					t.Errorf("stderr missing %q:\n%s", want, &stderr)
				}
			}
			absent := []string{filepath.Join(dir, "dumb-factory"), filepath.Join(dir, "events")}
			if tc.missingConfig {
				absent = append(absent, configPath)
			}
			for _, path := range absent {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Errorf("%s: expected absent, stat = %v", path, err)
				}
			}
		})
	}
}

// Exercise the actual shutdown defers with offline executables in a private PATH.
func TestOnceCLIFinalLine(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux shell and XDG paths")
	}
	for _, tc := range []struct {
		name, counts string
		code         int
	}{
		{"empty", "dispatched=0 succeeded=0 failed=0", 0},
		{"merged", "dispatched=1 succeeded=1 failed=0", 0},
		{"failed", "dispatched=1 succeeded=0 failed=1", 1},
		{"quota", "dispatched=1 succeeded=0 failed=1", 1},
		{"mixed", "dispatched=2 succeeded=1 failed=1", 1},
		{"canceled", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			slots := 1
			if tc.name == "mixed" {
				slots = 2
			}
			writeOnceFixtures(t, dir, slots)
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			cmd := onceCLICommand(ctx, dir, tc.name, "--once")
			var out []byte
			var err error
			if tc.name == "canceled" {
				out, err = runUntilCoderReady(ctx, t, cmd, dir, nil)
			} else {
				out, err = cmd.CombinedOutput()
			}
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != tc.code {
				t.Fatalf("exit: %v\n%s", err, out)
			}
			assertOnceTelemetry(t, dir, onceCLIRuns[tc.name], tc.name == "quota", false)
			if tc.name == "canceled" {
				events, readErr := os.ReadFile(filepath.Join(dir, "events"))
				eventLines := strings.Split(strings.TrimSpace(string(events)), "\n")
				lines := strings.Split(string(out), "\n")
				worktreeIdx := indexOf(lines, "removed worktree")
				shutdownIdx := indexOf(lines, "shutting down")
				runtimeIdx := indexOf(lines, "removed runtime directory")
				if readErr != nil || len(eventLines) != 2 || eventLines[0] != "discovery" ||
					!strings.HasPrefix(eventLines[1], "cleanup ") || !strings.HasSuffix(eventLines[1], "/issue-1") ||
					worktreeIdx < 0 || shutdownIdx <= worktreeIdx || runtimeIdx <= shutdownIdx || strings.Contains(string(out), onceExitMessage) {
					t.Fatalf("canceled shutdown: events=%q err=%v\n%s", events, readErr, out)
				}
				return
			}
			lines := strings.Split(strings.TrimSpace(string(out)), "\n")
			last := lines[len(lines)-1]
			if indexOf(lines[:len(lines)-1], "removed runtime directory") < 0 || strings.Count(string(out), onceExitMessage) != 1 {
				t.Fatalf("shutdown order:\n%s", out)
			}
			for _, part := range []string{onceExitMessage, tc.counts, "discovery_failed=false idle_failed=false", "exit_code=" + strconv.Itoa(tc.code)} {
				if !strings.Contains(last, part) {
					t.Errorf("want %q in final line:\n%s", part, out)
				}
			}
			if tc.name == "mixed" {
				events, readErr := os.ReadFile(filepath.Join(dir, "events"))
				if readErr != nil {
					t.Fatal(readErr)
				}
				eventLines := strings.Split(strings.TrimSpace(string(events)), "\n")
				if len(eventLines) != 4 || eventLines[0] != "discovery" || eventLines[3] != "pulls-live" ||
					(strings.HasSuffix(eventLines[1], "/issue-1") == strings.HasSuffix(eventLines[2], "/issue-1")) ||
					(strings.HasSuffix(eventLines[1], "/issue-2") == strings.HasSuffix(eventLines[2], "/issue-2")) ||
					!strings.HasPrefix(eventLines[1], "cleanup ") || !strings.HasPrefix(eventLines[2], "cleanup ") {
					t.Fatalf("expected one discovery, both cleanups, then idle PR reconciliation; events:\n%s\noutput:\n%s", events, out)
				}
			}
			if tc.name == "quota" && !strings.Contains(last, "quota_exhausted=claude@") {
				t.Errorf("missing quota: %s", last)
			}
		})
	}
}

// writeOnceFixtures writes the offline config and the fake git, gh and
// claude executables of the single-batch CLI tests into dir, which is also
// their PATH. BATCH selects how the fake claude behaves.
func writeOnceFixtures(t *testing.T, dir string, slots int) {
	t.Helper()
	write := func(name, content string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	write("config.json", `{"repo":"o/r","log_dir":"logs","workflow_skill":"skill.md","coder":"claude","slots":`+strconv.Itoa(slots)+`,"poll_interval":1}`, 0600)
	write("skill.md", "offline test", 0600)
	write("git", `#!/bin/sh
if [ "$1" = -C ]; then shift 2; fi
case "$1 $2" in
 "rev-parse --show-toplevel") pwd ;;
 "worktree add") /bin/mkdir -p "$4"; printf "%s\n" "$4" > "$WORKTREE" ;;
 "worktree remove") /bin/rm -rf "$4"; printf "cleanup %s\n" "$4" >> "$EVENTS" ;;
 "symbolic-ref "*) echo refs/heads/feat/test ;;
 "remote get-url") echo https://github.com/o/r.git ;;
 "rev-parse "*) echo aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa ;;
 "rev-list "*) echo 1 ;;
esac
`, 0700)
	write("gh", `#!/bin/sh
case "$1 $2" in
 "api graphql") number=1; for arg do case "$arg" in number=*) number=${arg#number=} ;; esac; done; printf '{"data":{"repository":{"visibility":"PRIVATE","nameWithOwner":"o/r","issue":{"number":%s,"state":"OPEN","timelineItems":{"totalCount":0},"blockedBy":{"pageInfo":{"hasNextPage":false},"nodes":[]}},"pullRequests":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}\n' "$number" ;;
 "api repos/o/r/pulls?"*) if [ -f "$WORKTREE" ]; then IFS= read -r worktree < "$WORKTREE"; fi; if [ -d "${worktree%/worktrees/*}" ]; then printf "pulls-live\n" >> "$EVENTS"; else printf "pulls-dead\n" >> "$EVENTS"; fi; echo '[]' ;;
 "api repos/o/r/issues?"*) printf "discovery\n" >> "$EVENTS"; if [ "$BATCH" = empty ]; then echo '[]'; elif [ "$BATCH" = mixed ]; then echo '[{"number":1,"title":"task","state":"open"},{"number":2,"title":"task","state":"open"},{"number":3,"title":"task","state":"open"}]'; else echo '[{"number":1,"title":"task","state":"open"}]'; fi ;;
 "issue view") printf '{"number":%s,"state":"OPEN","title":"task"}\n' "$3" ;;
 "pr create") echo https://github.com/o/r/pull/42 ;;
 "pr view") echo '{"number":42,"state":"MERGED","mergedAt":"2026-01-01T00:00:00Z"}' ;;
 *) echo '[]' ;;
esac
`, 0700)
	write("claude", `#!/bin/sh
/bin/cat >/dev/null
case "$BATCH" in
 quota) echo '{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1997440400,"rateLimitType":"five_hour"}}'; echo '{"type":"result","subtype":"success","is_error":true,"result":"You have hit your usage limit"}'; exit 1 ;;
 canceled) printf "ready\n" > "$READY"; exec /bin/cat "$BLOCK" ;;
 failed) exit 1 ;;
 mixed) case "$PWD" in */issue-2) exit 1 ;; esac; echo '{"type":"result","subtype":"success","is_error":false,"structured_output":{"status":"success","prUrl":null,"branch":"feat/test","summary":"ok"}}' ;;
 merged) echo '{"type":"result","subtype":"success","is_error":false,"structured_output":{"status":"success","prUrl":null,"branch":"feat/test","summary":"ok"}}' ;;
esac
`, 0700)
}

// onceCLICommand re-executes the test binary as the CLI against the fixtures
// in dir with batch as the fake claude's behavior. Every state and cache
// directory is private to dir.
func onceCLICommand(ctx context.Context, dir, batch string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^TestHelperProcessRun$", "--", "--config", filepath.Join(dir, "config.json")}, args...)...) //nolint:gosec // test binary
	cmd.Dir = dir
	cmd.Env = []string{
		helperRunEnv + "=1",
		"BATCH=" + batch,
		"EVENTS=" + filepath.Join(dir, "events"),
		"WORKTREE=" + filepath.Join(dir, "worktree"),
		"READY=" + filepath.Join(dir, "ready"),
		"BLOCK=" + filepath.Join(dir, "block"),
		"PATH=" + dir,
		"XDG_CACHE_HOME=" + dir,
		"XDG_STATE_HOME=" + dir,
		"XDG_DATA_HOME=" + dir,
		// The instrumented helper emits coverage when it exits via os.Exit.
		"GOCOVERDIR=" + dir,
	}
	return cmd
}

// onceCLIStopGrace bounds how long runUntilCoderReady waits for the CLI to
// shut down after SIGINT before it kills it.
const onceCLIStopGrace = 10 * time.Second

// runUntilCoderReady interrupts the CLI only after its coder has started in a
// worktree. onReady, when set, runs first, while the coder is still blocked.
// However the helper or onReady ends, including a t.Fatal in onReady, the CLI
// is stopped and reaped exactly once before it returns, so no process outlives
// the test's temporary directory.
func runUntilCoderReady(ctx context.Context, t *testing.T, cmd *exec.Cmd, dir string, onReady func()) ([]byte, error) {
	t.Helper()
	ready := filepath.Join(dir, "ready")
	block := filepath.Join(dir, "block")
	mkfifo, err := exec.LookPath("mkfifo")
	if err != nil {
		t.Skip("mkfifo unavailable")
	}
	if out, err := exec.CommandContext(ctx, mkfifo, ready, block).CombinedOutput(); err != nil {
		t.Fatalf("mkfifo: %v: %s", err, out)
	}
	fifo, err := os.OpenFile(ready, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fifo.Close() }()
	blockFifo, err := os.OpenFile(block, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Remove(block); _ = blockFifo.Close() }()
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	// The coder's cat holds the output pipes until the block FIFO closes, so a
	// killed CLI must not make Wait hang on them.
	if cmd.WaitDelay == 0 {
		cmd.WaitDelay = 2 * time.Second
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	readyCh := make(chan error, 1)
	go func() {
		var b [1]byte
		_, readErr := fifo.Read(b[:])
		readyCh <- readErr
	}()
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()

	// stop ends the CLI once and records its result. A graceful stop sends
	// SIGINT and falls back to a kill after the grace period.
	var (
		waitErr   error
		reaped    bool
		readyDone bool
	)
	stop := func(graceful bool) {
		if reaped {
			return
		}
		if graceful {
			_ = cmd.Process.Signal(os.Interrupt)
			select {
			case waitErr = <-waitCh:
				reaped = true
				return
			case <-time.After(onceCLIStopGrace):
			}
		}
		_ = cmd.Process.Kill()
		waitErr = <-waitCh
		reaped = true
	}
	// This also runs when onReady or the checks below end the test with
	// t.Fatal (runtime.Goexit).
	defer func() {
		stop(true)
		if !readyDone {
			_, _ = fifo.Write([]byte{0})
			<-readyCh //nolint:errcheck // only wait for the reader to stop
		}
	}()

	select {
	case err := <-readyCh:
		readyDone = true
		if err != nil {
			stop(false)
			t.Fatal(err)
		}
		if onReady != nil {
			onReady()
		}
		stop(true)
	case werr := <-waitCh:
		reaped, waitErr = true, werr
		t.Fatalf("CLI exited before coder was ready: %v\n%s", werr, output.String())
	case <-ctx.Done():
		stop(false)
		t.Fatalf("coder did not become ready: %v\n%s", ctx.Err(), output.String())
	}
	return output.Bytes(), waitErr
}

func TestOncePublicApproval(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux shell and XDG paths")
	}
	for _, tc := range []struct {
		name         string
		exit, checks int
		launch       bool
	}{
		{"unlabelled", 0, 0, false}, {"forged", 0, 1, false}, {"revoked", 1, 2, false}, {"approved", 0, 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeOnceFixtures(t, dir, 1)
			path := filepath.Join(dir, "gh")
			if err := os.Rename(path, path+"-base"); err != nil {
				t.Fatal(err)
			}
			const script = `#!/bin/sh
case "$*" in
 *LaunchVisibility*) echo '{"data":{"repository":{"visibility":"PUBLIC","nameWithOwner":"o/r"}}}' ;;
 *LaunchApproval*)
   actor=owner
   if [ "$BATCH" = forged ] || { [ "$BATCH" = revoked ] && [ -f "$EVENTS.grant" ]; }; then actor=other; fi
   echo checked >> "$EVENTS.grant"
   printf '{"data":{"viewer":{"login":"owner"},"repository":{"nameWithOwner":"o/r","visibility":"PUBLIC","viewerPermission":"ADMIN","issue":{"number":1,"title":"task","body":"","state":"OPEN","lastEditedAt":null,"labels":{"nodes":[{"name":"agent:ready"}],"pageInfo":{"hasNextPage":false}},"timelineItems":{"nodes":[{"__typename":"LabeledEvent","actor":{"login":"%s"},"label":{"name":"agent:ready"},"createdAt":"2026-01-02T00:00:00Z"}]}}}}}\n' "$actor" ;;
 "api repos/o/r/issues?"*)
   if [ "$BATCH" = unlabelled ]; then echo '[{"number":1,"title":"task","state":"open"}]'
   else echo '[{"number":1,"title":"task","state":"open","labels":[{"name":"agent:ready"}]}]'; fi ;;
 *) exec gh-base "$@" ;;
esac
`
			if err := os.WriteFile(path, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(`#!/bin/sh
echo launched >> "$EVENTS"
echo '{"type":"result","subtype":"success","is_error":false,"structured_output":{"status":"success","prUrl":null,"branch":"feat/test","summary":"ok"}}'
`), 0700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			cmd := onceCLICommand(ctx, dir, tc.name, "--once")
			out, err := cmd.CombinedOutput()
			events, _ := os.ReadFile(filepath.Join(dir, "events"))
			grants, _ := os.ReadFile(filepath.Join(dir, "events.grant"))
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != tc.exit || bytes.Count(grants, []byte("checked")) != tc.checks || bytes.Contains(events, []byte("launched")) != tc.launch {
				t.Fatalf("exit %v, events %s, checks %s\n%s", err, events, grants, out)
			}
		})
	}
}
