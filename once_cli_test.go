package main

import (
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			write := func(name, content string, mode os.FileMode) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), mode); err != nil {
					t.Fatal(err)
				}
			}
			write("config.json", `{"repo":"o/r","log_dir":"logs","workflow_skill":"skill.md","coder":"claude","slots":2,"poll_interval":1}`, 0600)
			write("skill.md", "offline test", 0600)
			write("git", `#!/bin/sh
if [ "$1" = -C ]; then shift 2; fi
case "$1 $2" in
 "rev-parse --show-toplevel") pwd ;;
 "worktree add") /bin/mkdir -p "$4" ;;
 "worktree remove") printf "cleanup %s\n" "$4" >> "$EVENTS" ;;
 "symbolic-ref "*) echo refs/heads/feat/test ;;
 "remote get-url") echo https://github.com/o/r.git ;;
 "rev-parse "*) echo aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa ;;
 "rev-list "*) echo 1 ;;
esac
`, 0700)
			write("gh", `#!/bin/sh
case "$1 $2" in
 "api graphql") number=1; for arg do case "$arg" in number=*) number=${arg#number=} ;; esac; done; printf '{"data":{"repository":{"issue":{"number":%s,"state":"OPEN","timelineItems":{"totalCount":0},"blockedBy":{"pageInfo":{"hasNextPage":false},"nodes":[]}},"pullRequests":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}\n' "$number" ;;
 "api repos/o/r/pulls?"*) printf "pulls\n" >> "$EVENTS"; echo '[]' ;;
 "api repos/o/r/issues?"*) printf "discovery\n" >> "$EVENTS"; if [ "$BATCH" = empty ]; then echo '[]'; elif [ "$BATCH" = mixed ]; then echo '[{"number":1,"title":"task","state":"open"},{"number":2,"title":"task","state":"open"}]'; else echo '[{"number":1,"title":"task","state":"open"}]'; fi ;;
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
 failed) exit 1 ;;
 mixed) case "$PWD" in */issue-2) exit 1 ;; esac; echo '{"type":"result","subtype":"success","is_error":false,"structured_output":{"status":"success","prUrl":null,"branch":"feat/test","summary":"ok"}}' ;;
 merged) echo '{"type":"result","subtype":"success","is_error":false,"structured_output":{"status":"success","prUrl":null,"branch":"feat/test","summary":"ok"}}' ;;
esac
`, 0700)
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestHelperProcessRun$", "--", "--config", filepath.Join(dir, "config.json"), "--once") //nolint:gosec // test binary
			cmd.Dir = dir
			cmd.Env = []string{"HOME=" + os.Getenv("HOME"), "XDG_CONFIG_HOME=" + os.Getenv("XDG_CONFIG_HOME"), helperRunEnv + "=1", "BATCH=" + tc.name, "EVENTS=" + filepath.Join(dir, "events"), "PATH=" + dir, "XDG_CACHE_HOME=" + dir, "XDG_STATE_HOME=" + dir, "XDG_DATA_HOME=" + dir}
			out, err := cmd.CombinedOutput()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != tc.code {
				t.Fatalf("exit: %v\n%s", err, out)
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
				if len(eventLines) != 4 || eventLines[0] != "discovery" || eventLines[3] != "pulls" ||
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
