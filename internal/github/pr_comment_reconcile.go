package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// commentTimeTolerance is how far outside the comment call's time window
// GitHub may date a comment created for that call. GitHub timestamps have
// whole-second precision and come from another clock; a comment dated outside
// the widened window is never ours.
const commentTimeTolerance = 5 * time.Second

// commentScanLimit is the number of newest comments one read asks for; it
// must match last: in commentReconcileQuery.
const commentScanLimit = 50

// commentReconcileQuery reads the authenticated viewer and the newest
// comments of one pull request. last:50 with totalCount is
// enough to tell a fully covered window from a truncated one.
const commentReconcileQuery = `query($owner:String!,$name:String!,$number:Int!){
  viewer{login}
  repository(owner:$owner,name:$name){
    pullRequest(number:$number){
      number url
      repository{nameWithOwner}
      comments(last:50){
        totalCount
        nodes{body createdAt lastEditedAt author{login}}
      }
    }
  }
}`

// confirmCommentPosted reads once whether the comment body reached the pull
// request prURL of repo although gh reported an error. started and finished
// are the host clock before and after the write. It makes one GraphQL read and
// never writes. It reports true only when the response names exactly this
// repository, URL and number, the authenticated viewer is known, the read
// covers every comment that can fall inside the window, and exactly one
// comment in the widened window has the viewer as author, exactly this body
// and no edit. Missing fields, truncated or ambiguous results, and stale,
// future, foreign or edited comments never confirm. It never logs bodies.
func (c *Client) confirmCommentPosted(ctx context.Context, repo, prURL, body string, started, finished time.Time) (bool, error) {
	urlRepo, number, err := ParsePRURL(prURL)
	if err != nil || !strings.EqualFold(urlRepo, repo) || validateRepo(repo) != nil || body == "" {
		return false, errors.New("incomplete expectation")
	}
	owner, name, _ := strings.Cut(repo, "/")
	out, err := c.run(ctx, "api", "graphql", "-f", "query="+commentReconcileQuery,
		"-f", "owner="+owner, "-f", "name="+name, "-F", fmt.Sprintf("number=%d", number))
	if err != nil {
		return false, fmt.Errorf("read comments: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	var resp struct {
		Errors []json.RawMessage `json:"errors"`
		Data   *struct {
			Viewer struct {
				Login string `json:"login"`
			} `json:"viewer"`
			Repository *struct {
				PullRequest *struct {
					Number     int    `json:"number"`
					URL        string `json:"url"`
					Repository *struct {
						NameWithOwner string `json:"nameWithOwner"`
					} `json:"repository"`
					Comments *struct {
						TotalCount *int `json:"totalCount"`
						Nodes      []struct {
							Body         *string         `json:"body"`
							CreatedAt    string          `json:"createdAt"`
							LastEditedAt json.RawMessage `json:"lastEditedAt"`
							Author       *struct {
								Login string `json:"login"`
							} `json:"author"`
						} `json:"nodes"`
					} `json:"comments"`
				} `json:"pullRequest"`
			} `json:"repository"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		return false, errors.New("undecodable response")
	}
	if len(resp.Errors) > 0 || resp.Data == nil || resp.Data.Repository == nil || resp.Data.Repository.PullRequest == nil {
		return false, errors.New("incomplete response")
	}
	pr, viewer := resp.Data.Repository.PullRequest, resp.Data.Viewer.Login
	gotRepo, gotNumber, err := ParsePRURL(pr.URL)
	if viewer == "" || err != nil || !strings.EqualFold(gotRepo, repo) || gotNumber != number || pr.Number != number ||
		pr.Repository == nil || !strings.EqualFold(pr.Repository.NameWithOwner, repo) {
		return false, errors.New("pull request identity unverified")
	}
	// A page shorter than min(totalCount, limit) is partial: it proves nothing
	// about the window even when it holds an older comment.
	if pr.Comments == nil || pr.Comments.TotalCount == nil || len(pr.Comments.Nodes) != min(*pr.Comments.TotalCount, commentScanLimit) {
		return false, errors.New("comment list incomplete")
	}
	from, to := started.Add(-commentTimeTolerance), finished.Add(commentTimeTolerance)
	// The read covers the window when it holds every comment, or when some
	// inspected comment predates the window (the newest are read, so nothing
	// inside the window is missing).
	covered := *pr.Comments.TotalCount == len(pr.Comments.Nodes)
	matches := 0
	for _, n := range pr.Comments.Nodes {
		created, err := time.Parse(time.RFC3339, n.CreatedAt)
		if err != nil || n.Body == nil || n.Author == nil || n.Author.Login == "" || len(n.LastEditedAt) == 0 {
			return false, errors.New("comment evidence incomplete")
		}
		if created.Before(from) {
			covered = true
		}
		if created.Before(from) || created.After(to) || !strings.EqualFold(n.Author.Login, viewer) || *n.Body != body {
			continue
		}
		if string(n.LastEditedAt) != "null" {
			return false, errors.New("matching comment was edited")
		}
		matches++
	}
	switch {
	case !covered:
		return false, errors.New("comment window not fully read")
	case matches != 1:
		return false, fmt.Errorf("%d matching comments, want exactly one", matches)
	}
	return true, nil
}
