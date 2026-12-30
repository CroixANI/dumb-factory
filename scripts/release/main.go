package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"reflect"
	"regexp"
	"strings"
	"time"

	"dumb-factory/internal/git"
)

const releases = "repos/{owner}/{repo}/releases"

var releaseTag = regexp.MustCompile(`^release/[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`)

type publisher struct {
	tag, sha, event, dir string
	owner, tagToken      string
	run                  func(...string) ([]byte, error)
	runWithCredentials   func(credentials, ...string) ([]byte, error)
	sleep                func(time.Duration)
}

type release struct {
	ID         int64
	Tag        *string `json:"tag_name"`
	Name       string
	Draft      bool
	Prerelease bool
	Author     struct{ Login string }
	Assets     []asset
}

func (r *release) UnmarshalJSON(data []byte) error {
	type fields release
	var row struct {
		fields
		Draft      *bool
		Prerelease *bool
	}
	if err := json.Unmarshal(data, &row); err != nil {
		return err
	}
	if row.Draft == nil || row.Prerelease == nil {
		return errors.New("missing draft or prerelease flag in release listing")
	}
	*r = release(row.fields)
	r.Draft, r.Prerelease = *row.Draft, *row.Prerelease
	return nil
}

func main() {
	if len(os.Args) > 1 {
		if err := writeTargets(os.Stdout, os.Args[1:]); err != nil {
			log.Fatal(err)
		}
		return
	}
	tagToken, err := takeTagToken()
	if err != nil {
		log.Fatal(err)
	}
	p := publisher{
		tag: os.Getenv("TAG"), sha: os.Getenv("GITHUB_SHA"), event: os.Getenv("GITHUB_EVENT_NAME"), dir: "dist",
		owner: os.Getenv("GITHUB_REPOSITORY_OWNER"), tagToken: tagToken,
		run: command, runWithCredentials: commandWithCredentials, sleep: time.Sleep,
	}
	if err := p.publish(); err != nil {
		log.Fatal(err)
	}
}

func command(args ...string) ([]byte, error) {
	return runCommand(os.Stderr, credentials{}, args...)
}

func commandWithCredentials(c credentials, args ...string) ([]byte, error) {
	return runCommand(os.Stderr, c, args...)
}

func runCommand(output io.Writer, c credentials, args ...string) ([]byte, error) {
	cmd := exec.Command(args[0], args[1:]...)
	var stderr bytes.Buffer
	cmd.Stderr = io.MultiWriter(output, &stderr)
	if len(c.secrets) > 0 {
		cmd.Env = append(withoutTracing(os.Environ()), c.env...)
		cmd.Stderr = &stderr
	}
	out, err := cmd.Output()
	captured := c.redact(stderr.Bytes())
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		exit.Stderr = captured
	}
	if len(c.secrets) > 0 {
		if _, logErr := output.Write(captured); logErr != nil && err == nil {
			err = logErr
		}
	}
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", args[0], args[1], err)
	}
	return out, nil
}

func (p publisher) publish() error {
	if !releaseTag.MatchString(p.tag) || (p.event != "milestone" && p.event != "push") {
		return errors.New("invalid release event or tag")
	}
	head, err := p.run("git", "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if p.sha == "" || strings.TrimSpace(string(head)) != p.sha {
		return fmt.Errorf("checkout does not match verified commit %s", p.sha)
	}
	version := strings.TrimPrefix(p.tag, "release/")
	files, err := buildAssets(p.dir, version)
	if err != nil {
		return err
	}
	r, err := p.ensureRelease(version)
	if err != nil {
		return err
	}
	if !r.Draft && r.complete(files) {
		log.Printf("%s is already published", p.tag)
		return nil
	}
	if err := p.upload(r, files); err != nil {
		return err
	}
	r, err = p.confirm(r.ID, files)
	if err != nil {
		return err
	}
	if r.Draft {
		if err := p.publishDraft(r.ID); err != nil {
			return err
		}
		r, err = p.confirm(r.ID, files)
		if err != nil {
			return err
		}
		if r.Draft {
			return fmt.Errorf("%s is still a draft", p.tag)
		}
	}
	log.Printf("Published %s at %s", p.tag, p.sha)
	return nil
}

func (p publisher) ensureRelease(version string) (*release, error) {
	r, err := p.findRelease()
	if err != nil {
		return nil, err
	}
	exists, err := p.checkTag()
	if err != nil {
		return nil, err
	}
	if !exists {
		if p.event != "milestone" || r != nil {
			return nil, fmt.Errorf("missing remote tag %s", p.tag)
		}
		if _, err := p.run("git", "-c", "user.name=github-actions[bot]", "-c", "user.email=41898282+github-actions[bot]@users.noreply.github.com",
			"tag", "-a", p.tag, p.sha, "-m", "Release "+version); err != nil {
			return nil, err
		}
		pushErr := p.pushTag(version)
		if err := p.requireTag(); err != nil {
			return nil, errors.Join(pushErr, err)
		}
		r, err = p.findRelease()
		if err != nil {
			return nil, err
		}
	}
	if r == nil {
		return p.confirmCreation(p.createDraft(version))
	}
	return r, nil
}

func (p publisher) confirmCreation(createErr error) (*release, error) {
	for _, delay := range []time.Duration{0, time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second} {
		if delay > 0 {
			p.sleep(delay)
		}
		r, err := p.findRelease()
		if err != nil {
			return nil, errors.Join(createErr, err)
		}
		if r != nil {
			if err := p.requireTag(); err != nil {
				return nil, err
			}
			return r, nil
		}
	}
	return nil, errors.Join(createErr, fmt.Errorf("cannot confirm creation of %s after 5 reads", p.tag))
}

func (p publisher) findRelease() (*release, error) {
	out, err := p.run("gh", "api", "--paginate", "--slurp", releases+"?per_page=100")
	if err != nil {
		return nil, err
	}
	var pages [][]release
	if err := json.Unmarshal(out, &pages); err != nil {
		return nil, err
	}
	if len(pages) == 0 {
		return nil, errors.New("missing release listing")
	}
	var match *release
	seen := make(map[int64]*release)
	for _, page := range pages {
		if page == nil {
			return nil, errors.New("missing release page")
		}
		for i := range page {
			r := &page[i]
			if r.ID <= 0 || r.Tag == nil || (*r.Tag == "" && !r.Draft) {
				return nil, errors.New("incomplete release listing")
			}
			if prev := seen[r.ID]; prev != nil {
				if !reflect.DeepEqual(prev, r) {
					return nil, fmt.Errorf("inconsistent records for release %d", r.ID)
				}
				continue
			}
			seen[r.ID] = r
			if *r.Tag != p.tag {
				continue
			}
			if match != nil || r.Assets == nil || r.Prerelease != strings.Contains(p.tag, "-") {
				return nil, fmt.Errorf("conflicting release metadata for %s", p.tag)
			}
			if r.Draft && !p.createdDraft(r) {
				return nil, fmt.Errorf("unrecognized draft for %s", p.tag)
			}
			match = r
		}
	}
	return match, nil
}

func (p publisher) checkTag() (bool, error) {
	ref := "refs/tags/" + p.tag
	out, err := p.run("git", "ls-remote", "--tags", "origin", ref, ref+"^{}")
	if err != nil || len(out) == 0 {
		return false, err
	}
	refs := make(map[string]string)
	for _, line := range strings.Split(strings.TrimSuffix(string(out), "\n"), "\n") {
		sha, name, ok := strings.Cut(line, "\t")
		if !ok || !git.IsCommitID(sha) || len(sha) != len(p.sha) || !validRemoteRef(name) || refs[name] != "" {
			return false, fmt.Errorf("invalid remote response for %s", ref)
		}
		if name != ref && name != ref+"^{}" {
			continue
		}
		refs[name] = sha
	}
	if len(refs) == 0 {
		return false, nil
	}
	commit := refs[ref]
	if peeled := refs[ref+"^{}"]; peeled != "" && commit != "" {
		commit = peeled
	}
	if commit != p.sha {
		return false, fmt.Errorf("remote %s resolves to %q, expected verified commit %s", ref, commit, p.sha)
	}
	return true, nil
}

var invalidRefChar = regexp.MustCompile(`[\x00-\x20\x7f~^:?*\[\\]`)

func validRemoteRef(name string) bool {
	name = strings.TrimSuffix(name, "^{}")
	if !strings.Contains(name, "/") || invalidRefChar.MatchString(name) ||
		strings.Contains(name, "..") || strings.Contains(name, "@{") || strings.HasSuffix(name, ".") {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

func (p publisher) requireTag() error {
	exists, err := p.checkTag()
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("missing remote tag %s", p.tag)
	}
	return nil
}
