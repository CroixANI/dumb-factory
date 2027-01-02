package store

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"dumb-factory/internal/atomicfile"
)

func mustAcquireSession(t *testing.T, root, provider, id string) *SessionLock {
	t.Helper()
	l, err := AcquireSessionLock(root, provider, id)
	if err != nil {
		t.Fatalf("AcquireSessionLock(%s, %s): %v", provider, id, err)
	}
	t.Cleanup(func() { _ = l.Release() })
	return l
}

func wantSessionLocked(t *testing.T, root, provider, id string) {
	t.Helper()
	l, err := AcquireSessionLock(root, provider, id)
	if err == nil {
		_ = l.Release()
		t.Fatalf("AcquireSessionLock(%s, %s) succeeded, want contention", provider, id)
	}
	if !errors.Is(err, ErrSessionLocked) {
		t.Fatalf("AcquireSessionLock(%s, %s) = %v, want ErrSessionLocked", provider, id, err)
	}
	if l != nil {
		t.Fatal("loser received a session lock")
	}
}

func mustReplaceSession(t *testing.T, l *SessionLock, r SessionRecord) {
	t.Helper()
	if err := l.Replace(r); err != nil {
		t.Fatalf("Replace: %v", err)
	}
}

func mustReadSessionRecord(t *testing.T, path string) SessionRecord {
	t.Helper()
	r, err := ReadSessionRecord(path)
	if err != nil {
		t.Fatalf("ReadSessionRecord: %v", err)
	}
	return r
}

func sessionDirNames(t *testing.T, root string) []string {
	t.Helper()
	dir, err := SessionsDir(root)
	if err != nil {
		t.Fatal(err)
	}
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

func TestSessionLockStoresRecordUnderSessionsDirectory(t *testing.T) {
	root := t.TempDir()
	r := sampleSessionRecord()
	l := mustAcquireSession(t, root, r.Provider, r.SessionID)
	wantPath := filepath.Join(root, AppDirName, SessionsDirName, "claude-"+r.SessionID+".json")
	if got, err := SessionRecordPath(root, r.Provider, r.SessionID); err != nil || got != wantPath || l.RecordPath() != wantPath {
		t.Fatalf("record path = %q, %q, %v, want %q", got, l.RecordPath(), err, wantPath)
	}
	if _, found, err := l.Read(); err != nil || found {
		t.Fatalf("Read before the first recording = %v, %v, want no record", found, err)
	}
	mustReplaceSession(t, l, r)
	if got, found, err := l.Read(); err != nil || !found || !reflect.DeepEqual(got, r) {
		t.Fatalf("Read = %#v, %v, %v, want the replaced record", got, found, err)
	}
	if got := mustReadSessionRecord(t, wantPath); !reflect.DeepEqual(got, r) {
		t.Fatalf("ReadSessionRecord = %#v, want %#v", got, r)
	}
	want := []string{"claude-" + r.SessionID + ".json", "claude-" + r.SessionID + ".lock"}
	if got := sessionDirNames(t, root); !reflect.DeepEqual(got, want) {
		t.Fatalf("session directory = %v, want %v", got, want)
	}
	if runtime.GOOS == "windows" {
		return
	}
	for path, perm := range map[string]os.FileMode{
		wantPath:                        FilePerm,
		filepath.Dir(wantPath):          DirPerm,
		filepath.Join(root, AppDirName): DirPerm,
		filepath.Join(filepath.Dir(wantPath), "claude-"+r.SessionID+".lock"): FilePerm,
	} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != perm {
			t.Errorf("%s mode = %o, want %o", path, got, perm)
		}
	}
}

func TestSessionLockOverlappingCommandsForOneRoot(t *testing.T) {
	root := t.TempDir()
	r := sampleSessionRecord()
	first := mustAcquireSession(t, root, r.Provider, r.SessionID)
	mustReplaceSession(t, first, r)
	wantSessionLocked(t, root, r.Provider, r.SessionID)

	if err := first.Release(); err != nil {
		t.Fatal(err)
	}
	if err := first.Release(); err != nil {
		t.Fatalf("second Release = %v", err)
	}
	if err := first.Replace(r); !errors.Is(err, ErrSessionLockNotHeld) {
		t.Fatalf("Replace after Release = %v, want ErrSessionLockNotHeld", err)
	}
	if _, _, err := first.Read(); !errors.Is(err, ErrSessionLockNotHeld) {
		t.Fatalf("Read after Release = %v, want ErrSessionLockNotHeld", err)
	}
	second := mustAcquireSession(t, root, r.Provider, r.SessionID)
	if got, found, err := second.Read(); err != nil || !found || !reflect.DeepEqual(got, r) {
		t.Fatalf("next command reads %#v, %v, %v, want the first result", got, found, err)
	}
}

func TestSessionLockConcurrentCommands(t *testing.T) {
	root := t.TempDir()
	r := sampleSessionRecord()
	const n = 16
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		winners []*SessionLock
		other   []error
	)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			l, err := AcquireSessionLock(root, r.Provider, r.SessionID)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				winners = append(winners, l)
			case !errors.Is(err, ErrSessionLocked):
				other = append(other, err)
			}
		}()
	}
	close(start)
	wg.Wait()
	for _, l := range winners {
		t.Cleanup(func() { _ = l.Release() })
	}
	if len(other) > 0 || len(winners) != 1 {
		t.Fatalf("winners = %d, other errors = %v, want one winner", len(winners), other)
	}
}

func TestSessionLockHeldByAnotherProcess(t *testing.T) {
	root := t.TempDir()
	cmd := startHelper(t, "session", root)
	wantSessionLocked(t, root, helperSessionProvider, helperSessionID)
	mustAcquireSession(t, root, SessionProviderClaude, helperSessionID)

	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	l := mustAcquireSession(t, root, helperSessionProvider, helperSessionID)
	mustReplaceSession(t, l, sampleCodexSessionRecord())
}

func TestSessionLockDifferentRootsAreIndependent(t *testing.T) {
	root := t.TempDir()
	claude := sampleSessionRecord()
	otherClaude := sampleSessionRecord()
	otherClaude.SessionID = "1c6a7b3f-2d4e-4f60-9bac-1d2e3f4a5b6c"
	otherClaude.Category = "review"
	codex := sampleCodexSessionRecord()
	sameIDCodex := sampleCodexSessionRecord()
	sameIDCodex.SessionID = claude.SessionID

	records := []SessionRecord{claude, otherClaude, codex, sameIDCodex}
	locks := make([]*SessionLock, len(records))
	for i, r := range records {
		locks[i] = mustAcquireSession(t, root, r.Provider, r.SessionID)
	}
	for i, r := range records {
		mustReplaceSession(t, locks[i], r)
	}
	for i, r := range records {
		if got := mustReadSessionRecord(t, locks[i].RecordPath()); !reflect.DeepEqual(got, r) {
			t.Errorf("record %d = %#v, want %#v", i, got, r)
		}
	}
	if got := len(sessionDirNames(t, root)); got != 2*len(records) {
		t.Fatalf("session directory holds %d files, want %d", got, 2*len(records))
	}
}

func TestSessionLockRejectsInvalidIdentity(t *testing.T) {
	root := t.TempDir()
	for _, tc := range [][2]string{
		{"", "abc"},
		{"gemini", "abc"},
		{"Claude", "abc"},
		{SessionProviderClaude, ""},
		{SessionProviderClaude, ".."},
		{SessionProviderClaude, "a/b"},
		{SessionProviderClaude, `a\b`},
		{SessionProviderCodex, "-abc"},
	} {
		if l, err := AcquireSessionLock(root, tc[0], tc[1]); err == nil || errors.Is(err, ErrSessionLocked) {
			_ = l.Release()
			t.Errorf("AcquireSessionLock(%q, %q) = %v, want validation error", tc[0], tc[1], err)
		}
		if _, err := SessionRecordPath(root, tc[0], tc[1]); err == nil {
			t.Errorf("SessionRecordPath(%q, %q) accepted", tc[0], tc[1])
		}
	}
	if _, err := AcquireSessionLock(" ", SessionProviderClaude, "abc"); err == nil {
		t.Error("empty state root accepted")
	}
	if _, err := os.Stat(filepath.Join(root, AppDirName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid identities created state: %v", err)
	}
}

func TestSessionLockRejectsRecordOfAnotherSession(t *testing.T) {
	root := t.TempDir()
	r := sampleSessionRecord()
	l := mustAcquireSession(t, root, r.Provider, r.SessionID)
	otherSession := r
	otherSession.SessionID = "other-session"
	otherProvider := sampleCodexSessionRecord()
	otherProvider.SessionID = r.SessionID
	for _, other := range []SessionRecord{otherSession, otherProvider} {
		if err := l.Replace(other); !errors.Is(err, ErrInvalidSessionRecord) {
			t.Errorf("Replace with %s %s = %v, want ErrInvalidSessionRecord", other.Provider, other.SessionID, err)
		}
	}
	if _, err := os.Stat(l.RecordPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rejected records were written: %v", err)
	}

	data, err := EncodeSessionRecord(otherSession)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(l.RecordPath(), data, FilePerm); err != nil {
		t.Fatal(err)
	}
	if _, found, err := l.Read(); !errors.Is(err, ErrInvalidSessionRecord) || found {
		t.Fatalf("Read of a foreign record = %v, %v, want ErrInvalidSessionRecord", found, err)
	}
	if err := os.WriteFile(l.RecordPath(), data[:len(data)/2], FilePerm); err != nil {
		t.Fatal(err)
	}
	if _, found, err := l.Read(); err == nil || found {
		t.Fatalf("Read of a damaged record = %v, %v, want an error", found, err)
	}
}

func TestSessionLockFailedWriteKeepsPreviousRecord(t *testing.T) {
	root := t.TempDir()
	r := sampleSessionRecord()
	l := mustAcquireSession(t, root, r.Provider, r.SessionID)
	mustReplaceSession(t, l, r)
	before, err := os.ReadFile(l.RecordPath())
	if err != nil {
		t.Fatal(err)
	}
	next := r
	next.Category = "review"
	next.RecordedAt = r.RecordedAt.Add(time.Hour)

	publishFailure := errors.New("synthetic publish failure")
	l.write = func(path string, data []byte) error {
		return atomicfile.Write(path, data, func(string, string) error { return publishFailure })
	}
	if err := l.Replace(next); !errors.Is(err, publishFailure) {
		t.Fatalf("Replace = %v, want the publish failure", err)
	}
	l.write = writeSharedFileAtomic
	invalid := next
	invalid.Usage = nil
	if err := l.Replace(invalid); !errors.Is(err, ErrInvalidSessionRecord) {
		t.Fatalf("Replace with an invalid record = %v, want ErrInvalidSessionRecord", err)
	}

	after, err := os.ReadFile(l.RecordPath())
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("record changed after failed writes:\n%s\nwant\n%s", after, before)
	}
	want := []string{"claude-" + r.SessionID + ".json", "claude-" + r.SessionID + ".lock"}
	if got := sessionDirNames(t, root); !reflect.DeepEqual(got, want) {
		t.Fatalf("session directory after failed writes = %v, want %v", got, want)
	}
	mustReplaceSession(t, l, next)
	if got := mustReadSessionRecord(t, l.RecordPath()); !reflect.DeepEqual(got, next) {
		t.Fatalf("record after a later write = %#v, want %#v", got, next)
	}
}

func TestSessionLockReplaceOverDirectoryFails(t *testing.T) {
	root := t.TempDir()
	r := sampleSessionRecord()
	l := mustAcquireSession(t, root, r.Provider, r.SessionID)
	if err := os.Mkdir(l.RecordPath(), DirPerm); err != nil {
		t.Fatal(err)
	}
	if err := l.Replace(r); err == nil {
		t.Fatal("Replace over a directory succeeded")
	}
	if _, _, err := l.Read(); err == nil {
		t.Fatal("Read of a directory succeeded")
	}
	want := []string{"claude-" + r.SessionID + ".json", "claude-" + r.SessionID + ".lock"}
	if got := sessionDirNames(t, root); !reflect.DeepEqual(got, want) {
		t.Fatalf("session directory = %v, want %v", got, want)
	}
}

func TestSessionLockUnwritableDirectory(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires POSIX permissions as a non-root user")
	}
	t.Run("state root", func(t *testing.T) {
		root := t.TempDir()
		if err := os.Chmod(root, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(root, DirPerm) })
		if l, err := AcquireSessionLock(root, SessionProviderClaude, "abc"); err == nil || errors.Is(err, ErrSessionLocked) {
			_ = l.Release()
			t.Fatalf("AcquireSessionLock = %v, want a non-contention error", err)
		}
	})
	t.Run("sessions directory", func(t *testing.T) {
		root := t.TempDir()
		r := sampleSessionRecord()
		l := mustAcquireSession(t, root, r.Provider, r.SessionID)
		mustReplaceSession(t, l, r)
		dir := filepath.Dir(l.RecordPath())
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, DirPerm) })
		next := r
		next.Category = "review"
		if err := l.Replace(next); err == nil || errors.Is(err, ErrSessionLocked) {
			t.Fatalf("Replace in an unwritable directory = %v, want a write error", err)
		}
		if got := mustReadSessionRecord(t, l.RecordPath()); !reflect.DeepEqual(got, r) {
			t.Fatalf("record after a failed write = %#v, want %#v", got, r)
		}
	})
}

func TestSessionLockRestrictsLooseDirectories(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX permissions")
	}
	root := t.TempDir()
	app := filepath.Join(root, AppDirName)
	sessions := filepath.Join(app, SessionsDirName)
	if err := os.MkdirAll(sessions, DirPerm); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{app, sessions} {
		if err := os.Chmod(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for attempt := 1; attempt <= 2; attempt++ {
		l := mustAcquireSession(t, root, SessionProviderClaude, "abc")
		if err := l.Release(); err != nil {
			t.Fatal(err)
		}
		for _, dir := range []string{app, sessions} {
			info, err := os.Stat(dir)
			if err != nil {
				t.Fatal(err)
			}
			if got := info.Mode().Perm(); got != DirPerm {
				t.Fatalf("attempt %d: %s mode = %o, want %o", attempt, dir, got, DirPerm)
			}
		}
	}
}

func TestSessionDirRestricted(t *testing.T) {
	for _, tc := range []struct {
		goos string
		mode os.FileMode
		want bool
	}{
		{"linux", os.ModeDir | 0o700, true},
		{"linux", os.ModeDir | 0o755, false},
		{"darwin", os.ModeDir | 0o555, false},
		{"windows", os.ModeDir | 0o777, true},
		{"windows", os.ModeDir | 0o555, true},
	} {
		if got := sessionDirRestricted(tc.goos, tc.mode); got != tc.want {
			t.Errorf("sessionDirRestricted(%s, %v) = %v, want %v", tc.goos, tc.mode, got, tc.want)
		}
	}
}

func TestRestrictSessionDirWritesOnlyLoosePermissions(t *testing.T) {
	var chmodded []string
	chmod := func(dir string, mode os.FileMode) error {
		if mode != DirPerm {
			t.Errorf("chmod %s to %o, want %o", dir, mode, DirPerm)
		}
		chmodded = append(chmodded, dir)
		return nil
	}
	dir := t.TempDir()
	if err := restrictSessionDir(dir, "windows", chmod); err != nil || len(chmodded) != 0 {
		t.Fatalf("restrictSessionDir on windows = %v, chmod calls %q, want none", err, chmodded)
	}
	if runtime.GOOS == "windows" {
		return
	}
	if err := os.Chmod(dir, DirPerm); err != nil {
		t.Fatal(err)
	}
	if err := restrictSessionDir(dir, runtime.GOOS, chmod); err != nil || len(chmodded) != 0 {
		t.Fatalf("restrictSessionDir on a private folder = %v, chmod calls %q, want none", err, chmodded)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := restrictSessionDir(dir, runtime.GOOS, chmod); err != nil || !slices.Equal(chmodded, []string{dir}) {
		t.Fatalf("restrictSessionDir on a loose folder = %v, chmod calls %q, want %q", err, chmodded, dir)
	}
	denied := errors.New("denied")
	err := restrictSessionDir(dir, runtime.GOOS, func(string, os.FileMode) error { return denied })
	if !errors.Is(err, denied) {
		t.Fatalf("restrictSessionDir with a failing chmod = %v, want %v", err, denied)
	}
}

func TestSessionLockRejectsLinkedSessionsDirectory(t *testing.T) {
	root := t.TempDir()
	target := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, AppDirName), DirPerm); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, AppDirName, SessionsDirName)); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if l, err := AcquireSessionLock(root, SessionProviderClaude, "abc"); err == nil {
		_ = l.Release()
		t.Fatal("AcquireSessionLock accepted a linked sessions directory")
	}
	if entries, err := os.ReadDir(target); err != nil || len(entries) != 0 {
		t.Fatalf("link target holds %d entries, %v, want none", len(entries), err)
	}
}

func TestSessionRecordConcurrentReadersSeeCompleteVersions(t *testing.T) {
	root := t.TempDir()
	r := sampleSessionRecord()
	l := mustAcquireSession(t, root, r.Provider, r.SessionID)
	mustReplaceSession(t, l, r)

	const versions = 40
	written := make([]SessionRecord, versions+1)
	written[0] = r
	for i := 1; i <= versions; i++ {
		next := r
		next.RecordedAt = r.RecordedAt.Add(time.Duration(i) * time.Minute)
		next.Usage = slices.Clone(r.Usage)
		next.Usage[0].InputTokens = sessionCount(*r.Usage[0].InputTokens + int64(i))
		written[i] = next
	}

	stop := make(chan struct{})
	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		failed []error
		seen   int
	)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			last := 0
			for {
				select {
				case <-stop:
					return
				default:
				}
				got, err := ReadSessionRecord(l.RecordPath())
				index := slices.IndexFunc(written, func(want SessionRecord) bool { return reflect.DeepEqual(got, want) })
				mu.Lock()
				switch {
				case err != nil:
					failed = append(failed, err)
				case index < last:
					failed = append(failed, fmt.Errorf("reader saw an unexpected or older version %#v", got))
				default:
					last = index
					seen++
				}
				mu.Unlock()
			}
		}()
	}
	var stopOnce sync.Once
	stopReaders := func() {
		stopOnce.Do(func() {
			close(stop)
			wg.Wait()
		})
	}
	t.Cleanup(stopReaders)

	held, err := openResumeFile(l.RecordPath())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	for _, next := range written[1:] {
		mustReplaceSession(t, l, next)
	}
	stopReaders()
	if len(failed) > 0 {
		t.Fatalf("readers failed %d times, first: %v", len(failed), failed[0])
	}
	if seen == 0 {
		t.Fatal("readers saw no record")
	}

	if got := mustReadSessionRecord(t, l.RecordPath()); !reflect.DeepEqual(got, written[versions]) {
		t.Fatalf("final record = %#v, want %#v", got, written[versions])
	}
	raw, err := io.ReadAll(held)
	if err != nil {
		t.Fatal(err)
	}
	if old, err := DecodeSessionRecord(raw); err != nil || !reflect.DeepEqual(old, r) {
		t.Fatalf("open reader sees %#v, %v, want the original record", old, err)
	}
	want := []string{"claude-" + r.SessionID + ".json", "claude-" + r.SessionID + ".lock"}
	if got := sessionDirNames(t, root); !reflect.DeepEqual(got, want) {
		t.Fatalf("session directory after replacements = %v, want %v", got, want)
	}
}
