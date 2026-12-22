package git

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

var branchComponentRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

func IsFullCommitSHA(sha string) bool {
	return IsCommitID(strings.ToLower(sha))
}

func isProtectedBranch(branch string) bool {
	switch branch {
	case "", "HEAD", "main", "master":
		return true
	}
	return false
}

func ValidateBranchName(branch string) error {
	if branch == "" {
		return errors.New("branch name is empty")
	}
	if isProtectedBranch(branch) {
		return fmt.Errorf("branch %q is protected", branch)
	}
	if strings.HasPrefix(branch, "-") {
		return fmt.Errorf("branch %q looks like an option", branch)
	}
	if strings.HasPrefix(branch, "refs/") {
		return fmt.Errorf("branch %q must be a short branch name, not a ref", branch)
	}
	if len(branch) > 200 {
		return fmt.Errorf("branch %q is too long", branch)
	}
	if strings.Contains(branch, "..") || strings.Contains(branch, "@{") ||
		strings.HasSuffix(branch, ".lock") || strings.HasSuffix(branch, ".") {
		return fmt.Errorf("branch %q is not a valid ref name", branch)
	}
	for _, part := range strings.Split(branch, "/") {
		if !branchComponentRe.MatchString(part) || strings.HasPrefix(part, ".") ||
			strings.HasSuffix(part, ".lock") {
			return fmt.Errorf("branch %q is not a valid branch name", branch)
		}
	}
	return nil
}

func BranchRef(branch string) string { return "refs/heads/" + branch }
