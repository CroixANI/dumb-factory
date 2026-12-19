package github

import (
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

var repoPartRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

func validRepoPart(s string) bool {
	return repoPartRe.MatchString(s) && s != "." && s != ".."
}

// validateRepo checks that repo is an "owner/repo" string.
func validateRepo(repo string) error {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || !validRepoPart(owner) || !validRepoPart(name) {
		return fmt.Errorf("invalid repository %q, want owner/repo", repo)
	}
	return nil
}

// ParsePRURL returns the repository ("owner/repo") and number of a github.com
// pull request URL.
func ParsePRURL(prURL string) (string, int, error) {
	u, err := url.Parse(strings.TrimSpace(prURL))
	if err != nil {
		return "", 0, fmt.Errorf("parse PR URL: %w", err)
	}
	if u.Scheme != "https" || !strings.EqualFold(u.Host, "github.com") ||
		u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return "", 0, fmt.Errorf("PR URL %q is not a github.com pull request URL", prURL)
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) != 4 || parts[2] != "pull" {
		return "", 0, fmt.Errorf("PR URL %q is not a github.com pull request URL", prURL)
	}
	repo := parts[0] + "/" + parts[1]
	if err := validateRepo(repo); err != nil {
		return "", 0, fmt.Errorf("PR URL %q: %w", prURL, err)
	}
	n, err := strconv.Atoi(parts[3])
	if err != nil || n <= 0 || strconv.Itoa(n) != parts[3] {
		return "", 0, fmt.Errorf("PR URL %q has invalid number", prURL)
	}
	return repo, n, nil
}
