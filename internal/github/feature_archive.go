package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

const featureArchiveBranchPrefix = "spec/archive-feature-"

var ErrFeatureArchiveAuthority = errors.New("feature archive requires verified write access")

func FeatureArchiveBranchName(featureNumber int) string {
	return featureArchiveBranchPrefix + strconv.Itoa(featureNumber)
}

func ParseFeatureArchiveBranch(branch string) int {
	suffix, ok := strings.CutPrefix(branch, featureArchiveBranchPrefix)
	if !ok {
		return 0
	}
	number, err := strconv.Atoi(suffix)
	if err != nil || number <= 0 || strconv.Itoa(number) != suffix {
		return 0
	}
	return number
}

type FeatureArchiveAccess struct {
	Repository string
	Visibility string
	Viewer     string
	Permission string
}

func (a FeatureArchiveAccess) RequiresExplicitChanges() bool {
	return a.Visibility != "PRIVATE"
}

func (c *Client) FeatureArchiveAccess(ctx context.Context, owner, repo string) (FeatureArchiveAccess, error) {
	var data struct {
		Viewer     struct{ Login string }
		Repository repositoryAccess
	}
	if err := c.graphQLPage(ctx, featureArchiveAccessQuery, map[string]string{"owner": owner, "repo": repo}, "", "visibility", &data); err != nil {
		return FeatureArchiveAccess{}, err
	}
	return verifyFeatureArchiveAccess(owner, repo, data.Viewer.Login, data.Repository)
}

func verifyFeatureArchiveAccess(owner, repo, viewer string, r repositoryAccess) (FeatureArchiveAccess, error) {
	if _, err := r.public(owner, repo); err != nil {
		return FeatureArchiveAccess{}, fmt.Errorf("%w: %w", ErrFeatureArchiveAuthority, err)
	}
	if strings.TrimSpace(viewer) == "" {
		return FeatureArchiveAccess{}, fmt.Errorf("%w: cannot verify the authenticated user: %w", ErrFeatureArchiveAuthority, ErrIncomplete)
	}
	switch r.ViewerPermission {
	case "WRITE", "MAINTAIN", "ADMIN":
	case "":
		return FeatureArchiveAccess{}, fmt.Errorf("%w: cannot verify repository permission: %w", ErrFeatureArchiveAuthority, ErrIncomplete)
	default:
		return FeatureArchiveAccess{}, fmt.Errorf("%w: %s has %s permission", ErrFeatureArchiveAuthority, viewer, r.ViewerPermission)
	}
	return FeatureArchiveAccess{Repository: r.NameWithOwner, Visibility: r.Visibility, Viewer: viewer, Permission: r.ViewerPermission}, nil
}

const (
	PRStateOpen   = "OPEN"
	PRStateClosed = "CLOSED"
	PRStateMerged = "MERGED"
)

type FeatureArchivePR struct {
	URL     string
	Number  int
	Branch  string
	HeadSHA string
	State   string
}

func (c *Client) FeatureArchivePRs(ctx context.Context, owner, repo string, featureNumber int) ([]FeatureArchivePR, error) {
	if featureNumber <= 0 {
		return nil, fmt.Errorf("invalid feature number %d", featureNumber)
	}
	branch := FeatureArchiveBranchName(featureNumber)
	path := fmt.Sprintf("repos/%s/%s/pulls?state=all&base=main&head=%s", owner, repo, url.QueryEscape(owner+":"+branch))
	type ref struct {
		Ref  string          `json:"ref"`
		SHA  string          `json:"sha"`
		Repo json.RawMessage `json:"repo"`
	}
	items, err := restList[struct {
		Number   int             `json:"number"`
		HTMLURL  string          `json:"html_url"`
		State    string          `json:"state"`
		MergedAt json.RawMessage `json:"merged_at"`
		Head     ref             `json:"head"`
		Base     ref             `json:"base"`
	}](ctx, c, path)
	if err != nil {
		return nil, fmt.Errorf("list feature archive PRs: %w", err)
	}
	repository := owner + "/" + repo
	seen := make(map[int]bool, len(items))
	var out []FeatureArchivePR
	for _, pr := range items {
		if pr.Head.Ref == "" {
			return nil, fmt.Errorf("feature archive PR #%d for %s: missing head ref: %w", pr.Number, branch, ErrIncomplete)
		}
		if pr.Head.Ref != branch {
			continue
		}
		if string(pr.Head.Repo) == "null" {
			return nil, fmt.Errorf("feature archive PR #%d for %s: head repository was deleted: %w", pr.Number, branch, ErrArchivePRIdentity)
		}
		headRepo, ok := archiveRepoName(pr.Head.Repo)
		if !ok {
			return nil, fmt.Errorf("feature archive PR #%d for %s: missing or invalid head repository: %w", pr.Number, branch, ErrIncomplete)
		}
		if !strings.EqualFold(headRepo, repository) {
			continue
		}
		state, err := featureArchivePRState(pr.State, pr.MergedAt)
		if err != nil {
			return nil, fmt.Errorf("feature archive PR #%d for %s: %w", pr.Number, branch, err)
		}
		baseRepo, baseKnown := archiveRepoName(pr.Base.Repo)
		urlRepo, hasPullPath := strings.CutSuffix(pr.HTMLURL, "/pull/"+strconv.Itoa(pr.Number))
		head := strings.ToLower(pr.Head.SHA)
		switch {
		case pr.Number <= 0 || pr.HTMLURL == "" || pr.Base.Ref == "" || !baseKnown || !archiveHeadSHA.MatchString(head):
			return nil, fmt.Errorf("feature archive PR #%d for %s: missing or invalid identity fields: %w", pr.Number, branch, ErrIncomplete)
		case pr.Base.Ref != "main" || !strings.EqualFold(baseRepo, repository):
			return nil, fmt.Errorf("feature archive PR #%d for %s: unexpected base: %w", pr.Number, branch, ErrArchivePRIdentity)
		case !hasPullPath || !strings.EqualFold(urlRepo, "https://github.com/"+repository):
			return nil, fmt.Errorf("feature archive PR #%d for %s: URL does not match the repository and number: %w", pr.Number, branch, ErrArchivePRIdentity)
		case seen[pr.Number]:
			continue
		}
		seen[pr.Number] = true
		out = append(out, FeatureArchivePR{URL: pr.HTMLURL, Number: pr.Number, Branch: branch, HeadSHA: head, State: state})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	return out, nil
}

func featureArchivePRState(state string, mergedAt json.RawMessage) (string, error) {
	merged := len(mergedAt) > 0 && string(mergedAt) != "null"
	if len(mergedAt) == 0 {
		return "", fmt.Errorf("missing merged_at: %w", ErrIncomplete)
	}
	switch {
	case state == "open" && !merged:
		return PRStateOpen, nil
	case state == "closed" && merged:
		return PRStateMerged, nil
	case state == "closed":
		return PRStateClosed, nil
	}
	return "", fmt.Errorf("invalid state %q: %w", state, ErrIncomplete)
}

func (c *Client) BranchHead(ctx context.Context, owner, repo, branch string) (string, error) {
	refPath, ok := branchRefPath(branch)
	if !ok {
		return "", fmt.Errorf("branch head lookup requires a valid branch, got %q", branch)
	}
	out, err := c.run(ctx, "api", "repos/"+owner+"/"+repo+"/git/ref/heads/"+refPath)
	if err != nil {
		err = classifyAPIError(err)
		if errors.Is(err, ErrNotFound) {
			return "", nil
		}
		return "", fmt.Errorf("read branch %s: %w", branch, err)
	}
	var ref struct {
		Ref    string `json:"ref"`
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := json.Unmarshal([]byte(out), &ref); err != nil {
		return "", fmt.Errorf("parse branch %s: %w: %w", branch, ErrIncomplete, err)
	}
	sha := strings.ToLower(ref.Object.SHA)
	if ref.Ref != "refs/heads/"+branch || !archiveHeadSHA.MatchString(sha) {
		return "", fmt.Errorf("branch %s: missing or invalid ref: %w", branch, ErrIncomplete)
	}
	return sha, nil
}

func branchRefPath(branch string) (string, bool) {
	segments := strings.Split(branch, "/")
	for i, segment := range segments {
		if strings.TrimSpace(segment) == "" {
			return "", false
		}
		segments[i] = url.PathEscape(segment)
	}
	return strings.Join(segments, "/"), true
}
