package store

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestStateRoot(t *testing.T) {
	home := func() (string, error) { return filepath.FromSlash("/home/u"), nil }
	cfgDir := func() (string, error) { return filepath.FromSlash("/cfg"), nil }
	noHome := func() (string, error) { return "", errors.New("no home") }
	env := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}
	abs := func(p string) string {
		a, err := filepath.Abs(filepath.FromSlash(p))
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	xdg := abs("/xdg/state")
	local := abs("/local/appdata")

	for _, tc := range []struct {
		name    string
		goos    string
		env     map[string]string
		home    func() (string, error)
		want    string
		wantErr bool
	}{
		{name: "linux xdg", goos: "linux", env: map[string]string{"XDG_STATE_HOME": xdg}, home: home, want: xdg},
		{name: "linux relative xdg ignored", goos: "linux", env: map[string]string{"XDG_STATE_HOME": "rel"}, home: home, want: filepath.Join(filepath.FromSlash("/home/u"), ".local", "state")},
		{name: "linux default", goos: "linux", home: home, want: filepath.Join(filepath.FromSlash("/home/u"), ".local", "state")},
		{name: "freebsd default", goos: "freebsd", home: home, want: filepath.Join(filepath.FromSlash("/home/u"), ".local", "state")},
		{name: "linux no home", goos: "linux", home: noHome, wantErr: true},
		{name: "darwin", goos: "darwin", env: map[string]string{"XDG_STATE_HOME": xdg}, home: home, want: filepath.Join(filepath.FromSlash("/home/u"), "Library", "Application Support")},
		{name: "darwin no home", goos: "darwin", home: noHome, wantErr: true},
		{name: "windows local appdata", goos: "windows", env: map[string]string{"LocalAppData": local}, home: home, want: local},
		{name: "windows fallback", goos: "windows", home: home, want: filepath.FromSlash("/cfg")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := stateRoot(tc.goos, env(tc.env), tc.home, cfgDir)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("stateRoot = %q, want error", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("stateRoot = %q, want %q", got, tc.want)
			}
		})
	}
}
