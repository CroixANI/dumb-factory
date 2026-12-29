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

const ApprovalLabel = "agent:ready"

var ErrApprovalRefused = errors.New("needs fresh " + ApprovalLabel + " approval from the authenticated maintainer")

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

func (c *Client) PublicApprovalRequired(ctx context.Context, owner, repo string) (bool, error) {
	var data struct{ Repository repositoryAccess }
	if err := c.graphQLPage(ctx, visibilityQuery, map[string]string{"owner": owner, "repo": repo}, "", "visibility", &data); err != nil {
		return false, err
	}
	return data.Repository.public(owner, repo)
}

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
		if data.Viewer.Login == "" {
			return ErrIncomplete
		}
		if err := r.Issue.approval(issue, data.Viewer.Login); !errors.Is(err, ErrApprovalRefused) {
			return err
		}
	case "":
		return ErrIncomplete
	}
	return fmt.Errorf("issue #%d %w", issue.Number, ErrApprovalRefused)
}

func (i *approvalIssue) approval(expected Issue, login string) error {
	if i == nil || i.Number != expected.Number || i.State == "" || i.Title == nil || i.Body == nil {
		return ErrIncomplete
	}
	if i.State != "OPEN" || *i.Title != expected.Title || *i.Body != expected.Body {
		return ErrApprovalRefused
	}
	next, err := i.Labels.nextCursor("labels", 1)
	if err != nil || next != "" {
		return ErrIncomplete
	}
	if !(Issue{Labels: i.Labels.Nodes}).HasLabel(ApprovalLabel) {
		return ErrApprovalRefused
	}
	var edited *time.Time
	if json.Unmarshal(i.LastEditedAt, &edited) != nil || i.TimelineItems.Nodes == nil {
		return ErrIncomplete
	}
	for n := len(i.TimelineItems.Nodes) - 1; n >= 0; n-- {
		e := i.TimelineItems.Nodes[n]
		if e.Type == "" || (e.Type == "LabeledEvent" || e.Type == "UnlabeledEvent") && e.Label.Name == "" {
			return ErrIncomplete
		}
		if e.Type != "LabeledEvent" && e.Type != "UnlabeledEvent" {
			return ErrApprovalRefused
		}
		if strings.EqualFold(e.Label.Name, ApprovalLabel) {
			if e.Type == "LabeledEvent" && (e.Actor.Login == "" || e.CreatedAt.IsZero()) {
				return ErrIncomplete
			}
			if e.Type == "LabeledEvent" && strings.EqualFold(e.Actor.Login, login) && (edited == nil || edited.Before(e.CreatedAt)) {
				return nil
			}
			return ErrApprovalRefused
		}
	}
	return ErrApprovalRefused
}

func (c *Client) AuthorizeArchive(ctx context.Context, owner, repo string, ms MilestoneInfo) error {
	if ms.Number <= 0 || !strings.HasPrefix(strings.TrimSpace(ms.Title), ReleaseMilestonePrefix) || !strings.EqualFold(ms.State, "open") || ms.OpenIssues != 0 || ms.ClosedIssues <= 0 {
		return errors.New("archive requires an eligible release milestone")
	}
	var data struct {
		Viewer     struct{ Login string }
		Repository struct {
			repositoryAccess
			Milestone struct {
				Number       int
				Title, State string
				Description  json.RawMessage
				Issues       struct{ TotalCount *int }
			}
		}
	}
	vars := map[string]string{"owner": owner, "repo": repo, "number": strconv.Itoa(ms.Number)}
	if err := c.graphQLPage(ctx, archiveApprovalQuery, vars, "", "milestone", &data); err != nil {
		return err
	}
	r := data.Repository
	required, err := r.public(owner, repo)
	if err != nil || !required {
		return err
	}
	switch r.ViewerPermission {
	case "WRITE", "MAINTAIN", "ADMIN":
	default:
		return errors.New("archive requires repository write access")
	}
	m := r.Milestone
	var description string
	if data.Viewer.Login == "" || m.Number != ms.Number || m.State != "OPEN" || m.Title != ms.Title || json.Unmarshal(m.Description, &description) != nil || description != ms.Description || m.Issues.TotalCount == nil || *m.Issues.TotalCount != 0 {
		return fmt.Errorf("cannot verify archive approval for milestone #%d", ms.Number)
	}
	return nil
}
