package main

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

const (
	tagTokenName = "RELEASE_TAG_TOKEN"
	gitHubServer = "https://github.com"
)

var (
	tagRejection     = regexp.MustCompile("refusing to allow a GitHub App to create or update workflow .* without `?workflows`? permission")
	releaseRejection = regexp.MustCompile(`\bHTTP 40[34]\b`)
)

func takeTagToken() (string, error) {
	token := strings.TrimSpace(os.Getenv(tagTokenName))
	return token, os.Unsetenv(tagTokenName)
}

func gitTokenEnv(server, token string) []string {
	if token == "" {
		return nil
	}
	header := "http." + server + "/.extraheader"
	credentials := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	return []string{
		"GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_0=" + header, "GIT_CONFIG_VALUE_0=",
		"GIT_CONFIG_KEY_1=" + header, "GIT_CONFIG_VALUE_1=AUTHORIZATION: basic " + credentials,
	}
}

func ghTokenEnv(token string) []string {
	if token == "" {
		return nil
	}
	return []string{"GH_TOKEN=" + token}
}

func (p publisher) rejectedWithoutToken(err error, rejection *regexp.Regexp) bool {
	var exit *exec.ExitError
	return p.tagToken == "" && errors.As(err, &exit) && rejection.Match(exit.Stderr)
}

func (p publisher) pushTag(version string) error {
	_, err := p.runWithEnv(gitTokenEnv(gitHubServer, p.tagToken), "git", "push", "origin", "refs/tags/"+p.tag)
	if !p.rejectedWithoutToken(err, tagRejection) {
		return err
	}
	return fmt.Errorf("%w: GITHUB_TOKEN cannot push %s because workflow files changed on the default branch and the Actions secret %s is not set; "+
		"to recover, set the secret, then run `git tag -a %s %s -m \"Release %s\"` and `git push origin refs/tags/%s` as a maintainer, which starts the Release workflow",
		err, p.tag, tagTokenName, p.tag, p.sha, version, p.tag)
}

func (p publisher) createDraft(version string) error {
	return p.writeRelease("gh", "release", "create", p.tag, "--verify-tag", "--draft", "--target", p.sha,
		"--title", version, "--generate-notes", "--prerelease="+strconv.FormatBool(strings.Contains(version, "-")))
}

func (p publisher) publishDraft(id int64) error {
	return p.writeRelease("gh", "api", fmt.Sprintf("%s/%d", releases, id), "-X", "PATCH", "-F", "draft=false")
}

func (p publisher) writeRelease(args ...string) error {
	_, err := p.runWithEnv(ghTokenEnv(p.tagToken), args...)
	if !p.rejectedWithoutToken(err, releaseRejection) {
		return err
	}
	return fmt.Errorf("%w: GitHub may reject GITHUB_TOKEN because workflow files changed on the default branch and the Actions secret %s is not set; "+
		"to recover, set the secret and rerun the failed job", err, tagTokenName)
}

func (p publisher) createdDraft(r *release) bool {
	if r.Name != strings.TrimPrefix(p.tag, "release/") {
		return false
	}
	return r.Author.Login == "github-actions[bot]" ||
		p.tagToken != "" && p.owner != "" && r.Author.Login == p.owner
}
