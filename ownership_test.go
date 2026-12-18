package main

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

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
	owner, code := acquireOwnership(logger, io.Discard, time.Now, stateRoot, "A-B", "C")
	if owner == nil || code != exitOK {
		t.Fatalf("first acquire = %v, %d", owner, code)
	}

	// A duplicate (another clone, case-insensitive) is refused with a
	// repository-specific diagnostic.
	logger, buf := bufLogger()
	dup, code := acquireOwnership(logger, io.Discard, time.Now, stateRoot, "a-b", "c")
	if dup != nil || code != exitFailure {
		t.Fatalf("duplicate acquire = %v, %d; want nil, %d", dup, code, exitFailure)
	}
	if out := buf.String(); !strings.Contains(out, "already owns this repository") || !strings.Contains(out, "repo=a-b/c") {
		t.Errorf("duplicate diagnostic = %q", out)
	}

	// A different repository with a colliding joined name runs alongside.
	logger, _ = bufLogger()
	other, code := acquireOwnership(logger, io.Discard, time.Now, stateRoot, "a", "b-c")
	if other == nil || code != exitOK {
		t.Fatalf("other repository acquire = %v, %d", other, code)
	}
	_ = other.Release()

	// Clean release lets a new invocation start.
	if err := owner.Release(); err != nil {
		t.Fatal(err)
	}
	logger, _ = bufLogger()
	again, code := acquireOwnership(logger, io.Discard, time.Now, stateRoot, "a-b", "c")
	if again == nil || code != exitOK {
		t.Fatalf("reacquire = %v, %d", again, code)
	}
	_ = again.Release()
}

func TestAcquireOwnershipNonContentionErrors(t *testing.T) {
	logger, buf := bufLogger()
	l, code := acquireOwnership(logger, io.Discard, time.Now, func() (string, error) { return "", errors.New("no home") }, "o", "r")
	if l != nil || code != exitFailure {
		t.Fatalf("state root failure = %v, %d", l, code)
	}
	if strings.Contains(buf.String(), "already owns") {
		t.Errorf("state root failure claimed contention: %q", buf.String())
	}

	logger, buf = bufLogger()
	root := t.TempDir()
	l, code = acquireOwnership(logger, io.Discard, time.Now, func() (string, error) { return root, nil }, "o", "..")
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
	// The owner's heartbeat stays recent while the duplicates run.
	statePath := writeOwnerState(t, state, time.Now())
	stateBefore, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	stateEntries := strings.Join(dirNames(t, filepath.Dir(statePath)), ",")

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
			if !strings.Contains(string(out), "Last observation") || !strings.Contains(string(out), "pid 31337") ||
				!strings.Contains(string(out), "slot 1: issue #7 provider claude stage reviewing") {
				t.Errorf("missing owner status:\n%s", out)
			}
			after, err := os.ReadFile(statePath)
			if err != nil || !bytes.Equal(stateBefore, after) {
				t.Errorf("duplicate changed state.json: %v", err)
			}
			if names := dirNames(t, filepath.Dir(statePath)); strings.Join(names, ",") != stateEntries {
				t.Errorf("duplicate changed the state directory: %v, want %s", names, stateEntries)
			}
		})
	}
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// writeOwnerState publishes a running state.json for a-b/c under root as a
// live owner would and returns its path.
func writeOwnerState(t *testing.T, root string, heartbeat time.Time) string {
	t.Helper()
	s, err := store.Open(root, "a-b", "c")
	if err != nil {
		t.Fatal(err)
	}
	started := heartbeat.Add(-time.Hour)
	st := store.FactoryState{
		SchemaVersion: store.StateSchemaVersion,
		Repository:    "a-b/c",
		PID:           31337,
		StartedAt:     started,
		HeartbeatAt:   heartbeat,
		Status:        store.ProcessRunning,
		Slots:         2,
		BusySlots:     1,
		SlotActivity: []store.SlotState{
			{Slot: 1, Busy: true, Kind: store.KindIssue, IssueNumber: 7, Provider: "claude", Stage: store.StageReviewing, StartedAt: &started},
			{Slot: 2},
		},
	}
	if err := s.WriteState(st); err != nil {
		t.Fatal(err)
	}
	return s.StatePath()
}

func TestAcquireOwnershipReportsContention(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name      string
		age       time.Duration
		want      []string
		forbidden []string
	}{
		{"recent at boundary", 30 * time.Second, []string{"Last observation 30s ago: pid 31337", "slot 1: issue #7 provider claude stage reviewing", "slot 2: idle"}, []string{"stale"}},
		{"stale", 31 * time.Second, []string{"may be stale", "pid 31337"}, nil},
		{"future", -time.Second, []string{"Status unavailable"}, []string{"31337", "slot"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			stateRoot := func() (string, error) { return root, nil }
			held, err := store.AcquireRepoLock(root, "a-b", "c")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = held.Release() }()
			path := writeOwnerState(t, root, now.Add(-tc.age))
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}

			logger, _ := bufLogger()
			var stderr bytes.Buffer
			l, code := acquireOwnership(logger, &stderr, func() time.Time { return now }, stateRoot, "A-B", "C")
			if l != nil || code != exitFailure {
				t.Fatalf("contended acquire = %v, %d", l, code)
			}
			out := stderr.String()
			if !strings.Contains(out, "repository a-b/c is already owned") {
				t.Errorf("stderr misses repository:\n%s", out)
			}
			for _, w := range tc.want {
				if !strings.Contains(out, w) {
					t.Errorf("stderr misses %q:\n%s", w, out)
				}
			}
			for _, f := range tc.forbidden {
				if strings.Contains(out, f) {
					t.Errorf("stderr shows %q:\n%s", f, out)
				}
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Errorf("contention changed state.json: %v", err)
			}
		})
	}
}

// TestAcquireOwnershipIgnoresSnapshotWithoutContention checks that a snapshot
// never decides ownership: a recent heartbeat left by a crashed owner does not
// block a restart, and unrelated lock errors report no owner status.
func TestAcquireOwnershipIgnoresSnapshotWithoutContention(t *testing.T) {
	now := time.Now()
	root := t.TempDir()
	stateRoot := func() (string, error) { return root, nil }
	writeOwnerState(t, root, now)

	logger, buf := bufLogger()
	var stderr bytes.Buffer
	l, code := acquireOwnership(logger, &stderr, func() time.Time { return now }, stateRoot, "a-b", "c")
	if l == nil || code != exitOK {
		t.Fatalf("restart after crash = %v, %d: %s", l, code, buf)
	}
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
	if stderr.Len() != 0 {
		t.Errorf("successful restart reported status:\n%s", stderr.String())
	}

	// A lock path that cannot be opened is a startup failure, not contention.
	lockPath, err := store.LockPath(root, "a-b", "c")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(lockPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(lockPath, 0o700); err != nil {
		t.Fatal(err)
	}
	logger, buf = bufLogger()
	l, code = acquireOwnership(logger, &stderr, func() time.Time { return now }, stateRoot, "a-b", "c")
	if l != nil || code != exitFailure {
		t.Fatalf("lock error = %v, %d", l, code)
	}
	if stderr.Len() != 0 || strings.Contains(buf.String(), "already owns") {
		t.Errorf("unrelated lock error claimed contention: stderr=%q log=%q", stderr.String(), buf.String())
	}
}
