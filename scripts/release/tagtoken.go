package main

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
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
	tracingVariables = []string{"GIT_CURL_VERBOSE", "GH_DEBUG", "DEBUG"}
)

func takeTagToken() (string, error) {
	token := strings.TrimSpace(os.Getenv(tagTokenName))
	return token, os.Unsetenv(tagTokenName)
}

type credentials struct {
	env, secrets []string
}

func gitCredentials(server, token string) credentials {
	if token == "" {
		return credentials{}
	}
	header := "http." + server + "/.extraheader"
	encoded := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	return credentials{
		env: []string{
			"GIT_CONFIG_COUNT=2",
			"GIT_CONFIG_KEY_0=" + header, "GIT_CONFIG_VALUE_0=",
			"GIT_CONFIG_KEY_1=" + header, "GIT_CONFIG_VALUE_1=AUTHORIZATION: basic " + encoded,
		},
		secrets: []string{token, encoded},
	}
}

func ghCredentials(token string) credentials {
	if token == "" {
		return credentials{}
	}
	return credentials{env: []string{"GH_TOKEN=" + token}, secrets: []string{token}}
}

func (c credentials) redact(output []byte) []byte {
	for _, secret := range c.secrets {
		output = bytes.ReplaceAll(output, []byte(secret), []byte("***"))
	}
	return output
}

func withoutTracing(environ []string) []string {
	kept := slices.DeleteFunc(slices.Clone(environ), func(entry string) bool {
		key, _, _ := strings.Cut(strings.ToUpper(entry), "=")
		return strings.HasPrefix(key, "GIT_TRACE") || slices.Contains(tracingVariables, key)
	})
	return append(kept, "GIT_TRACE2=0", "GIT_TRACE2_EVENT=0", "GIT_TRACE2_PERF=0")
}

func (p publisher) rejectedWithoutToken(err error, rejection *regexp.Regexp) bool {
	var exit *exec.ExitError
	return p.tagToken == "" && errors.As(err, &exit) && rejection.Match(exit.Stderr)
}

func (p publisher) pushTag(version string) error {
	_, err := p.runWithCredentials(gitCredentials(gitHubServer, p.tagToken), "git", "push", "origin", "refs/tags/"+p.tag)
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
	_, err := p.runWithCredentials(ghCredentials(p.tagToken), args...)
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
