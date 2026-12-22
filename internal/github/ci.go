package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// CIFailure identifies a completed Actions attempt, not a branch protection state.
type CIFailure struct {
	RunID          int64
	Attempt        int
	Evidence       string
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

// FailedCI waits for the current PR workflows to settle before selecting a
// failure. Never infer a failure from BLOCKED (which includes missing reviews).
func (c *Client) FailedCI(ctx context.Context, repo string, s PRSnapshot) (*CIFailure, error) {
	r, err := c.latestFailure(ctx, repo, s)
	if err != nil || r == nil {
		return nil, err
	}
	return c.diagnoseCI(ctx, repo, *r)
}

// StillFailed checks that a delayed repair is still acting on the selected attempt.
func (c *Client) StillFailed(ctx context.Context, repo string, s PRSnapshot, f *CIFailure) (bool, error) {
	r, err := c.latestFailure(ctx, repo, s)
	return r != nil && r.ID == f.RunID && r.Attempt == f.Attempt, err
}

func (c *Client) latestFailure(ctx context.Context, repo string, s PRSnapshot) (*workflowRun, error) {
	raw, err := c.run(ctx, "api", fmt.Sprintf("repos/%s/actions/runs?event=pull_request&head_sha=%s&per_page=100", repo, s.HeadSHA))
	if err != nil {
		return nil, err
	}
	var page struct {
		Total int           `json:"total_count"`
		Runs  []workflowRun `json:"workflow_runs"`
	}
	if err = json.Unmarshal([]byte(raw), &page); err != nil {
		return nil, err
	}
	if page.Total != len(page.Runs) {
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
	var failed workflowRun
	for _, r := range latest {
		if r.Status != "completed" {
			return nil, nil
		}
		if (r.Conclusion == "failure" || r.Conclusion == "timed_out") && r.ID > failed.ID {
			failed = r
		}
	}
	if failed.ID == 0 {
		return nil, nil
	}
	return &failed, nil
}

func (c *Client) diagnoseCI(ctx context.Context, repo string, r workflowRun) (*CIFailure, error) {
	raw, err := c.run(ctx, "api", fmt.Sprintf("repos/%s/actions/runs/%d/attempts/%d/jobs?per_page=100", repo, r.ID, r.Attempt))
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
	f := &CIFailure{RunID: r.ID, Attempt: r.Attempt, Infrastructure: true}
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
			log, logErr := c.run(ctx, "run", "view", fmt.Sprint(r.ID), "--repo", repo, "--job", fmt.Sprint(j.ID), "--log-failed")
			if logErr != nil {
				log = ""
			}
			if len(log) > 8192 {
				log = log[len(log)-8192:]
			}
			f.Evidence = fmt.Sprintf("job %q, failed steps %q\n%s", j.Name, steps, log)
			return f, nil
		}
		annotations, err := c.run(ctx, "api", fmt.Sprintf("repos/%s/check-runs/%d/annotations", repo, j.ID))
		if err != nil {
			// A token may read Actions jobs but not Checks annotations. With
			// no executed steps we cannot exclude an account spending block.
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

// RetryCI requests a new attempt of the same workflow without changing code.
func (c *Client) RetryCI(ctx context.Context, repo string, id int64) error {
	_, err := c.run(ctx, "api", "--method", "POST", fmt.Sprintf("repos/%s/actions/runs/%d/rerun-failed-jobs", repo, id))
	return err
}
