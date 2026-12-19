package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"dumb-factory/internal/git"
)

// createdPRClockSkew is how far outside the create call's time window GitHub
// may date a pull request that it created for that call. It only absorbs clock
// differences between this host and GitHub; a pull request dated outside the
// widened window is never ours.
const createdPRClockSkew = 2 * time.Minute

// createdPRQuery reads the authenticated viewer and the open pull requests
// from one head branch into one base. first: 2 with pageInfo is enough to
// tell "exactly one" from "none" and "several".
const createdPRQuery = `query($owner:String!,$name:String!,$head:String!,$base:String!){
  viewer{login}
  repository(owner:$owner,name:$name){
    pullRequests(states:OPEN,headRefName:$head,baseRefName:$base,first:2){
      pageInfo{hasNextPage}
      nodes{
        number url state title body isDraft isCrossRepository
        baseRefName headRefName headRefOid createdAt
        author{login}
        headRepository{nameWithOwner}
        milestone{title}
      }
    }
  }
}`

// ConfirmCreatedPR reads once whether gh pr create for req took effect even
// though it reported an error or printed no URL. It makes one GraphQL read
// and never writes. It returns the URL of the pull request only when exactly
// one open pull request from req.Head into req.Base exists and every piece of
// evidence matches what that call would have produced: the configured
// repository as both source and target, the pinned full head commit, exactly
// the requested Draft state, title, body and Milestone title (none when
// req.Milestone is empty), the authenticated viewer as its author, and a
// creation time inside [started, finished] widened by a small clock allowance
// (started and finished are the host clock before and after the create call).
// Evidence that GitHub leaves out counts as a mismatch. Anything else is an
// error, and no pull request is ever adopted on weaker evidence.
//
// The caller must still verify the labels and holds of the returned pull
// request. Another actor's pull request with identical content, created
// within the window, cannot be told from ours; see docs/architecture.md.
func (c *Client) ConfirmCreatedPR(ctx context.Context, req CreatePRRequest, headSHA string, started, finished time.Time) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := validateRepo(req.Repo); err != nil {
		return "", err
	}
	if req.Head == "" || req.Base == "" || !git.IsFullCommitSHA(headSHA) || started.IsZero() || finished.Before(started) {
		return "", errors.New("confirm created PR: incomplete expectation")
	}
	owner, name, _ := strings.Cut(req.Repo, "/")
	out, err := c.run(ctx, "api", "graphql", "-f", "query="+createdPRQuery,
		"-f", "owner="+owner, "-f", "name="+name, "-f", "head="+req.Head, "-f", "base="+req.Base)
	if err != nil {
		return "", fmt.Errorf("confirm created PR: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	var resp struct {
		Errors []json.RawMessage `json:"errors"`
		Data   *struct {
			Viewer struct {
				Login string `json:"login"`
			} `json:"viewer"`
			Repository *struct {
				PullRequests struct {
					PageInfo struct {
						HasNextPage *bool `json:"hasNextPage"`
					} `json:"pageInfo"`
					Nodes []createdPRNode `json:"nodes"`
				} `json:"pullRequests"`
			} `json:"repository"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		return "", errors.New("confirm created PR: undecodable response")
	}
	if len(resp.Errors) > 0 || resp.Data == nil || resp.Data.Repository == nil {
		return "", errors.New("confirm created PR: incomplete response")
	}
	prs := resp.Data.Repository.PullRequests
	if prs.PageInfo.HasNextPage == nil {
		return "", errors.New("confirm created PR: page information missing")
	}
	if *prs.PageInfo.HasNextPage || len(prs.Nodes) != 1 {
		return "", fmt.Errorf("confirm created PR: %d candidates, want exactly one", len(prs.Nodes))
	}
	n := prs.Nodes[0]
	if err := n.matches(req, headSHA, resp.Data.Viewer.Login, started, finished); err != nil {
		return "", fmt.Errorf("confirm created PR: %w", err)
	}
	return n.URL, nil
}

// createdPRNode is one pull request of createdPRQuery.
type createdPRNode struct {
	Number            int    `json:"number"`
	URL               string `json:"url"`
	State             string `json:"state"`
	Title             string `json:"title"`
	Body              string `json:"body"`
	IsDraft           *bool  `json:"isDraft"`
	IsCrossRepository *bool  `json:"isCrossRepository"`
	BaseRefName       string `json:"baseRefName"`
	HeadRefName       string `json:"headRefName"`
	HeadRefOid        string `json:"headRefOid"`
	CreatedAt         string `json:"createdAt"`
	Author            *struct {
		Login string `json:"login"`
	} `json:"author"`
	HeadRepository *struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"headRepository"`
	Milestone *struct {
		Title string `json:"title"`
	} `json:"milestone"`
}

func (n createdPRNode) matches(req CreatePRRequest, headSHA, viewer string, started, finished time.Time) error {
	repo, number, err := ParsePRURL(n.URL)
	if err != nil || !strings.EqualFold(repo, req.Repo) || number != n.Number {
		return errors.New("candidate identity unverified")
	}
	created, err := time.Parse(time.RFC3339, n.CreatedAt)
	if err != nil || created.Before(started.Add(-createdPRClockSkew)) || created.After(finished.Add(createdPRClockSkew)) {
		return errors.New("candidate was not created by this call")
	}
	if viewer == "" || n.Author == nil || !strings.EqualFold(n.Author.Login, viewer) {
		return errors.New("candidate is not authored by the authenticated viewer")
	}
	switch {
	case !strings.EqualFold(n.State, "OPEN"):
		return errors.New("candidate is not open")
	case n.IsCrossRepository == nil || *n.IsCrossRepository || n.HeadRepository == nil || !strings.EqualFold(n.HeadRepository.NameWithOwner, req.Repo):
		return errors.New("candidate does not come from the configured repository")
	case n.HeadRefName != req.Head || n.BaseRefName != req.Base:
		return errors.New("candidate branches differ")
	case !git.IsFullCommitSHA(n.HeadRefOid) || !strings.EqualFold(n.HeadRefOid, headSHA):
		return errors.New("candidate head differs from the pushed commit")
	case n.IsDraft == nil || *n.IsDraft != req.Draft:
		return errors.New("candidate Draft state differs")
	case n.Title != req.Title || n.Body != req.Body:
		return errors.New("candidate title or body differs")
	case req.Milestone == "" && n.Milestone != nil,
		req.Milestone != "" && (n.Milestone == nil || n.Milestone.Title != req.Milestone):
		return errors.New("candidate Milestone differs")
	}
	return nil
}
