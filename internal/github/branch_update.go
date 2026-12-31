package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"dumb-factory/internal/git"
	"dumb-factory/internal/repoid"
)

var ErrUpdateRejected = errors.New("GitHub rejected the branch update")

func (c *Client) RequiresUpToDateMain(ctx context.Context, repo string) (bool, error) {
	if _, _, err := repoid.ParsePath(repo); err != nil {
		return false, err
	}
	fromRules, rulesErr := c.rulesRequireUpToDateMain(ctx, repo)
	if fromRules {
		return true, nil
	}
	fromProtection, protectionErr := c.protectionRequiresUpToDateMain(ctx, repo)
	if fromProtection {
		return true, nil
	}
	return false, errors.Join(rulesErr, protectionErr)
}

func (c *Client) rulesRequireUpToDateMain(ctx context.Context, repo string) (bool, error) {
	type rule struct {
		Type       string `json:"type"`
		Parameters struct {
			Strict bool `json:"strict_required_status_checks_policy"`
		} `json:"parameters"`
	}
	rules, err := restList[rule](ctx, c, fmt.Sprintf("repos/%s/rules/branches/main", repo))
	if err != nil {
		return false, fmt.Errorf("read rulesets of main: %w", err)
	}
	for _, r := range rules {
		if r.Type == "required_status_checks" && r.Parameters.Strict {
			return true, nil
		}
	}
	return false, nil
}

func (c *Client) protectionRequiresUpToDateMain(ctx context.Context, repo string) (bool, error) {
	out, err := c.run(ctx, "api", fmt.Sprintf("repos/%s/branches/main/protection/required_status_checks", repo))
	if err != nil {
		msg := strings.ToLower(err.Error())
		if strings.Contains(msg, "branch not protected") || strings.Contains(msg, "required status checks not enabled") {
			return false, nil
		}
		return false, fmt.Errorf("read classic protection of main: %w", classifyAPIError(err))
	}
	var checks struct {
		Strict *bool `json:"strict"`
	}
	if err := json.Unmarshal([]byte(out), &checks); err != nil {
		return false, fmt.Errorf("decode classic protection of main: %w", err)
	}
	if checks.Strict == nil {
		return false, fmt.Errorf("classic protection of main: %w", ErrIncomplete)
	}
	return *checks.Strict, nil
}

func (c *Client) CommitsBehindMain(ctx context.Context, repo, head string) (behind int, main string, err error) {
	if _, _, err := repoid.ParsePath(repo); err != nil {
		return 0, "", err
	}
	if !git.IsFullCommitSHA(head) {
		return 0, "", fmt.Errorf("compare with main: invalid head %q", head)
	}
	out, err := c.run(ctx, "api", fmt.Sprintf("repos/%s/compare/main...%s?per_page=1", repo, head),
		"--jq", "{behind: .behind_by, main: .base_commit.sha}")
	if err != nil {
		return 0, "", fmt.Errorf("compare %s with main: %w", head, classifyAPIError(err))
	}
	var comparison struct {
		Behind *int   `json:"behind"`
		Main   string `json:"main"`
	}
	if err := json.Unmarshal([]byte(out), &comparison); err != nil {
		return 0, "", fmt.Errorf("decode comparison of %s with main: %w", head, err)
	}
	if comparison.Behind == nil || !git.IsFullCommitSHA(comparison.Main) {
		return 0, "", fmt.Errorf("compare %s with main: %w", head, ErrIncomplete)
	}
	return *comparison.Behind, comparison.Main, nil
}

func (c *Client) UpdatePRBranch(ctx context.Context, repo string, number int, expectedHead string) error {
	if _, _, err := repoid.ParsePath(repo); err != nil {
		return err
	}
	if number <= 0 || !git.IsFullCommitSHA(expectedHead) {
		return fmt.Errorf("update branch: invalid pull request #%d or head %q", number, expectedHead)
	}
	_, err := c.run(ctx, "api", "--hostname", "github.com", "--method", "PUT",
		fmt.Sprintf("repos/%s/pulls/%d/update-branch", repo, number), "-f", "expected_head_sha="+expectedHead)
	if err == nil {
		return nil
	}
	err = classifyAPIError(err)
	if errors.Is(err, ErrForbidden) || errors.Is(err, ErrNotFound) || strings.Contains(strings.ToLower(err.Error()), "(http 422)") {
		return fmt.Errorf("%w: %w", ErrUpdateRejected, err)
	}
	return fmt.Errorf("update branch of %s#%d: %w", repo, number, err)
}
