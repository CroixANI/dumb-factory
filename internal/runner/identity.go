package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"dumb-factory/internal/hostcmd"
)

// VerifiedCheckout is the branch and commit actually checked out in a worktree
// after host-side verification. Publication and fixes use it instead of the
// branch reported by the coder.
type VerifiedCheckout struct {
	// Branch is the short name of the checked-out local branch.
	Branch string
	// HeadSHA is the full object name of the checked-out commit.
	HeadSHA string
}

// PRExpectation describes the pull request identity the host requires before
// it acts on a PR URL it did not create itself.
type PRExpectation struct {
	// Repo is the configured GitHub repository in "owner/repo" format.
	Repo string
	// Branch is the verified local branch that must be the PR head.
	Branch string
	// HeadSHA is the verified local commit that must be the PR head commit.
	HeadSHA string
	// RequireDraft requires the PR to be a Draft (automated review target).
	RequireDraft bool
}

// PRInfo is the verified identity of a pull request.
type PRInfo struct {
	// URL is the canonical PR URL reported by GitHub.
	URL string
	// Number is the PR number.
	Number int
	// IsDraft reports whether the PR is a Draft.
	IsDraft bool
}

// PublicationRequest describes a coder result the host is about to publish or
// act on.
type PublicationRequest struct {
	// Repo is the configured GitHub repository in "owner/repo" format.
	Repo string
	// WorkDir is the worktree containing the coder's commit.
	WorkDir string
	// Branch is the branch reported by the coder or required by the workflow.
	// Empty means "use the verified checked-out branch".
	Branch string
	// PRURL is an optional PR URL reported by the coder. It is only a hint and
	// is verified against GitHub before use.
	PRURL string
	// RequireDraft requires a supplied PR to be a Draft (automated review).
	RequireDraft bool
}

// VerifyPublication verifies the checkout in req.WorkDir and, when the coder
// supplied a PR URL, the identity of that PR. It returns the verified checkout
// and, for a supplied PR, its verified identity (nil when the host still has
// to publish). It performs no writes.
func VerifyPublication(ctx context.Context, req PublicationRequest) (VerifiedCheckout, *PRInfo, error) {
	checkout, err := VerifyCheckout(ctx, req.WorkDir, req.Repo, req.Branch)
	if err != nil {
		return VerifiedCheckout{}, nil, err
	}
	prURL := strings.TrimSpace(req.PRURL)
	if prURL == "" {
		return checkout, nil, nil
	}
	pr, err := VerifyPR(ctx, prURL, PRExpectation{
		Repo:         req.Repo,
		Branch:       checkout.Branch,
		HeadSHA:      checkout.HeadSHA,
		RequireDraft: req.RequireDraft,
	})
	if err != nil {
		return VerifiedCheckout{}, nil, err
	}
	return checkout, pr, nil
}

// VerifyReviewHead binds an automated review round to a published commit. It
// verifies that workDir has a clean checkout of branch whose origin is repo,
// and that prURL is the open Draft PR in repo whose head is that branch at the
// same commit. It returns the commit both agree on and performs no writes.
func VerifyReviewHead(ctx context.Context, repo, workDir, branch, prURL string) (string, error) {
	if strings.TrimSpace(branch) == "" {
		return "", errors.New("verify review head: branch is empty")
	}
	checkout, err := VerifyCheckout(ctx, workDir, repo, branch)
	if err != nil {
		return "", fmt.Errorf("verify review head: %w", err)
	}
	if _, err := VerifyPR(ctx, prURL, PRExpectation{
		Repo:         repo,
		Branch:       checkout.Branch,
		HeadSHA:      checkout.HeadSHA,
		RequireDraft: true,
	}); err != nil {
		return "", fmt.Errorf("verify review head: %w", err)
	}
	return checkout.HeadSHA, nil
}

// branchComponentRe matches one allowed component of a branch name.
var branchComponentRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// shaRe matches a full SHA-1 or SHA-256 object name.
var shaRe = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// IsFullCommitSHA reports whether sha is a full SHA-1 or SHA-256 object name.
func IsFullCommitSHA(sha string) bool {
	return shaRe.MatchString(strings.ToLower(sha))
}

// ValidateBranchName checks that branch is a plain, publishable local branch
// name. It rejects empty and protected names (HEAD, main, master), options,
// refspecs, fully qualified refs and anything git check-ref-format forbids,
// using a conservative character set.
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

// branchRef returns the fully qualified local ref for a validated branch.
func branchRef(branch string) string { return "refs/heads/" + branch }

// pushRefspec uses a commit expression so Git cannot resolve the source as a
// ref named after the SHA. The destination is updated without force.
func pushRefspec(headSHA, branch string) string { return headSHA + "^{commit}:" + branchRef(branch) }

// VerifyRepository resolves the Git worktree root from dir (the current
// directory when empty) and verifies its origin without making network calls
// or imposing the branch and cleanliness constraints of publication.
func VerifyRepository(ctx context.Context, dir, repo string) (string, error) {
	if _, err := splitRepo(repo); err != nil {
		return "", err
	}
	ctx = hostcmd.IsolateProcessGroup(ctx)
	root, err := gitRunner(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", repositoryReadError("resolve Git worktree root", err)
	}
	if !filepath.IsAbs(root) {
		return "", errors.New("missing absolute worktree root from git")
	}
	if err := verifyOrigin(ctx, root, repo); err != nil {
		return "", err
	}
	return root, nil
}

// VerifyCheckout verifies that workDir has a clean, attached, non-protected
// local branch whose origin points at repo, and that it equals wantBranch when
// wantBranch is non-empty. It returns the actual branch and HEAD commit.
func VerifyCheckout(ctx context.Context, workDir, repo, wantBranch string) (VerifiedCheckout, error) {
	want := strings.TrimSpace(wantBranch)
	if want != "" {
		if err := ValidateBranchName(want); err != nil {
			return VerifiedCheckout{}, fmt.Errorf("refusing reported branch: %w", err)
		}
	}
	if _, err := splitRepo(repo); err != nil {
		return VerifiedCheckout{}, err
	}

	ref, err := gitRunner(ctx, workDir, "symbolic-ref", "--quiet", "HEAD")
	if err != nil {
		return VerifiedCheckout{}, fmt.Errorf("refusing detached HEAD: %w", err)
	}
	actual, ok := strings.CutPrefix(strings.TrimSpace(ref), "refs/heads/")
	if !ok {
		return VerifiedCheckout{}, fmt.Errorf("refusing checkout of non-branch ref %q", ref)
	}
	if err := ValidateBranchName(actual); err != nil {
		return VerifiedCheckout{}, fmt.Errorf("refusing checked-out branch: %w", err)
	}
	if want != "" && want != actual {
		return VerifiedCheckout{}, fmt.Errorf("reported branch %q does not match checked-out branch %q", want, actual)
	}

	dirty, err := gitRunner(ctx, workDir, "status", "--porcelain")
	if err != nil {
		return VerifiedCheckout{}, fmt.Errorf("check git status: %w", err)
	}
	if dirty != "" {
		return VerifiedCheckout{}, fmt.Errorf("working tree has uncommitted changes on branch %q", actual)
	}

	sha, err := gitRunner(ctx, workDir, "rev-parse", "--verify", "--end-of-options", branchRef(actual)+"^{commit}")
	if err != nil {
		return VerifiedCheckout{}, fmt.Errorf("resolve HEAD of %q: %w", actual, err)
	}
	sha = strings.TrimSpace(sha)
	if !shaRe.MatchString(sha) {
		return VerifiedCheckout{}, fmt.Errorf("unexpected commit id %q for branch %q", sha, actual)
	}

	if err := verifyOrigin(ctx, workDir, repo); err != nil {
		return VerifiedCheckout{}, err
	}
	return VerifiedCheckout{Branch: actual, HeadSHA: sha}, nil
}

// VerifyRepairCheckout verifies that an interrupted conflict repair in workDir
// may continue: HEAD is attached to wantBranch, origin points at repo and the
// branch tip is oldHead or a descendant of it (the coder may already have
// committed the merge). Unlike VerifyCheckout it tolerates uncommitted edits
// and a merge in progress, which a repair interrupted by a provider quota
// leaves behind on purpose. It performs no writes.
func VerifyRepairCheckout(ctx context.Context, workDir, repo, wantBranch, oldHead string) error {
	want := strings.TrimSpace(wantBranch)
	if err := ValidateBranchName(want); err != nil {
		return fmt.Errorf("refusing repair branch: %w", err)
	}
	if _, err := splitRepo(repo); err != nil {
		return err
	}
	if !shaRe.MatchString(oldHead) {
		return fmt.Errorf("verify repair checkout: invalid commit id %q", oldHead)
	}
	ref, err := gitRunner(ctx, workDir, "symbolic-ref", "--quiet", "HEAD")
	if err != nil {
		return fmt.Errorf("refusing detached HEAD: %w", err)
	}
	if actual, ok := strings.CutPrefix(strings.TrimSpace(ref), "refs/heads/"); !ok || actual != want {
		return fmt.Errorf("checked-out ref %q is not repair branch %q", strings.TrimSpace(ref), want)
	}
	tip, err := resolveCommit(ctx, workDir, branchRef(want))
	if err != nil {
		return fmt.Errorf("resolve tip of %q: %w", want, err)
	}
	if tip != oldHead {
		ok, err := isAncestor(ctx, workDir, oldHead, tip)
		if err != nil {
			return fmt.Errorf("verify repair checkout: %w", err)
		}
		if !ok {
			return fmt.Errorf("branch %q moved from %s to %s, which does not contain it", want, oldHead, tip)
		}
	}
	return verifyOrigin(ctx, workDir, repo)
}

// verifyOrigin checks that every fetch and push URL of the origin remote
// identifies repo on github.com.
func verifyOrigin(ctx context.Context, workDir, repo string) error {
	for _, push := range []bool{false, true} {
		kind := "fetch"
		args := []string{"remote", "get-url"}
		if push {
			kind = "push"
			args = append(args, "--push")
		}
		raw, err := gitRunner(ctx, workDir, append(args, "--all", "origin")...)
		if err != nil {
			return repositoryReadError("read origin "+kind+" URLs", err)
		}
		if strings.TrimSpace(raw) == "" {
			return fmt.Errorf("origin has no %s URL", kind)
		}
		for _, line := range strings.Split(raw, "\n") {
			got, err := ParseGitHubRemote(line)
			if err != nil {
				return fmt.Errorf("origin %s URL must identify a repository on github.com", kind)
			}
			if !strings.EqualFold(got, repo) {
				return fmt.Errorf("origin %s URL does not match configured repository %s", kind, repo)
			}
		}
	}
	return ctx.Err()
}

// Git errors can contain config values and remote URLs, including credentials.
// Preserve cancellation and timeout without including the command's stderr.
func repositoryReadError(action string, err error) error {
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, cause) {
			return fmt.Errorf("%s: %w", action, cause)
		}
	}
	return fmt.Errorf("could not %s", action)
}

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
	if _, err := splitRepo(repo); err != nil {
		return "", 0, fmt.Errorf("PR URL %q: %w", prURL, err)
	}
	n, err := strconv.Atoi(parts[3])
	if err != nil || n <= 0 || strconv.Itoa(n) != parts[3] {
		return "", 0, fmt.Errorf("PR URL %q has invalid number", prURL)
	}
	return repo, n, nil
}

// prViewFields are the gh pr view JSON fields needed to verify PR identity.
const prViewFields = "number,url,state,isDraft,isCrossRepository,baseRefName,headRefName,headRefOid,headRepository,headRepositoryOwner"

// HeadMismatchError identifies a commit mismatch after all other PR identity
// checks have passed.
type HeadMismatchError struct {
	URL, Published, Local string
}

func (e *HeadMismatchError) Error() string {
	return fmt.Sprintf("PR %s head commit %s does not match local %s", e.URL, e.Published, e.Local)
}

// PRNotOpenError identifies a pull request that can no longer be updated.
type PRNotOpenError struct {
	URL, State string
}

func (e *PRNotOpenError) Error() string {
	return fmt.Sprintf("PR %s is %s, not open", e.URL, e.State)
}

// VerifyPR checks that prURL identifies an open pull request in want.Repo
// whose source is the same repository and want.Branch at want.HeadSHA, whose
// base is main, and which is a Draft when want.RequireDraft is set. It only
// reads from GitHub.
func VerifyPR(ctx context.Context, prURL string, want PRExpectation) (*PRInfo, error) {
	repo, number, err := ParsePRURL(prURL)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(repo, want.Repo) {
		return nil, fmt.Errorf("PR %s belongs to %s, not configured repository %s", prURL, repo, want.Repo)
	}
	if err := ValidateBranchName(want.Branch); err != nil {
		return nil, fmt.Errorf("verify PR %s: %w", prURL, err)
	}
	if !shaRe.MatchString(want.HeadSHA) {
		return nil, fmt.Errorf("verify PR %s: invalid expected head %q", prURL, want.HeadSHA)
	}

	out, err := ghRunner(ctx, "pr", "view", strconv.Itoa(number), "--repo", want.Repo, "--json", prViewFields)
	if err != nil {
		return nil, fmt.Errorf("gh pr view %s: %w", prURL, err)
	}
	var v struct {
		Number            int    `json:"number"`
		URL               string `json:"url"`
		State             string `json:"state"`
		IsDraft           bool   `json:"isDraft"`
		IsCrossRepository *bool  `json:"isCrossRepository"`
		BaseRefName       string `json:"baseRefName"`
		HeadRefName       string `json:"headRefName"`
		HeadRefOid        string `json:"headRefOid"`
		HeadRepository    *struct {
			Name string `json:"name"`
		} `json:"headRepository"`
		HeadRepositoryOwner *struct {
			Login string `json:"login"`
		} `json:"headRepositoryOwner"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		return nil, fmt.Errorf("decode gh pr view %s: %w", prURL, err)
	}

	switch {
	case v.Number != number:
		return nil, fmt.Errorf("PR %s: GitHub returned PR #%d", prURL, v.Number)
	case !strings.EqualFold(v.State, "OPEN"):
		return nil, &PRNotOpenError{URL: prURL, State: v.State}
	case v.BaseRefName != "main":
		return nil, fmt.Errorf("PR %s targets %q, not main", prURL, v.BaseRefName)
	case v.IsCrossRepository == nil || *v.IsCrossRepository ||
		v.HeadRepository == nil || v.HeadRepositoryOwner == nil ||
		!strings.EqualFold(v.HeadRepositoryOwner.Login+"/"+v.HeadRepository.Name, want.Repo):
		return nil, fmt.Errorf("PR %s does not come from configured repository %s", prURL, want.Repo)
	case v.HeadRefName != want.Branch:
		return nil, fmt.Errorf("PR %s head branch is %q, not %q", prURL, v.HeadRefName, want.Branch)
	case want.RequireDraft && !v.IsDraft:
		return nil, fmt.Errorf("PR %s is not a Draft; refusing automated review", prURL)
	case !strings.EqualFold(v.HeadRefOid, want.HeadSHA):
		return nil, &HeadMismatchError{URL: prURL, Published: v.HeadRefOid, Local: want.HeadSHA}
	}

	canonical := strings.TrimSpace(v.URL)
	if r, n, err := ParsePRURL(canonical); err != nil || !strings.EqualFold(r, want.Repo) || n != number {
		canonical = prURL
	}
	return &PRInfo{URL: canonical, Number: number, IsDraft: v.IsDraft}, nil
}
