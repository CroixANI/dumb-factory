package repoid

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	ownerPattern    = regexp.MustCompile(`^[A-Za-z0-9_-]{1,39}$`)
	pathPartPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

func Split(repo string) (owner, name string, bothPresent bool) {
	owner, name, _ = strings.Cut(repo, "/")
	return owner, name, owner != "" && name != ""
}

func Valid(repo string) bool {
	owner, name, _ := Split(repo)
	return ValidOwner(owner) && ValidName(name)
}

func ValidOwner(owner string) bool {
	return ownerPattern.MatchString(owner) && strings.Trim(owner, "-") == owner
}

func ValidName(name string) bool {
	return len(name) <= 100 && pathPartPattern.MatchString(name) && strings.Trim(name, ".") == name
}

func ParsePath(repo string) (string, string, error) {
	owner, name, _ := Split(repo)
	if !validPathPart(owner) || !validPathPart(name) {
		return "", "", fmt.Errorf("invalid repository %q, want owner/repo", repo)
	}
	return owner, name, nil
}

func validPathPart(part string) bool {
	return part != "." && part != ".." && pathPartPattern.MatchString(part)
}
