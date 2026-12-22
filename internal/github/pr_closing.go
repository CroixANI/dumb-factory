package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"dumb-factory/internal/repoid"
)

const ClosingMaxComments = 100

var ErrCommentMissing = errors.New("requested comment is missing or deleted")

var closingIDRe = regexp.MustCompile(`^[A-Za-z0-9_=+/-]{1,200}$`)

type PRCommentVersion struct {
	ID           string
	Author       PRActor
	CreatedAt    time.Time
	Edited       bool
	LastEditedAt time.Time
}

type PRClosingEvidence struct {
	Evidence         PREligibilityEvidence
	CommentCount     int
	LastCommentID    string
	LabelEventCount  int
	LastLabelEventID string
	Comments         []PRCommentVersion
	PromotionEvents  []PRPromotionEvent
}

func closingQuery(ids []string, promotion bool) string {
	nodes := ""
	if len(ids) > 0 {
		quoted := make([]string, len(ids))
		for i, id := range ids {
			quoted[i] = strconv.Quote(id)
		}
		nodes = `
  nodes(ids: [` + strings.Join(quoted, ", ") + `]) {
    __typename
    ... on IssueComment { id createdAt lastEditedAt author { __typename login } }
  }`
	}
	timeline := ""
	if promotion {
		timeline = promotionTimelineFields
	}
	return `query($owner: String!, $repo: String!, $number: Int!) {
  viewer { __typename login }
  repository(owner: $owner, name: $repo) {
    pullRequest(number: $number) {
      ` + eligibilityPRFields + `
      comments(last: 1) { totalCount nodes { id } }
      timelineItems(itemTypes: [LABELED_EVENT, UNLABELED_EVENT], last: 1) {
        filteredCount
        nodes { __typename ... on LabeledEvent { id } ... on UnlabeledEvent { id } }
      }
      ` + timeline + `
    }
  }` + nodes + `
}`
}

type closingNode struct {
	eligibilityNode
	PromotionEvents *claimConn[promotionEventNode] `json:"promotionEvents"`
	Comments        *struct {
		TotalCount *int `json:"totalCount"`
		Nodes      []struct {
			ID string `json:"id"`
		} `json:"nodes"`
	} `json:"comments"`
	TimelineItems *struct {
		FilteredCount *int `json:"filteredCount"`
		Nodes         []struct {
			Type string `json:"__typename"`
			ID   string `json:"id"`
		} `json:"nodes"`
	} `json:"timelineItems"`
}

func closingNewest(what string, total *int, ids []string) (int, string, error) {
	if total == nil || *total < 0 {
		return 0, "", fmt.Errorf("%s: totalCount missing: %w", what, ErrIncomplete)
	}
	want := min(*total, 1)
	if len(ids) != want {
		return 0, "", fmt.Errorf("%s: read %d newest of %d: %w", what, len(ids), *total, ErrIncomplete)
	}
	if want == 1 && ids[0] == "" {
		return 0, "", fmt.Errorf("%s: newest item has no ID: %w", what, ErrIncomplete)
	}
	if want == 0 {
		return *total, "", nil
	}
	return *total, ids[0], nil
}

func (c *Client) FetchPRClosingEvidence(ctx context.Context, repo string, number int, commentIDs []string) (PRClosingEvidence, error) {
	return c.fetchPRClosingEvidence(ctx, repo, number, commentIDs, false)
}

func (c *Client) FetchPRPromotionClosingEvidence(ctx context.Context, repo string, number int, commentIDs []string) (PRClosingEvidence, error) {
	return c.fetchPRClosingEvidence(ctx, repo, number, commentIDs, true)
}

func (c *Client) fetchPRClosingEvidence(ctx context.Context, repo string, number int, commentIDs []string, promotion bool) (PRClosingEvidence, error) {
	owner, name, err := repoid.ParsePath(repo)
	if err != nil {
		return PRClosingEvidence{}, fmt.Errorf("fetch PR closing evidence: %w", err)
	}
	if number <= 0 {
		return PRClosingEvidence{}, fmt.Errorf("fetch PR closing evidence: invalid pull request number %d", number)
	}
	if len(commentIDs) > ClosingMaxComments {
		return PRClosingEvidence{}, fmt.Errorf("fetch PR closing evidence: %d comments exceed the limit of %d: %w", len(commentIDs), ClosingMaxComments, ErrIncomplete)
	}
	seen := map[string]bool{}
	for _, id := range commentIDs {
		if !closingIDRe.MatchString(id) || seen[id] {
			return PRClosingEvidence{}, fmt.Errorf("fetch PR closing evidence: comment ID %q is invalid or repeated", id)
		}
		seen[id] = true
	}
	if err := ctx.Err(); err != nil {
		return PRClosingEvidence{}, err
	}
	var data struct {
		Viewer     *historyActor `json:"viewer"`
		Repository *struct {
			PullRequest *closingNode `json:"pullRequest"`
		} `json:"repository"`
		Nodes []*struct {
			Type         string          `json:"__typename"`
			ID           string          `json:"id"`
			CreatedAt    string          `json:"createdAt"`
			LastEditedAt json.RawMessage `json:"lastEditedAt"`
			Author       *historyActor   `json:"author"`
		} `json:"nodes"`
	}
	vars := map[string]string{"owner": owner, "repo": name, "number": strconv.Itoa(number)}
	if err := c.graphQLPage(ctx, closingQuery(commentIDs, promotion), vars, "", "pullRequest", &data); err != nil {
		return PRClosingEvidence{}, fmt.Errorf("read closing evidence of %s#%d: %w", repo, number, err)
	}
	if err := ctx.Err(); err != nil {
		return PRClosingEvidence{}, err
	}
	where := fmt.Sprintf("closing evidence of %s#%d", repo, number)
	if data.Repository == nil || data.Repository.PullRequest == nil {
		return PRClosingEvidence{}, fmt.Errorf("%s: pull request missing: %w", where, ErrIncomplete)
	}
	pr := data.Repository.PullRequest
	ev, err := decodeEligibility(repo, number, data.Viewer, &struct {
		PullRequest *eligibilityNode `json:"pullRequest"`
	}{PullRequest: &pr.eligibilityNode})
	if err != nil {
		return PRClosingEvidence{}, fmt.Errorf("eligibility of %s#%d: %w", repo, number, err)
	}
	out := PRClosingEvidence{Evidence: ev}
	if pr.Comments == nil || pr.TimelineItems == nil {
		return PRClosingEvidence{}, fmt.Errorf("%s: history identities missing: %w", where, ErrIncomplete)
	}
	var newest []string
	for _, n := range pr.Comments.Nodes {
		newest = append(newest, n.ID)
	}
	if out.CommentCount, out.LastCommentID, err = closingNewest(where+": comments", pr.Comments.TotalCount, newest); err != nil {
		return PRClosingEvidence{}, err
	}
	newest = nil
	for _, n := range pr.TimelineItems.Nodes {
		if n.Type != "LabeledEvent" && n.Type != "UnlabeledEvent" {
			return PRClosingEvidence{}, fmt.Errorf("%s: newest timeline item is not a label event: %w", where, ErrInconsistent)
		}
		newest = append(newest, n.ID)
	}
	if out.LabelEventCount, out.LastLabelEventID, err = closingNewest(where+": label events", pr.TimelineItems.FilteredCount, newest); err != nil {
		return PRClosingEvidence{}, err
	}
	if len(data.Nodes) != len(commentIDs) {
		return PRClosingEvidence{}, fmt.Errorf("%s: read %d of %d comments: %w", where, len(data.Nodes), len(commentIDs), ErrIncomplete)
	}
	for i, n := range data.Nodes {
		if n == nil {
			return PRClosingEvidence{}, fmt.Errorf("%s: comment %s: %w: %w", where, commentIDs[i], ErrCommentMissing, ErrIncomplete)
		}
		author, ok := n.Author.actor()
		if n.Type != "IssueComment" || n.ID != commentIDs[i] {
			return PRClosingEvidence{}, fmt.Errorf("%s: node %d is not the requested comment: %w", where, i, ErrInconsistent)
		}
		if !ok || len(n.LastEditedAt) == 0 {
			return PRClosingEvidence{}, fmt.Errorf("%s: comment %s evidence incomplete: %w", where, n.ID, ErrIncomplete)
		}
		created, err := parseHistoryTime(n.CreatedAt, "comment creation")
		if err != nil {
			return PRClosingEvidence{}, err
		}
		v := PRCommentVersion{ID: n.ID, Author: author, CreatedAt: created}
		if string(n.LastEditedAt) != "null" {
			var s string
			if err := json.Unmarshal(n.LastEditedAt, &s); err != nil {
				return PRClosingEvidence{}, fmt.Errorf("%s: comment edit time: %w: %w", where, ErrIncomplete, err)
			}
			if v.LastEditedAt, err = parseHistoryTime(s, "comment edit"); err != nil {
				return PRClosingEvidence{}, err
			}
			if v.LastEditedAt.Before(created) {
				return PRClosingEvidence{}, fmt.Errorf("%s: comment %s edited before it was created: %w", where, n.ID, ErrInconsistent)
			}
			v.Edited = true
		}
		out.Comments = append(out.Comments, v)
	}
	if promotion {
		if out.PromotionEvents, err = decodePromotionEvents(pr.PromotionEvents); err != nil {
			return PRClosingEvidence{}, fmt.Errorf("%s: %w", where, err)
		}
	}
	return out, nil
}
