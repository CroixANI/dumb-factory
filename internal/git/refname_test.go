package git

import (
	"strings"
	"testing"
)

func TestValidateBranchName(t *testing.T) {
	valid := []string{"feat/issue-62-x", "fix/a.b_c", "spec/archive-milestone-3", "x"}
	for _, b := range valid {
		if err := ValidateBranchName(b); err != nil {
			t.Errorf("ValidateBranchName(%q) = %v, want nil", b, err)
		}
	}
	invalid := []string{
		"", "HEAD", "main", "master", "-f", "--delete", "feat/x:main", "+feat/x",
		"refs/heads/feat/x", "feat/../main", "feat/x.lock", "feat/.hidden", "feat//x",
		"/feat", "feat/", "feat x", "feat@{1}", "feat~1", "feat^", "feat*", "feat\\x", "feat/x.",
	}
	for _, b := range invalid {
		if err := ValidateBranchName(b); err == nil {
			t.Errorf("ValidateBranchName(%q) = nil, want error", b)
		}
	}
}

// TestIsFullCommitSHAAcceptsUpperCase pins the casing distinction between
// IsFullCommitSHA (GitHub may report upper-case digits) and IsCommitID (the
// form git prints and the host compares).
func TestIsFullCommitSHAAcceptsUpperCase(t *testing.T) {
	for sha, want := range map[string]bool{
		strings.Repeat("a", 40): true,
		strings.Repeat("A", 40): true,
		strings.Repeat("0", 64): true,
		strings.Repeat("F", 64): true,
		strings.Repeat("a", 39): false,
		strings.Repeat("g", 40): false,
		"":                      false,
		"refs/heads/main":       false,
	} {
		if got := IsFullCommitSHA(sha); got != want {
			t.Errorf("IsFullCommitSHA(%q) = %v, want %v", sha, got, want)
		}
	}
	if IsCommitID(strings.Repeat("A", 40)) {
		t.Error("IsCommitID must keep rejecting upper-case digits")
	}
}

func TestBranchRef(t *testing.T) {
	if got := BranchRef("feat/x"); got != "refs/heads/feat/x" {
		t.Errorf("BranchRef = %q", got)
	}
}
