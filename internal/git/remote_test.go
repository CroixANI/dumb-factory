package git

import "testing"

func TestParseGitHubRemote(t *testing.T) {
	ok := map[string]string{
		"https://github.com/o/r.git":                "o/r",
		"https://github.com/o/r":                    "o/r",
		"https://x-access-token@github.com/O/R.git": "O/R",
		"git@github.com:o/r.git":                    "o/r",
		"github.com:o/r.git":                        "o/r",
		"ssh://git@github.com/o/r.git":              "o/r",
		"ssh://git@github.com:22/o/r":               "o/r",
	}
	for in, want := range ok {
		got, err := ParseGitHubRemote(in)
		if err != nil || got != want {
			t.Errorf("ParseGitHubRemote(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{
		"https://gitlab.com/o/r.git", "/srv/git/r.git", "file:///srv/o/r", "git@evil.com:o/r.git",
		"https://github.com/o", "https://github.com/o/r/extra", "",
		// Local paths and option-like or malformed scp-like prefixes.
		"/tmp/x@github.com:o/r.git", "./x@github.com:o/r.git", "../x@github.com:o/r.git",
		`C:\x@github.com:o/r.git`, `x\y@github.com:o/r.git`,
		"-oProxyCommand=evil@github.com:o/r.git", "-github.com:o/r.git",
		"a b@github.com:o/r.git", "a\tb@github.com:o/r.git",
		"@github.com:o/r.git", "a@b@github.com:o/r.git", ":o/r.git",
	} {
		if got, err := ParseGitHubRemote(in); err == nil {
			t.Errorf("ParseGitHubRemote(%q) = %q, want error", in, got)
		}
	}
}
