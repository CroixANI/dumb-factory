package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"dumb-factory/internal/delivery"
	"dumb-factory/internal/git"
	"dumb-factory/internal/store"
)

const resumeCLIHead = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func TestResumeCLIStandaloneReport(t *testing.T) {
	busy := fmt.Errorf("local checkout: %w", git.ErrBranchBusy)
	diverged := fmt.Errorf("local ref: %w", git.ErrBranchDiverged)
	unsupported := fmt.Errorf("reconcile checkpoint: %w", delivery.ErrResumeRecordUnsupported)
	ioError := fmt.Errorf("storage unavailable: %w", os.ErrPermission)
	checkout := delivery.ResumeStepCheckout
	checkpoint := delivery.ResumeStepCheckpoint
	for _, tc := range []struct {
		name, disposition string
		action            delivery.ResumeAction
		reason            delivery.ResumeStepReason
		err, cleanupErr   error
		wantMessage       string
		code              int
	}{
		{name: "ready", disposition: "completed", wantMessage: "completed through verified Ready", code: exitOK},
		{name: "ready with failed cleanup", cleanupErr: ioError, disposition: "ready-cleanup-failed",
			wantMessage: "reached verified Ready. Local worktree cleanup failed. Do not retry resume.", code: exitFailure},
		{name: "busy checkout", reason: checkout, err: busy, disposition: "refused", code: exitFailure},
		{name: "diverged checkout", reason: checkout, err: diverged, disposition: "refused", code: exitFailure},
		{name: "busy branch on direct PushFix restart", action: delivery.ResumeActionPushFix, err: busy,
			disposition: "refused", code: exitFailure},
		{name: "busy branch and uncertain push on restart", action: delivery.ResumeActionPushFix,
			err: errors.Join(delivery.ErrResumeFixPushUnconfirmed, busy), disposition: "failed", code: exitFailure},
		{name: "checkout guard joined with an I/O failure", reason: checkout, err: errors.Join(busy, ioError),
			disposition: "failed", wantMessage: "storage unavailable", code: exitFailure},
		{name: "failed checkout read", reason: checkout, err: ioError, disposition: "failed", code: exitFailure},
		{name: "failed checkpoint write", reason: checkpoint, err: ioError, disposition: "failed", code: exitFailure},
		{name: "policy refusal", err: &delivery.ResumeRefusal{Code: delivery.ResumeRefusedHeadChanged}, disposition: "refused", code: exitFailure},
		{name: "unsupported checkpoint", err: unsupported, disposition: "refused", code: exitFailure},
		{name: "unsupported checkpoint and write failure", err: fmt.Errorf("promotion: %w", errors.Join(unsupported, ioError)),
			disposition: "failed", wantMessage: "storage unavailable", code: exitFailure},
		{name: "uncertain push and new refusal", err: errors.Join(delivery.ErrResumeFixPushUnconfirmed,
			&delivery.ResumeRefusal{Code: delivery.ResumeRefusedHeadChanged}), disposition: "failed", code: exitFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&out, nil))
			report := resumeReport{pr: 42, head: resumeCLIHead, disposition: "failed"}
			result := delivery.ResumeResult{Action: tc.action}
			if tc.reason != "" {
				result.LastStep = delivery.ResumeStepResult{Outcome: delivery.ResumeStepRefused, Reason: tc.reason, Err: tc.err}
			}
			err := report.finishStandalone(result, tc.err, tc.cleanupErr)
			if code := report.log(logger, err); code != tc.code ||
				!strings.Contains(out.String(), "pr=42 expected_sha="+resumeCLIHead+" disposition="+tc.disposition) ||
				!strings.Contains(out.String(), tc.wantMessage) {
				t.Fatalf("exit = %d, output = %s", code, &out)
			}
		})
	}
}

func TestResumeCLIInvalidArguments(t *testing.T) {
	tests := map[string][]string{
		"missing number":   {"resume"},
		"missing value":    {"resume", "--pr"},
		"zero":             {"resume", "--pr", "0"},
		"negative":         {"resume", "--pr=-1"},
		"suffix":           {"resume", "--pr", "42abc"},
		"plus":             {"resume", "--pr", "+42"},
		"whitespace":       {"resume", "--pr", " 42"},
		"hex":              {"resume", "--pr", "0x2a"},
		"overflow":         {"resume", "--pr", "2147483648"},
		"repeated":         {"resume", "--pr=42", "--pr", "42"},
		"positional":       {"resume", "42"},
		"trailing":         {"resume", "--pr", "42", "extra"},
		"unknown":          {"resume", "--pr=42", "--extra"},
		"once after":       {"resume", "--pr=42", "--once=false"},
		"once before":      {"--once=false", "resume", "--pr=42"},
		"slots before":     {"--slots=3", "resume", "--pr=42"},
		"slots after":      {"resume", "--pr=42", "--slots=3"},
		"dashboard before": {"--ui=127.0.0.1:8080", "resume", "--pr=42"},
		"dashboard after":  {"resume", "--pr=42", "--ui=127.0.0.1:8080"},
	}
	for name, args := range tests {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cmd := onceCLICommand(ctx, dir, "", args...)
			out, err := cmd.CombinedOutput()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != exitUsage {
				t.Fatalf("exit = %v, output = %s", err, out)
			}
			assertResumeCLIAbsent(t, filepath.Join(dir, "dumb-factory"))
		})
	}
}

func TestResumeCLIOwnershipAndObservationFailures(t *testing.T) {
	for _, tc := range []struct {
		name, diagnostic string
	}{
		{"lock error", "acquire repository lock"},
		{"wrong checkout", "verify local checkout"},
		{"foreign PR", "did not return the requested PR identity"},
		{"short SHA", "did not return the requested PR identity"},
		{"no mailbox", "disposition=refused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeResumeCLIFixtures(t)
			switch tc.name {
			case "lock error":
				writeResumeCLIFile(t, dir, "dumb-factory", "", 0600)
			case "no mailbox":
				holdResumeCLILock(t, dir)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cmd := onceCLICommand(ctx, dir, tc.name, "resume", "--pr=42")
			out, err := cmd.CombinedOutput()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != exitFailure ||
				!strings.Contains(string(out), tc.diagnostic) || strings.Contains(string(out), "request_id=") {
				t.Fatalf("exit = %v, output = %s", err, out)
			}
			switch tc.name {
			case "lock error":
				assertResumeCLIAbsent(t, filepath.Join(dir, "events"))
			case "wrong checkout":
				assertResumeCLINoRuntime(t, dir)
				assertResumeCLICommands(t, dir, "git rev-parse --show-toplevel\ngit remote get-url --all origin\n")
			default:
				assertResumeCLINoRuntime(t, dir)
				assertResumeCLIReads(t, dir, "")
			}
		})
	}
}

func TestResumeCLIMailbox(t *testing.T) {
	for _, tc := range []struct {
		name        string
		disposition store.ResumeDisposition
		code        int
	}{
		{"accepted", store.ResumeAccepted, exitOK},
		{"busy", store.ResumeBusy, exitFailure},
		{"refused", store.ResumeRefused, exitFailure},
		{"lost reply", store.ResumeAccepted, exitFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeResumeCLIFixtures(t)
			writeResumeCLIFile(t, dir, "config.json", `{"repo":"o/r","coder":"claude"}`, 0600)
			lock := holdResumeCLILock(t, dir)
			mb, err := lock.StartResumeMailbox()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = mb.Close() }()

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cmd := onceCLICommand(ctx, dir, "", "--config=unused.json", "--debug", "resume", "--config", "config.json", "--pr", "42")
			var output strings.Builder
			cmd.Stdout, cmd.Stderr = &output, &output
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if cmd.ProcessState == nil {
					_ = cmd.Process.Kill()
					_ = cmd.Wait()
				}
			}()
			admission := waitResumeCLIAdmission(ctx, t, mb)
			req := admission.Request()
			if req.Repository != "o/r" || req.PR != 42 || req.ObservedSHA != resumeCLIHead {
				t.Fatalf("unexpected request: %+v", req)
			}
			mailboxDir := filepath.Join(filepath.Dir(lock.Path()), "resume-mailbox")
			want := string(tc.disposition)
			if tc.name == "lost reply" {
				want = "unconfirmed"
				if err := os.Mkdir(filepath.Join(mailboxDir, "reply-"+req.ID+".json"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			disposition, err := admission.Resolve(ctx, func() store.ResumeDisposition { return tc.disposition })
			if disposition != tc.disposition || (err != nil) != (tc.name == "lost reply") {
				t.Fatalf("resolve = %s, %v", disposition, err)
			}
			if tc.name == "lost reply" {
				// The accepting owner can exit before the client learns the
				// result. Even with the lock free, the client only waits.
				if err := mb.Close(); err != nil {
					t.Fatal(err)
				}
				if err := lock.Release(); err != nil {
					t.Fatal(err)
				}
				if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
					t.Fatal(err)
				}
			}
			err = cmd.Wait()
			out := output.String()
			if cmd.ProcessState.ExitCode() != tc.code || !strings.Contains(out, "disposition="+want) ||
				!strings.Contains(out, "request_id="+req.ID) || !strings.Contains(out, "pr=42 expected_sha="+resumeCLIHead) ||
				strings.Contains(out, "completed") {
				t.Fatalf("exit = %v, output = %s", err, out)
			}
			requests, err := filepath.Glob(filepath.Join(mailboxDir, "request-*.json"))
			if err != nil || len(requests) != 1 {
				t.Fatalf("published requests = %v, %v", requests, err)
			}
			assertResumeCLIAbsent(t, filepath.Join(filepath.Dir(lock.Path()), store.StateFileName))
			assertResumeCLINoRuntime(t, dir)
			assertResumeCLIReads(t, dir, "")
		})
	}
}

func TestResumeCLIStandaloneRequiresReviewerBeforeResources(t *testing.T) {
	dir := writeResumeCLIFixtures(t)
	writeResumeCLIFile(t, dir, "config.json", `{"repo":"o/r","coder":"claude"}`, 0600)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := onceCLICommand(ctx, dir, "", "resume", "--pr=42")
	out, err := cmd.CombinedOutput()
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != exitFailure ||
		!strings.Contains(string(out), "no reviewer is configured for foreground resume") ||
		!strings.Contains(string(out), "expected_sha="+resumeCLIHead+" disposition=refused") {
		t.Fatalf("exit = %v, output = %s", err, out)
	}
	assertResumeCLIReads(t, dir, "")
	assertResumeCLINoRuntime(t, dir)
	assertResumeCLIAbsent(t, filepath.Join(dir, "dumb-factory", "o", "r", store.ReviewRecordsDirName))
	holdResumeCLILock(t, dir)
}

func TestResumeCLIStandaloneCancellation(t *testing.T) {
	dir := writeResumeCLIFixtures(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := onceCLICommand(ctx, dir, "block eligibility", "resume", "--pr=42")
	out, err := runUntilCoderReady(ctx, t, cmd, dir, func() {
		lock, err := store.AcquireRepoLock(dir, "o", "r")
		if !errors.Is(err, store.ErrRepoLocked) {
			_ = lock.Release()
			t.Fatalf("repository ownership while resume is running = %v", err)
		}
	})
	if cmd.ProcessState.ExitCode() != exitFailure || !strings.Contains(string(out), "disposition=canceled") ||
		!strings.Contains(string(out), "expected_sha="+resumeCLIHead) {
		t.Fatalf("exit = %v, output = %s", err, out)
	}
	assertResumeCLIReads(t, dir, "gh eligibility\n")
	assertResumeCLIAbsent(t, filepath.Join(dir, "dumb-factory", "o", "r", "resume-mailbox"))
	runtimeDirs, err := os.ReadDir(filepath.Join(dir, "dumb-factory", "o-r"))
	if err != nil || len(runtimeDirs) != 0 {
		t.Fatalf("runtime directories after shutdown = %v, %v", runtimeDirs, err)
	}
	holdResumeCLILock(t, dir)
	st, err := store.Open(dir, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	state, err := st.ReadState()
	if err != nil || state.Status != store.ProcessStopped || state.Slots != 1 {
		t.Fatalf("final state = %+v, %v", state, err)
	}
	ids, err := st.RunIDs()
	if err != nil || len(ids) != 1 {
		t.Fatalf("resume run IDs = %v, %v", ids, err)
	}
	run, err := st.ReadSummary(ids[0])
	if err != nil || run.Kind != store.KindResume || run.Status != store.StatusInterrupted ||
		run.PRURL != "https://github.com/o/r/pull/42" || len(run.Steps) != 0 {
		t.Fatalf("resume run = %+v, %v", run, err)
	}
}

func writeResumeCLIFixtures(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux shell and XDG paths")
	}
	dir := t.TempDir()
	writeResumeCLIFile(t, dir, "config.json", `{"repo":"o/r","workflow_skill":"skill.md","coder":"claude","reviewer":"claude","slots":3,"auto_close_features":true,"auto_close_milestone":true,"auto_archive_openspec":true}`, 0600)
	writeResumeCLIFile(t, dir, "git", `#!/bin/sh
if [ "$1" = -C ]; then shift 2; fi
printf 'git %s\n' "$*" >> "$EVENTS"
case "$*" in
 "rev-parse --show-toplevel") pwd ;;
 "remote get-url --all origin")
   if [ "$BATCH" = "wrong checkout" ]; then echo https://github.com/o/other.git; else echo https://github.com/o/r.git; fi ;;
 "remote get-url --push --all origin") echo https://github.com/o/r.git ;;
 *) exit 99 ;;
esac
`, 0700)
	writeResumeCLIFile(t, dir, "gh", `#!/bin/sh
case "$1 $2 $3 $4 $5 $6" in
 "pr view 42 --repo o/r --json")
   printf 'gh observe 42\n' >> "$EVENTS"
   url=https://github.com/o/r/pull/42
   head=`+resumeCLIHead+`
   case "$BATCH" in
    "foreign PR") url=https://github.com/o/other/pull/42 ;;
    "short SHA") head=aaaaaaaa ;;
   esac
   printf '{"number":42,"url":"%s","state":"OPEN","headRefOid":"%s"}\n' "$url" "$head" ;;
 "api graphql "*)
   if [ "$BATCH" = "block eligibility" ]; then
     printf 'gh eligibility\n' >> "$EVENTS"
     printf 'ready\n' > "$READY"
     exec /bin/cat "$BLOCK"
   fi
   exit 99 ;;
 *) printf 'unexpected gh %s\n' "$*" >> "$EVENTS"; exit 99 ;;
esac
`, 0700)
	writeResumeCLIFile(t, dir, "claude", "#!/bin/sh\nprintf 'harness\\n' >> \"$EVENTS\"\nexit 99\n", 0700)
	return dir
}

func writeResumeCLIFile(t *testing.T, dir, name, body string, perm os.FileMode) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), perm); err != nil {
		t.Fatal(err)
	}
}

func holdResumeCLILock(t *testing.T, dir string) *store.RepoLock {
	t.Helper()
	lock, err := store.AcquireRepoLock(dir, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Release() })
	return lock
}

func waitResumeCLIAdmission(ctx context.Context, t *testing.T, mb *store.ResumeMailbox) *store.ResumeAdmission {
	t.Helper()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		admissions, err := mb.Scan(ctx)
		if err != nil || len(admissions) > 1 {
			t.Fatalf("scan = %v, %v", admissions, err)
		}
		if len(admissions) == 1 {
			return admissions[0]
		}
		select {
		case <-ctx.Done():
			t.Fatal("no resume request was published")
		case <-ticker.C:
		}
	}
}

func assertResumeCLIAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s: expected absent, stat = %v", path, err)
	}
}

func assertResumeCLINoRuntime(t *testing.T, dir string) {
	t.Helper()
	assertResumeCLIAbsent(t, filepath.Join(dir, "dumb-factory", "o-r"))
	assertResumeCLIAbsent(t, filepath.Join(dir, "dumb-factory", "o", "r", store.StateFileName))
}

func assertResumeCLIReads(t *testing.T, dir, extra string) {
	t.Helper()
	assertResumeCLICommands(t, dir, "git rev-parse --show-toplevel\ngit remote get-url --all origin\ngit remote get-url --push --all origin\ngh observe 42\n"+extra)
}

func assertResumeCLICommands(t *testing.T, dir, want string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "events"))
	if err != nil || string(data) != want {
		t.Fatalf("commands = %q, %v\nwant %q", data, err, want)
	}
}
