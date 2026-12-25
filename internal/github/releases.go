package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"time"
)

const ReleaseWorkflowFile = "release.yml"

type Release struct {
	ID          int64      `json:"id"`
	Tag         string     `json:"tag_name"`
	Draft       bool       `json:"draft"`
	Prerelease  bool       `json:"prerelease"`
	CreatedAt   time.Time  `json:"created_at"`
	PublishedAt *time.Time `json:"published_at"`
	URL         string     `json:"html_url"`
}

type WorkflowRunAttempt struct {
	RunID        int64      `json:"id"`
	Attempt      int        `json:"run_attempt"`
	WorkflowID   int64      `json:"workflow_id"`
	WorkflowPath string     `json:"path"`
	DisplayTitle string     `json:"display_title"`
	Event        string     `json:"event"`
	HeadBranch   string     `json:"head_branch"`
	HeadSHA      string     `json:"head_sha"`
	Status       string     `json:"status"`
	Conclusion   string     `json:"conclusion"`
	CreatedAt    time.Time  `json:"created_at"`
	StartedAt    *time.Time `json:"run_started_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
	URL          string     `json:"html_url"`
}

func (r WorkflowRunAttempt) valid() bool {
	return r.RunID > 0 && r.Attempt > 0 && r.WorkflowID > 0 && r.Status != "" && r.Event != "" && !r.CreatedAt.IsZero()
}

type workflowRunsPage struct {
	Total *int                 `json:"total_count"`
	Runs  []WorkflowRunAttempt `json:"workflow_runs"`
}

func (p workflowRunsPage) items() []WorkflowRunAttempt { return p.Runs }

func (p workflowRunsPage) total() (int, bool) {
	if p.Total == nil {
		return 0, false
	}
	return *p.Total, true
}

func (c *Client) ListReleases(ctx context.Context, owner, repo string) ([]Release, error) {
	items, err := restList[Release](ctx, c, fmt.Sprintf("repos/%s/%s/releases", owner, repo))
	if err != nil {
		return nil, err
	}
	for _, r := range items {
		if r.ID <= 0 || r.Tag == "" || r.CreatedAt.IsZero() {
			return nil, fmt.Errorf("releases of %s/%s: invalid release: %w", owner, repo, ErrIncomplete)
		}
	}
	return items, nil
}

func (c *Client) ListWorkflowRuns(ctx context.Context, owner, repo, workflow string) ([]WorkflowRunAttempt, error) {
	path := fmt.Sprintf("repos/%s/%s/actions/workflows/%s/runs", owner, repo, url.PathEscape(workflow))
	runs, err := restPages[WorkflowRunAttempt, workflowRunsPage](ctx, c, path, func(r WorkflowRunAttempt) int64 { return r.RunID })
	if err != nil {
		return nil, err
	}
	for _, r := range runs {
		if !r.valid() {
			return nil, fmt.Errorf("runs of %s: invalid workflow run %d: %w", workflow, r.RunID, ErrIncomplete)
		}
	}
	return runs, nil
}

func (c *Client) GetWorkflowRunAttempt(ctx context.Context, owner, repo string, runID int64, attempt int) (WorkflowRunAttempt, error) {
	path := fmt.Sprintf("repos/%s/%s/actions/runs/%d/attempts/%d", owner, repo, runID, attempt)
	out, err := c.run(ctx, "api", path)
	if err != nil {
		return WorkflowRunAttempt{}, fmt.Errorf("gh api %s: %w", path, classifyAPIError(err))
	}
	var r WorkflowRunAttempt
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		return WorkflowRunAttempt{}, fmt.Errorf("parse %s: %w: %w", path, ErrIncomplete, err)
	}
	if !r.valid() || r.RunID != runID || r.Attempt != attempt {
		return WorkflowRunAttempt{}, fmt.Errorf("parse %s: attempt identity mismatch: %w", path, ErrIncomplete)
	}
	return r, nil
}
