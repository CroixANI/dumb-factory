package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestSaveReplacesExistingFilePrivately(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	previous := filepath.Join(dir, "previous.json")
	const old = `{"repo":"owner/old"}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(path, previous); err != nil {
		t.Fatal(err)
	}
	if err := Save(path, &Config{Repo: "owner/new"}); err != nil {
		t.Fatal(err)
	}
	assertPrivateConfig(t, path, "owner/new")
	data, err := os.ReadFile(previous)
	if err != nil || string(data) != old {
		t.Fatalf("previous file = %q, %v, want %q", data, err, old)
	}
}

func assertPrivateConfig(t *testing.T, path, repo string) {
	t.Helper()
	got, err := Load(path)
	if err != nil || got == nil || got.Repo != repo {
		t.Fatalf("Load = %+v, %v, want repo %q", got, err, repo)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); runtime.GOOS != "windows" && perm != 0o600 {
		t.Errorf("config mode = %o, want 0600", perm)
	}
}

func TestSavePublicationFailurePreservesPreviousConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	const old = `{"repo":"owner/old"}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	failure := errors.New("publication failed")
	err := save(path, &Config{Repo: "owner/new"}, func(temp, target string) error {
		if target != path || filepath.Dir(temp) != filepath.Dir(path) {
			t.Errorf("unexpected publication paths %q -> %q", temp, target)
		}
		assertPrivateConfig(t, temp, "owner/new")
		assertPrivateConfig(t, path, "owner/old")
		return failure
	})
	if !errors.Is(err, failure) {
		t.Fatalf("save error = %v, want %v", err, failure)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != old {
		t.Fatalf("previous file = %q, %v, want %q", data, err, old)
	}
	assertOnlyConfig(t, path)
}

func TestCreatePreservesConcurrentWinner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "config.json")
	start := make(chan struct{})
	create := func(repo string) <-chan error {
		done := make(chan error, 1)
		go func() {
			<-start
			done <- Create(path, &Config{Repo: repo})
		}()
		return done
	}
	first, second := create("owner/first"), create("owner/second")
	close(start)
	errFirst, errSecond := <-first, <-second
	switch {
	case errFirst == nil && errors.Is(errSecond, fs.ErrExist):
		assertPrivateConfig(t, path, "owner/first")
	case errSecond == nil && errors.Is(errFirst, fs.ErrExist):
		assertPrivateConfig(t, path, "owner/second")
	default:
		t.Fatalf("Create errors = %v, %v, want one success and one file exists", errFirst, errSecond)
	}
	assertOnlyConfig(t, path)
}

func assertOnlyConfig(t *testing.T, path string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(path) {
		t.Fatalf("config directory = %v, %v, want only %s", entries, err, filepath.Base(path))
	}
}
