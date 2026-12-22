package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"dumb-factory/internal/repoid"
)

const PRWriteTimeTolerance = 5 * time.Second

const commentScanLimit = 50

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

func (c *Client) confirmCommentPosted(ctx context.Context, repo, prURL, body string, started, finished time.Time) (bool, error) {
	urlRepo, number, err := ParsePRURL(prURL)
	owner, name, repoErr := repoid.ParsePath(repo)
	if err != nil || !strings.EqualFold(urlRepo, repo) || repoErr != nil || body == "" {
		return false, errors.New("incomplete expectation")
	}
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
	if pr.Comments == nil || pr.Comments.TotalCount == nil || len(pr.Comments.Nodes) != min(*pr.Comments.TotalCount, commentScanLimit) {
		return false, errors.New("comment list incomplete")
	}
	from, to := started.Add(-PRWriteTimeTolerance), finished.Add(PRWriteTimeTolerance)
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
