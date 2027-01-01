package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

type FailedRunAttempt struct {
	RunID   int64
	Attempt int
}

type CIFailure struct {
	RunID          int64
	Attempt        int
	Evidence       string
	FailedSteps    string
	Infrastructure bool
	Blocked        bool
}

type workflowRun struct {
	ID       int64
	Workflow int64  `json:"workflow_id"`
	Attempt  int    `json:"run_attempt"`
	SHA      string `json:"head_sha"`
	Branch   string `json:"head_branch"`
	Source   struct {
		Name string `json:"full_name"`
	} `json:"head_repository"`
	PRs                       []struct{ Number int } `json:"pull_requests"`
	Event, Status, Conclusion string
}

const (
	CIPending = "pending"
	CIPassed  = "passed"
	CIFailed  = "failed"
)

type CIStatus struct {
	Conclusion string
	Failed     *FailedRunAttempt
}

func (c *Client) FailedRun(ctx context.Context, repo string, s PRSnapshot) (*FailedRunAttempt, error) {
	status, err := c.CIStatus(ctx, repo, s)
	return status.Failed, err
}

func (c *Client) FailedCI(ctx context.Context, repo string, s PRSnapshot) (*CIFailure, error) {
	status, err := c.CIStatus(ctx, repo, s)
	if err != nil || status.Failed == nil {
		return nil, err
	}
	return c.DiagnoseCI(ctx, repo, *status.Failed)
}

func (c *Client) StillFailed(ctx context.Context, repo string, s PRSnapshot, f *CIFailure) (bool, error) {
	status, err := c.CIStatus(ctx, repo, s)
	return status.Failed != nil && status.Failed.RunID == f.RunID && status.Failed.Attempt == f.Attempt, err
}

func (c *Client) CIStatus(ctx context.Context, repo string, s PRSnapshot) (CIStatus, error) {
	latest, err := c.latestRuns(ctx, repo, s)
	if err != nil {
		return CIStatus{}, err
	}
	return summarizeRuns(latest), nil
}

func summarizeRuns(latest map[int64]workflowRun) CIStatus {
	if len(latest) == 0 {
		return CIStatus{}
	}
	var failed workflowRun
	passed := true
	for _, r := range latest {
		if r.Status != "completed" {
			return CIStatus{Conclusion: CIPending}
		}
		switch r.Conclusion {
		case "failure", "timed_out":
			if r.ID > failed.ID {
				failed = r
			}
		case "success", "neutral", "skipped":
		default:
			passed = false
		}
	}
	switch {
	case failed.ID != 0:
		return CIStatus{Conclusion: CIFailed, Failed: &FailedRunAttempt{RunID: failed.ID, Attempt: failed.Attempt}}
	case passed:
		return CIStatus{Conclusion: CIPassed}
	}
	return CIStatus{}
}

func (c *Client) latestRuns(ctx context.Context, repo string, s PRSnapshot) (map[int64]workflowRun, error) {
	raw, err := c.run(ctx, "api", fmt.Sprintf("repos/%s/actions/runs?event=pull_request&head_sha=%s&per_page=100", repo, s.HeadSHA))
	if err != nil {
		return nil, err
	}
	var page struct {
		Total *int          `json:"total_count"`
		Runs  []workflowRun `json:"workflow_runs"`
	}
	if err = json.Unmarshal([]byte(raw), &page); err != nil {
		return nil, err
	}
	if page.Total == nil || page.Runs == nil || *page.Total != len(page.Runs) {
		return nil, errors.New("incomplete workflow list")
	}
	latest := map[int64]workflowRun{}
	for _, r := range page.Runs {
		if r.Event != "pull_request" || r.SHA != s.HeadSHA || r.Branch != s.HeadRefName || !strings.EqualFold(r.Source.Name, repo) || len(r.PRs) != 1 || r.PRs[0].Number != s.Number {
			continue
		}
		if r.Workflow <= 0 || r.ID <= 0 || r.Attempt <= 0 {
			return nil, errors.New("incomplete workflow identity")
		}
		if r.ID > latest[r.Workflow].ID {
			latest[r.Workflow] = r
		}
	}
	return latest, nil
}

func (c *Client) DiagnoseCI(ctx context.Context, repo string, r FailedRunAttempt) (*CIFailure, error) {
	raw, err := c.run(ctx, "api", fmt.Sprintf("repos/%s/actions/runs/%d/attempts/%d/jobs?per_page=100", repo, r.RunID, r.Attempt))
	if err != nil {
		return nil, err
	}
	var page struct {
		Total int `json:"total_count"`
		Jobs  []struct {
			ID               int64
			Name, Conclusion string
			Steps            []struct{ Name, Conclusion string }
		}
	}
	if err = json.Unmarshal([]byte(raw), &page); err != nil {
		return nil, err
	}
	if len(page.Jobs) == 0 || len(page.Jobs) != page.Total {
		return nil, errors.New("incomplete CI jobs")
	}
	f := &CIFailure{RunID: r.RunID, Attempt: r.Attempt, Infrastructure: true}
	for _, j := range page.Jobs {
		if j.ID <= 0 || (j.Conclusion != "failure" && j.Conclusion != "timed_out") {
			continue
		}
		var steps []string
		for _, step := range j.Steps {
			if step.Conclusion == "failure" || step.Conclusion == "timed_out" {
				steps = append(steps, step.Name)
			}
		}
		if len(steps) > 0 {
			f.Infrastructure = false
			log, logErr := c.run(ctx, "run", "view", fmt.Sprint(r.RunID), "--repo", repo, "--job", fmt.Sprint(j.ID), "--log-failed")
			if logErr != nil {
				log = ""
			}
			if len(log) > 8192 {
				log = log[len(log)-8192:]
			}
			f.FailedSteps = fmt.Sprintf("job %q, failed steps %q", j.Name, steps)
			f.Evidence = f.FailedSteps + "\n" + log
			return f, nil
		}
		annotations, err := c.run(ctx, "api", fmt.Sprintf("repos/%s/check-runs/%d/annotations", repo, j.ID))
		if err != nil {
			if len(j.Steps) == 0 {
				f.Blocked = true
				return f, nil
			}
			continue
		}
		for _, phrase := range []string{"billing", "spending limit", "payment", "insufficient funds", "account is locked", "actions minutes", "budget"} {
			if strings.Contains(strings.ToLower(annotations), phrase) {
				f.Blocked = true
				return f, nil
			}
		}
	}
	return f, nil
}

func (c *Client) RetryCI(ctx context.Context, repo string, id int64) error {
	_, err := c.run(ctx, "api", "--method", "POST", fmt.Sprintf("repos/%s/actions/runs/%d/rerun-failed-jobs", repo, id))
	return err
}
