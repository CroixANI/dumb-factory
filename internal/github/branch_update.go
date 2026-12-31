package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"dumb-factory/internal/git"
	"dumb-factory/internal/repoid"
)

var (
	ErrUpdateRejected     = errors.New("GitHub rejected the branch update")
	ErrUpdateNotStarted   = errors.New("the branch update did not start")
	ErrUpdateNotRequested = errors.New("commit does not come from the requested branch update")
)

var signatureCheckUnavailable = []string{"GPGVERIFY_UNAVAILABLE", "GPGVERIFY_ERROR"}

var beforeTransmission = []string{"tls handshake timeout", "tls: failed to verify certificate", "dial tcp", "no such host", "error connecting to "}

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
			Strict bool              `json:"strict_required_status_checks_policy"`
			Checks []json.RawMessage `json:"required_status_checks"`
		} `json:"parameters"`
	}
	rules, err := restList[rule](ctx, c, fmt.Sprintf("repos/%s/rules/branches/main", repo))
	if err != nil {
		return false, fmt.Errorf("read rulesets of main: %w", err)
	}
	for _, r := range rules {
		if r.Type == "required_status_checks" && r.Parameters.Strict && len(r.Parameters.Checks) > 0 {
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
	msg := strings.ToLower(err.Error())
	if errors.Is(err, ErrForbidden) || errors.Is(err, ErrNotFound) || strings.Contains(msg, "(http 422)") {
		return fmt.Errorf("%w: %w", ErrUpdateRejected, err)
	}
	if errors.Is(err, ErrRateLimited) || slices.ContainsFunc(beforeTransmission, func(cause string) bool { return strings.Contains(msg, cause) }) {
		return fmt.Errorf("%w: %w", ErrUpdateNotStarted, err)
	}
	return fmt.Errorf("update branch of %s#%d: %w", repo, number, err)
}

func (c *Client) AccountID(ctx context.Context) (int64, error) {
	out, err := c.run(ctx, "api", "--hostname", "github.com", "graphql", "-f", "query="+accountQuery)
	if err != nil {
		return 0, fmt.Errorf("read the gh account: %w", classifyAPIError(err))
	}
	var resp struct {
		Errors []json.RawMessage `json:"errors"`
		Data   struct {
			Viewer struct {
				ID int64 `json:"databaseId"`
			} `json:"viewer"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		return 0, fmt.Errorf("decode the gh account: %w", err)
	}
	if len(resp.Errors) > 0 || resp.Data.Viewer.ID <= 0 {
		return 0, fmt.Errorf("read the gh account: %w", ErrIncomplete)
	}
	return resp.Data.Viewer.ID, nil
}

func (c *Client) ConfirmBranchUpdate(ctx context.Context, repo, commit string, account int64, from, until time.Time) error {
	owner, name, err := repoid.ParsePath(repo)
	if err != nil {
		return err
	}
	if !git.IsFullCommitSHA(commit) || account <= 0 || from.IsZero() || until.Before(from) {
		return errors.New("confirm branch update: incomplete expectation")
	}
	out, err := c.run(ctx, "api", "graphql", "-f", "query="+branchUpdateQuery,
		"-f", "owner="+owner, "-f", "name="+name, "-f", "commit="+commit)
	if err != nil {
		return fmt.Errorf("confirm branch update: %w", classifyAPIError(err))
	}
	var resp struct {
		Errors []json.RawMessage `json:"errors"`
		Data   struct {
			Repository struct {
				Object struct {
					OID           string    `json:"oid"`
					CommittedDate time.Time `json:"committedDate"`
					Author        *struct {
						User *struct {
							ID int64 `json:"databaseId"`
						} `json:"user"`
					} `json:"author"`
					Signature *struct {
						State             string `json:"state"`
						WasSignedByGitHub bool   `json:"wasSignedByGitHub"`
					} `json:"signature"`
				} `json:"object"`
			} `json:"repository"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		return fmt.Errorf("decode branch update commit: %w", err)
	}
	got := resp.Data.Repository.Object
	if len(resp.Errors) > 0 || !strings.EqualFold(got.OID, commit) || got.CommittedDate.IsZero() || got.Author == nil {
		return fmt.Errorf("confirm branch update: %w", ErrIncomplete)
	}
	if got.Author.User == nil || got.Author.User.ID != account {
		return fmt.Errorf("%w: another account created %s", ErrUpdateNotRequested, commit)
	}
	if got.CommittedDate.Before(from.Add(-PRWriteTimeTolerance)) || got.CommittedDate.After(until.Add(PRWriteTimeTolerance)) {
		return fmt.Errorf("%w: %s was created at %s, outside the request", ErrUpdateNotRequested, commit, got.CommittedDate.Format(time.RFC3339))
	}
	if got.Signature != nil && slices.Contains(signatureCheckUnavailable, got.Signature.State) {
		return fmt.Errorf("confirm branch update: signature check of %s is unavailable: %w", commit, ErrIncomplete)
	}
	if got.Signature == nil || got.Signature.State != "VALID" || !got.Signature.WasSignedByGitHub {
		return fmt.Errorf("%w: %s has no valid GitHub signature", ErrUpdateNotRequested, commit)
	}
	return nil
}
