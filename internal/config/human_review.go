package config

import (
	"fmt"
	"regexp"
	"strings"
)

const maxHumanReviewLogins = 100

var githubLoginPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,37}[A-Za-z0-9])?$`)

func validateHumanReviewLogins(logins []string) error {
	if len(logins) > maxHumanReviewLogins {
		return fmt.Errorf("human_review_logins accepts at most %d logins, got %d", maxHumanReviewLogins, len(logins))
	}
	for _, l := range logins {
		if !githubLoginPattern.MatchString(strings.TrimSpace(l)) || strings.Contains(l, "--") {
			return fmt.Errorf("human_review_logins: %q is not a GitHub user login", l)
		}
	}
	return nil
}
