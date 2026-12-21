package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ApprovalLabel is reserved for explicit public issue approval.
const ApprovalLabel = "agent:ready"

const visibilityQuery = `query LaunchVisibility($owner:String!, $repo:String!) {
 repository(owner:$owner,name:$repo) { nameWithOwner visibility }
}`

const approvalQuery = `
query LaunchApproval($owner:String!, $repo:String!, $number:Int!) {
 viewer { login }
 repository(owner:$owner,name:$repo) {
  nameWithOwner visibility viewerPermission
  issue(number:$number) {
   number title body state lastEditedAt
   labels(first:100) { nodes { name } pageInfo { hasNextPage } }
   timelineItems(last:100,itemTypes:[LABELED_EVENT,UNLABELED_EVENT,RENAMED_TITLE_EVENT,REOPENED_EVENT]) {
    nodes {
     __typename
     ... on LabeledEvent { createdAt actor { login } label { name } }
     ... on UnlabeledEvent { label { name } }
    }
   }
  }
 }
}
`

type repositoryAccess struct {
	NameWithOwner, Visibility, ViewerPermission string
	Issue                                       *approvalIssue
}

type approvalIssue struct {
	Number        int
	State         string
	Title, Body   *string
	LastEditedAt  json.RawMessage
	Labels        *connection[Label]
	TimelineItems struct {
		Nodes []struct {
			Type      string `json:"__typename"`
			CreatedAt time.Time
			Actor     struct{ Login string }
			Label     Label
		}
	}
}

func (r repositoryAccess) public(owner, repo string) (bool, error) {
	if !strings.EqualFold(r.NameWithOwner, owner+"/"+repo) {
		return false, errors.New("cannot verify repository identity")
	}
	switch r.Visibility {
	case "PRIVATE":
		return false, nil
	case "PUBLIC", "INTERNAL":
		return true, nil
	default:
		return false, errors.New("cannot verify repository visibility")
	}
}

// PublicApprovalRequired rejects incomplete visibility reads.
func (c *Client) PublicApprovalRequired(ctx context.Context, owner, repo string) (bool, error) {
	var data struct{ Repository repositoryAccess }
	if err := c.graphQLPage(ctx, visibilityQuery, map[string]string{"owner": owner, "repo": repo}, "", "visibility", &data); err != nil {
		return false, err
	}
	return data.Repository.public(owner, repo)
}

// AuthorizeLaunch rechecks the exact issue supplied to the agent. Only the
// authenticated maintainer can approve it. A missing issue denotes an
// unattended archive or recovered PR with no approved issue snapshot.
func (c *Client) AuthorizeLaunch(ctx context.Context, owner, repo string, issue Issue) error {
	if issue.Number <= 0 {
		required, err := c.PublicApprovalRequired(ctx, owner, repo)
		if err != nil {
			return err
		}
		if required {
			return errors.New("public agent launch requires an approved issue")
		}
		return nil
	}
	var data struct {
		Viewer     struct{ Login string }
		Repository repositoryAccess
	}
	vars := map[string]string{"owner": owner, "repo": repo, "number": strconv.Itoa(issue.Number)}
	if err := c.graphQLPage(ctx, approvalQuery, vars, "", "visibility", &data); err != nil {
		return err
	}
	r := data.Repository
	required, err := r.public(owner, repo)
	if err != nil || !required {
		return err
	}
	switch r.ViewerPermission {
	case "ADMIN", "MAINTAIN", "WRITE":
		if data.Viewer.Login != "" && r.Issue.approved(issue, data.Viewer.Login) {
			return nil
		}
	}
	return fmt.Errorf("issue #%d needs fresh %s approval from the authenticated maintainer", issue.Number, ApprovalLabel)
}

func (i *approvalIssue) approved(expected Issue, login string) bool {
	if i == nil || i.Number != expected.Number || i.State != "OPEN" || i.Title == nil || *i.Title != expected.Title || i.Body == nil || *i.Body != expected.Body || i.Labels == nil {
		return false
	}
	next, err := i.Labels.nextCursor("labels", 1)
	if err != nil || next != "" || !(Issue{Labels: i.Labels.Nodes}).HasLabel(ApprovalLabel) {
		return false
	}
	var edited *time.Time
	if json.Unmarshal(i.LastEditedAt, &edited) != nil {
		return false
	}
	// Walk backwards so unrelated labels do not invalidate an approval.
	// If history is truncated before the grant, refuse the launch.
	for n := len(i.TimelineItems.Nodes) - 1; n >= 0; n-- {
		e := i.TimelineItems.Nodes[n]
		if (e.Type != "LabeledEvent" && e.Type != "UnlabeledEvent") || e.Label.Name == "" {
			return false
		}
		if strings.EqualFold(e.Label.Name, ApprovalLabel) {
			return e.Type == "LabeledEvent" && strings.EqualFold(e.Actor.Login, login) && !e.CreatedAt.IsZero() && (edited == nil || edited.Before(e.CreatedAt))
		}
	}
	return false
}
