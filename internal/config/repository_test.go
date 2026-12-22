package config_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/repoid"
	"dumb-factory/internal/store"
)

func TestRepositoryIdentityContract(t *testing.T) {
	longest := strings.Repeat("O", 39) + "/" + strings.Repeat("R", 100)
	for _, tc := range []struct {
		input  string
		setup  bool
		stored string
		remote bool
	}{
		{"O/R", true, "o/r", true},
		{"My_Org/A-b..c_2", true, "my_org/a-b..c_2", true},
		{"a--b/-r-", true, "a--b/-r-", true},
		{"o/r.git", true, "o/r.git", true},
		{longest, true, strings.ToLower(longest), true},
		{strings.Repeat("o", 40) + "/r", false, "", true},
		{"o/" + strings.Repeat("r", 101), false, "", true},
		{"-o/r", false, "", true},
		{"o-/r", false, "", true},
		{"o.o/r", false, "", true},
		{"o/.github", false, "", true},
		{"o/r.", false, "", true},
		{" O/R ", true, "o/r", false},
		{"O /R", false, "o/r", false},
		{"O/ R", false, "o/r", false},
		{"K/R", false, "k/r", false},
		{"", false, "", false},
		{" \t", false, "", false},
		{"owner", false, "", false},
		{"/repo", false, "", false},
		{"owner/", false, "", false},
		{"o/r/x", false, "", false},
		{"./r", false, "", false},
		{"../r", false, "", false},
		{"o/.", false, "", false},
		{"o/..", false, "", false},
		{"o/r\\x", false, "", false},
		{"o/r x", false, "", false},
		{"o/r?", false, "", false},
		{"https://github.com/owner/repo", false, "", false},
		{"o/ré", false, "", false},
		{"o/r\x00x", false, "", false},
	} {
		t.Run(tc.input, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			input := strings.NewReader(tc.input + "\nclaude\nskill.md\n\n\n\n")
			cfg, err := config.RunSetupWithInput(path, input)
			if tc.setup {
				if err != nil || cfg == nil || cfg.Repo != strings.TrimSpace(tc.input) {
					t.Errorf("setup = %+v, %v", cfg, err)
				}
			} else {
				if cfg != nil || err == nil || err.Error() != "invalid GitHub repository, expected owner/repo" {
					t.Errorf("setup = %+v, %v, want invalid repository", cfg, err)
				}
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("unexpected config after failed setup: %v", err)
				}
			}

			owner, name, _ := repoid.Split(tc.input)
			lock, err := store.LockPath("state", owner, name)
			if tc.stored == "" {
				if err == nil || lock != "" {
					t.Errorf("LockPath = %q, %v, want error", lock, err)
				}
			} else if want := filepath.Join("state", "dumb-factory", tc.stored, "factory.lock"); err != nil || lock != want {
				t.Errorf("LockPath = %q, %v, want %q", lock, err, want)
			}

			remote, err := git.ParseGitHubRemote("git@github.com:" + tc.input + ".git")
			if (err == nil) != tc.remote || (tc.remote && remote != tc.input) {
				t.Errorf("remote = %q, %v, want accepted = %v", remote, err, tc.remote)
			}
			repo, _, err := github.ParsePRURL("https://github.com/" + tc.input + "/pull/1")
			if (err == nil) != tc.remote || (tc.remote && repo != tc.input) {
				t.Errorf("PR repository = %q, %v, want accepted = %v", repo, err, tc.remote)
			}
		})
	}
}
