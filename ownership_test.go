package main

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"dumb-factory/internal/store"
)

func bufLogger() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return slog.New(slog.NewTextHandler(&buf, nil)), &buf
}

func TestAcquireOwnership(t *testing.T) {
	root := t.TempDir()
	stateRoot := func() (string, error) { return root, nil }

	logger, _ := bufLogger()
	owner, code := acquireOwnership(logger, stateRoot, "A-B", "C")
	if owner == nil || code != exitOK {
		t.Fatalf("first acquire = %v, %d", owner, code)
	}

	// A duplicate (another clone, case-insensitive) is refused with a
	// repository-specific diagnostic.
	logger, buf := bufLogger()
	dup, code := acquireOwnership(logger, stateRoot, "a-b", "c")
	if dup != nil || code != exitFailure {
		t.Fatalf("duplicate acquire = %v, %d; want nil, %d", dup, code, exitFailure)
	}
	if out := buf.String(); !strings.Contains(out, "already owns this repository") || !strings.Contains(out, "repo=a-b/c") {
		t.Errorf("duplicate diagnostic = %q", out)
	}

	// A different repository with a colliding joined name runs alongside.
	logger, _ = bufLogger()
	other, code := acquireOwnership(logger, stateRoot, "a", "b-c")
	if other == nil || code != exitOK {
		t.Fatalf("other repository acquire = %v, %d", other, code)
	}
	_ = other.Release()

	// Clean release lets a new invocation start.
	if err := owner.Release(); err != nil {
		t.Fatal(err)
	}
	logger, _ = bufLogger()
	again, code := acquireOwnership(logger, stateRoot, "a-b", "c")
	if again == nil || code != exitOK {
		t.Fatalf("reacquire = %v, %d", again, code)
	}
	_ = again.Release()
}

func TestAcquireOwnershipNonContentionErrors(t *testing.T) {
	logger, buf := bufLogger()
	l, code := acquireOwnership(logger, func() (string, error) { return "", errors.New("no home") }, "o", "r")
	if l != nil || code != exitFailure {
		t.Fatalf("state root failure = %v, %d", l, code)
	}
	if strings.Contains(buf.String(), "already owns") {
		t.Errorf("state root failure claimed contention: %q", buf.String())
	}

	logger, buf = bufLogger()
	root := t.TempDir()
	l, code = acquireOwnership(logger, func() (string, error) { return root, nil }, "o", "..")
	if l != nil || code != exitFailure {
		t.Fatalf("invalid repo = %v, %d", l, code)
	}
	if strings.Contains(buf.String(), "already owns") {
		t.Errorf("invalid repo claimed contention: %q", buf.String())
	}
}

// TestDuplicateLaunchExitsBeforeWork runs the full CLI while another owner
// holds the repository lock and checks that both modes exit 1 before running
// git or gh and before creating a runtime directory.
func TestDuplicateLaunchExitsBeforeWork(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses XDG_STATE_HOME and shell stubs")
	}
	state := t.TempDir()
	held, err := store.AcquireRepoLock(state, "a-b", "c")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Release() })

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"repo":"A-B/C","slots":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "bin")
	marker := filepath.Join(dir, "invoked")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"git", "gh"} {
		script := "#!/bin/sh\necho " + name + " >> '" + marker + "'\nexit 1\n"
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o700); err != nil { //nolint:gosec // test stub must be executable
			t.Fatal(err)
		}
	}

	for _, mode := range [][]string{nil, {"--once"}} {
		t.Run("args="+strings.Join(mode, ","), func(t *testing.T) {
			cache := t.TempDir()
			args := append([]string{"-test.run=^TestHelperProcessRun$", "--", "--config", cfgPath}, mode...)
			cmd := exec.Command(os.Args[0], args...) //nolint:gosec // re-executes the test binary
			cmd.Env = append(os.Environ(),
				helperRunEnv+"=1",
				"XDG_STATE_HOME="+state,
				"XDG_CACHE_HOME="+cache,
				"PATH="+bin,
			)
			cmd.Stdin = strings.NewReader("")
			out, err := cmd.CombinedOutput()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) {
				t.Fatalf("expected exit error, got %v:\n%s", err, out)
			}
			if code := exitErr.ExitCode(); code != exitFailure {
				t.Errorf("exit code = %d, want %d:\n%s", code, exitFailure, out)
			}
			if !strings.Contains(string(out), "already owns this repository") || !strings.Contains(string(out), "repo=A-B/C") {
				t.Errorf("missing repository diagnostic:\n%s", out)
			}
			if data, err := os.ReadFile(marker); err == nil {
				t.Errorf("duplicate ran external commands: %q", data)
			}
			entries, err := os.ReadDir(cache)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Errorf("duplicate created runtime state: %v", entries)
			}
		})
	}
}
