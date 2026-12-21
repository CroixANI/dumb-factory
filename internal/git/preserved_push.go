package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"dumb-factory/internal/hostcmd"
)

// PreservedFixPush binds one local fix to one branch and origin. Creating it
// checks local Git only. The caller must authorize and checkpoint any dispatch.
type PreservedFixPush struct {
	checker                      Checker
	worktrees                    *WorktreeManager
	dir, repo, fetchURL, pushURL string
	branch, before, fix, ref     string
}

// PreparePreservedFixPush requires the exact direct refs left by the completed
// fix, a strict fast-forward, and an unused branch. It changes no Git state.
func (m *WorktreeManager) PreparePreservedFixPush(ctx context.Context, c Checker, repo, branch, before, fix, ref string) (*PreservedFixPush, error) {
	if ValidateBranchName(branch) != nil || !IsCommitID(before) || !IsCommitID(fix) || before == fix ||
		ref != "refs/dumb-factory/preserved/resume-fix-"+fix {
		return nil, errors.New("invalid branch, commits or preserved fix ref")
	}
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	p := &PreservedFixPush{checker: c, worktrees: m, dir: m.repoDir, repo: repo, branch: branch, before: before, fix: fix, ref: ref}
	var err error
	if p.fetchURL, p.pushURL, err = p.origin(ctx); err != nil {
		return nil, err
	}
	if err := p.verifyLocalLocked(ctx); err != nil {
		return nil, err
	}
	return p, nil
}

// VerifyLocal rechecks the exact local refs, ancestry, and worktree use.
func (p *PreservedFixPush) VerifyLocal(ctx context.Context) error {
	m := p.worktrees
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	return p.verifyLocalLocked(ctx)
}

// verifyLocalLocked reads the local proof while the manager lock is held.
func (p *PreservedFixPush) verifyLocalLocked(ctx context.Context) error {
	if err := p.checkLocal(ctx); err != nil {
		return err
	}
	m := p.worktrees
	list, err := m.git(ctx, "worktree", "list", "--porcelain")
	if err != nil {
		return repositoryReadError("list the Git worktrees", err)
	}
	holder, err := m.branchHolderLocked(ctx, parseWorktreeList(list), p.branch)
	if err != nil {
		return repositoryReadError("check whether the local branch is reserved", err)
	}
	if holder != "" {
		return ErrBranchBusy
	}
	return ctx.Err()
}

// These standard GitHub URLs use the HTTPS or SSH Git transport. Exclude
// userinfo on HTTPS, custom ports, redirects and nonstandard URL forms.
var preservedOriginURL = regexp.MustCompile(`(?i)^(https://github\.com/|ssh://git@github\.com/|git@github\.com:)[a-z0-9._-]+/[a-z0-9._-]+$`)

func (p *PreservedFixPush) origin(ctx context.Context) (fetch, push string, err error) {
	urls := [2]string{}
	for i, args := range [][]string{{"--all", "origin"}, {"--push", "--all", "origin"}} {
		out, err := p.checker.run(ctx, p.dir, append([]string{"remote", "get-url"}, args...)...)
		if err != nil {
			return "", "", repositoryReadError("read origin URLs", err)
		}
		got, err := ParseGitHubRemote(out)
		if err != nil || !preservedOriginURL.MatchString(out) || !strings.EqualFold(got, p.repo) {
			return "", "", errors.New("origin needs one standard GitHub fetch URL and push URL for the authorized repository")
		}
		urls[i] = out
	}
	return urls[0], urls[1], ctx.Err()
}

func (p *PreservedFixPush) checkLocal(ctx context.Context) error {
	grafts, err := p.checker.run(ctx, p.dir, "rev-parse", "--path-format=absolute", "--git-path", "info/grafts")
	if err != nil {
		return repositoryReadError("find the Git grafts file", err)
	}
	if _, err := os.Lstat(grafts); !errors.Is(err, os.ErrNotExist) {
		return errors.New("cannot establish commit ancestry with a Git grafts file")
	}
	for _, ref := range []string{p.ref, BranchRef(p.branch)} {
		out, err := p.checker.run(ctx, p.dir, "for-each-ref", "--format=%(refname) %(objectname) %(symref).", ref)
		if err != nil {
			return repositoryReadError("read the local fix refs", err)
		}
		if out != ref+" "+p.fix+" ." {
			return errors.New("the local branch and preserved ref must point directly to the exact fix")
		}
	}
	for _, sha := range []string{p.before, p.fix} {
		kind, err := p.checker.run(ctx, p.dir, "--no-replace-objects", "--no-lazy-fetch", "cat-file", "-t", sha)
		if err != nil {
			return repositoryReadError("read the local commit objects", err)
		}
		if kind != "commit" {
			return errors.New("the reviewed and preserved objects must be local commits")
		}
	}
	if _, err := p.checker.run(ctx, p.dir, "--no-replace-objects", "--no-lazy-fetch", "merge-base", "--is-ancestor", p.before, p.fix); err != nil {
		return repositoryReadError("prove the fix is a strict fast-forward of the reviewed commit", err)
	}
	return ctx.Err()
}

// VerifyRemote proves the exact branch value at the verified origin, without
// relying on a local tracking ref. Both effective URLs must still match.
func (p *PreservedFixPush) VerifyRemote(ctx context.Context, head string) error {
	if head != p.before && head != p.fix {
		return errors.New("the requested remote head is outside the preserved fix")
	}
	if err := p.checkOrigin(ctx); err != nil {
		return err
	}
	args := append(withoutHTTPRedirects(p.fetchURL), "ls-remote", "--refs", "origin", BranchRef(p.branch))
	out, err := p.checker.run(ctx, p.dir, args...)
	if err != nil {
		return repositoryReadError("read the exact branch from origin", err)
	}
	if err := p.checkOrigin(ctx); err != nil {
		return err
	}
	if !listsExactlyOnce(out, BranchRef(p.branch), head) {
		return errors.New("the exact branch on origin is not at the expected head")
	}
	return ctx.Err()
}

// Git's URL-specific settings take precedence over a generic command-line
// setting. Use the exact validated transport URL at command scope.
func withoutHTTPRedirects(url string) []string {
	options := []string{"-c", "http.followRedirects=false"}
	if strings.HasPrefix(strings.ToLower(url), "https://") {
		options = append(options, "-c", "http."+url+".followRedirects=false")
	}
	return options
}

func (p *PreservedFixPush) checkOrigin(ctx context.Context) error {
	fetch, push, err := p.origin(ctx)
	if err != nil {
		return err
	}
	if fetch != p.fetchURL || push != p.pushURL {
		return errors.New("the origin URLs changed")
	}
	return nil
}

// PrepareDispatch installs the private pre-push guard and returns a single
// Git command to run after the caller has durably saved the pending intent.
// The caller must remove the hook directory with cleanup after dispatch.
func (p *PreservedFixPush) PrepareDispatch(ctx context.Context) (dispatch func(context.Context) error, cleanup func(), err error) {
	hook, err := p.checker.run(ctx, p.dir, "rev-parse", "--path-format=absolute", "--git-path", "hooks/pre-push")
	if err != nil {
		return nil, nil, repositoryReadError("find the existing pre-push hook", err)
	}
	if _, err := os.Lstat(hook); !errors.Is(err, os.ErrNotExist) {
		return nil, nil, errors.New("an existing pre-push hook requires manual publication")
	}
	if _, err := p.checker.run(ctx, p.dir, "config", "--get-regexp", `^hook\..*\.event$`); err == nil {
		return nil, nil, errors.New("configured Git hook events require manual publication")
	} else if !missingHookConfig(err) {
		return nil, nil, repositoryReadError("read configured Git hook events", err)
	}
	enabled, err := p.checker.run(ctx, p.dir, "config", "--type=bool", "--get", "hook.pre-push.enabled")
	if err != nil && !missingHookConfig(err) {
		return nil, nil, repositoryReadError("read whether the Git pre-push hook is enabled", err)
	}
	if err == nil && enabled != "true" {
		return nil, nil, errors.New("the Git pre-push hook is disabled")
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	dir, err := os.MkdirTemp("", "dumb-factory-pre-push-")
	if err != nil {
		return nil, nil, err
	}
	cleanup = func() { _ = os.RemoveAll(dir) }
	// All substituted values are restricted by the branch, ref, SHA or URL
	// checks above. The hook runs after the receiver advertises its refs.
	remote := filepath.Base(dir)
	script := fmt.Sprintf(preservedPushHook, remote, p.fetchURL, p.pushURL, BranchRef(p.branch), p.before, p.fix, p.ref)
	if err := os.WriteFile(filepath.Join(dir, "pre-push"), []byte(script), 0o700); err != nil {
		cleanup()
		return nil, nil, err
	}
	options := []string{"--no-replace-objects", "--no-lazy-fetch",
		"-c", "core.hooksPath=" + filepath.ToSlash(dir),
		"-c", "remote." + remote + ".url=" + p.pushURL,
		"-c", "remote." + remote + ".pushurl=" + p.pushURL,
		"-c", "remote." + remote + ".mirror=false",
		"-c", "push.pushOption="}
	options = append(options, withoutHTTPRedirects(p.pushURL)...)
	// With the same explicit url and pushurl, only insteadOf can rewrite
	// them. The hook still checks the effective push URL from Git itself.
	destination, err := p.checker.run(ctx, p.dir, append(options, "ls-remote", "--get-url", remote)...)
	if err != nil {
		cleanup()
		return nil, nil, repositoryReadError("resolve the command-local Git remote", err)
	}
	if destination != p.pushURL {
		cleanup()
		return nil, nil, errors.New("the command-local Git remote does not resolve to the verified push URL")
	}
	// Git can skip a hook it considers unavailable. Require positive proof the
	// same Git, configuration and private hook file actually execute it.
	_, err = p.checker.run(ctx, p.dir, append(options, "hook", "run", "pre-push", "--", "--probe")...)
	if err != nil {
		cleanup()
		return nil, nil, repositoryReadError("execute the private Git pre-push guard", err)
	}
	if err := ctx.Err(); err != nil {
		cleanup()
		return nil, nil, err
	}
	probe, probeErr := os.ReadFile(filepath.Join(dir, "pre-push.probe"))
	if probeErr != nil || string(probe) != "dumb-factory pre-push guard\n" {
		cleanup()
		return nil, nil, errors.New("could not execute the private Git pre-push guard")
	}
	return func(ctx context.Context) error {
		// This command-local remote has no tracking refspecs. The hook rejects
		// a second URL rewrite and anything but a single update with the
		// correct old object ID. Receive-pack checks that ID again.
		_, err := p.checker.run(ctx, p.dir, append(options,
			"push", "--no-follow-tags", "--recurse-submodules=no", "--", remote, pushRefspec(p.fix, p.branch))...)
		if err != nil {
			return repositoryReadError("push the preserved fix", err)
		}
		return ctx.Err()
	}, cleanup, nil
}

func missingHookConfig(err error) bool {
	return exitStatusOne(err) && !errors.Is(err, context.Canceled) &&
		!errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, hostcmd.ErrTimeout)
}

const preservedPushHook = `#!/bin/sh
set -eu
if test "$#" = 1 && test "$1" = --probe; then
    printf 'dumb-factory pre-push guard\n' > "$0.probe"
    exit 0
fi
remote='%s'
fetch_url='%s'
push_url='%s'
branch='%s'
before='%s'
fix='%s'
preserved='%s'
test "$1" = "$remote"
test "$2" = "$push_url"
test "$(git remote get-url --all origin)" = "$fetch_url"
test "$(git remote get-url --push --all origin)" = "$push_url"
if git config --get-all "remote.$remote.fetch"; then exit 1; else test "$?" -eq 1; fi
IFS=' ' read -r source new dest old
test "$dest" = "$branch"
test "$old" = "$before"
test "$new" = "$fix"
if IFS= read -r extra || test -n "$extra"; then exit 1; fi
for ref in "$branch" "$preserved"; do
    test "$(git for-each-ref --format='%%(refname) %%(objectname) %%(symref).' "$ref")" = "$ref $fix ."
done
list=$(git worktree list --porcelain)
case "
$list
" in
    *"
branch $branch
"*) exit 1 ;;
esac
exit 0
`
