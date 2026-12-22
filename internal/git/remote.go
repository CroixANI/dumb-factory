package git

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode"

	"dumb-factory/internal/repoid"
)

var scpUserRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*$`)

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
	if _, _, err := repoid.ParsePath(path); err != nil {
		return "", fmt.Errorf("remote path: %w", err)
	}
	return path, nil
}
