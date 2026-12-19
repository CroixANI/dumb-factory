package git

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

// splitRepo validates an "owner/repo" string and returns its two parts.
func splitRepo(repo string) ([2]string, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || !validRepoPart(owner) || !validRepoPart(name) {
		return [2]string{}, fmt.Errorf("invalid repository %q, want owner/repo", repo)
	}
	return [2]string{owner, name}, nil
}

var repoPartRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// scpUserRe matches the user part of an scp-like remote (e.g. "git").
var scpUserRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*$`)

func validRepoPart(s string) bool {
	return repoPartRe.MatchString(s) && s != "." && s != ".."
}

// ParseGitHubRemote returns the "owner/repo" identified by a github.com remote
// URL in HTTPS, ssh:// or scp-like (git@github.com:owner/repo.git) form.
func ParseGitHubRemote(remote string) (string, error) {
	remote = strings.TrimSpace(remote)
	var host, path string
	switch {
	case strings.Contains(remote, "://"):
		u, err := url.Parse(remote)
		if err != nil {
			return "", fmt.Errorf("parse remote URL: %w", err)
		}
		switch u.Scheme {
		case "https", "http", "ssh", "git":
		default:
			return "", fmt.Errorf("unsupported remote scheme %q", u.Scheme)
		}
		host, path = u.Hostname(), u.Path
	default:
		userHost, p, ok := strings.Cut(remote, ":")
		if !ok {
			return "", fmt.Errorf("unsupported remote %q", remote)
		}
		// Git treats anything with a path separator before the first colon as
		// a local path, and an option-like or whitespace-bearing prefix could
		// be interpreted by ssh, so only plain [user@]host prefixes qualify.
		if userHost == "" || strings.HasPrefix(userHost, "-") ||
			strings.ContainsAny(userHost, "/\\") || strings.IndexFunc(userHost, unicode.IsSpace) >= 0 {
			return "", fmt.Errorf("unsupported remote %q", remote)
		}
		host = userHost
		if user, h, hasUser := strings.Cut(userHost, "@"); hasUser {
			if !scpUserRe.MatchString(user) {
				return "", fmt.Errorf("unsupported remote user in %q", remote)
			}
			host = h
		}
		path = p
	}
	if !strings.EqualFold(host, "github.com") {
		return "", fmt.Errorf("remote host %q is not github.com", host)
	}
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	if _, err := splitRepo(path); err != nil {
		return "", fmt.Errorf("remote path: %w", err)
	}
	return path, nil
}
