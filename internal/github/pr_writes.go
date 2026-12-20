package github

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"
)

// EscalationLabelColor is the color used when creating labels through
// AddPRLabelIf (such as automation-stopped). Red is reserved for escalation;
// agent attribution labels use distinct colors.
const EscalationLabelColor = "d93f0b"

// PRLabel describes a label to attach to a pull request. Color and Description
// are used only when the label has to be created.
type PRLabel struct {
	Name        string
	Color       string
	Description string
}

// CommentPR posts body as a comment on the pull request prURL. The post is
// never retried. When gh reports an error while ctx is still active, one
// bounded read (confirmCommentPosted) decides whether the comment landed
// anyway; only unique, exact, unedited evidence by the authenticated viewer
// inside the attempt window turns the error into success. Anything else,
// including an unreadable result and cancellation, returns the original error.
func (c *Client) CommentPR(ctx context.Context, repo, prURL, body string) error {
	started := time.Now()
	err := c.PostPRCommentOnce(ctx, repo, prURL, body)
	if err == nil {
		return nil
	}
	if ctx.Err() == nil {
		if ok, _ := c.confirmCommentPosted(ctx, repo, prURL, body, started, time.Now()); ok && ctx.Err() == nil {
			return nil
		}
	}
	return err
}

// PostPRCommentOnce dispatches one comment. Callers that checkpoint the
// effect must confirm it from their own fresh evidence, regardless of the
// command result.
func (c *Client) PostPRCommentOnce(ctx context.Context, repo, prURL, body string) error {
	if _, err := c.run(ctx, "pr", "comment", prURL, "--repo", repo, "--body", body); err != nil {
		return fmt.Errorf("gh pr comment %s: %w", prURL, err)
	}
	return nil
}

// ReadyPR promotes the Draft pull request prURL to Ready for Review.
func (c *Client) ReadyPR(ctx context.Context, repo, prURL string) error {
	if _, err := c.run(ctx, "pr", "ready", prURL, "--repo", repo); err != nil {
		return fmt.Errorf("gh pr ready %s: %w", prURL, err)
	}
	return nil
}

// RemovePRLabelOnce removes one named label from the pull request. It uses
// the single-label endpoint so unrelated labels are never replaced. The
// caller must authorize the removal and independently confirm its outcome.
func (c *Client) RemovePRLabelOnce(ctx context.Context, repo string, number int, label string) error {
	if err := validateRepo(repo); err != nil {
		return err
	}
	if number <= 0 || strings.TrimSpace(label) == "" || label == "." || label == ".." {
		return fmt.Errorf("invalid pull request number or label for removal")
	}
	endpoint := fmt.Sprintf("repos/%s/issues/%d/labels/%s", repo, number, url.PathEscape(label))
	if _, err := c.run(ctx, "api", "--hostname", "github.com", "--method", "DELETE", endpoint); err != nil {
		return fmt.Errorf("remove label from %s#%d: %w", repo, number, err)
	}
	return nil
}

// AddPRLabelIf applies label to the pull request prURL with the escalation
// color. When the label does not exist in repo yet, it is created on a
// best-effort basis without --force, so existing or concurrently created
// labels keep their name, color and description. guard runs after label
// preparation, immediately before the label is attached, so that a PR state
// change during preparation stops the write. It runs even when preparation
// failed, because the label may exist anyway. A guard error is returned
// unchanged and nothing is attached. A nil guard attaches without a check.
// Only the guard or attachment failure is returned.
func (c *Client) AddPRLabelIf(ctx context.Context, repo, prURL, label string, guard func(context.Context) error) error {
	return c.AddPRLabel(ctx, repo, prURL, PRLabel{Name: label, Color: EscalationLabelColor}, slog.Default(), guard)
}

// AddPRLabel is AddPRLabelIf for an arbitrary label color and description.
// logger receives the best-effort label preparation failure; nil selects
// slog.Default().
func (c *Client) AddPRLabel(ctx context.Context, repo, prURL string, label PRLabel, logger *slog.Logger, guard func(context.Context) error) error {
	if logger == nil {
		logger = slog.Default()
	}
	if err := c.ensureLabel(ctx, repo, label); err != nil {
		logger.Debug("could not ensure label exists; attempting to attach anyway",
			"label", label.Name, "err", err)
	}
	if guard != nil {
		if err := guard(ctx); err != nil {
			return err
		}
	}
	if _, err := c.run(ctx, "pr", "edit", prURL, "--repo", repo, "--add-label", label.Name); err != nil {
		return fmt.Errorf("gh pr edit %s --add-label %s: %w", prURL, label.Name, err)
	}
	return nil
}

// ensureLabel creates label in repo only when it is absent. It never passes
// --force, so an existing label (including one created concurrently between
// the lookup and the create call) is left untouched. When the lookup fails,
// a non-forced create is still attempted because it cannot modify metadata.
func (c *Client) ensureLabel(ctx context.Context, repo string, label PRLabel) error {
	exists, lookupErr := c.labelExists(ctx, repo, label.Name)
	if lookupErr == nil && exists {
		return nil
	}
	args := []string{"label", "create", label.Name, "--repo", repo, "--color", label.Color}
	if label.Description != "" {
		args = append(args, "--description", label.Description)
	}
	if _, err := c.run(ctx, args...); err != nil {
		if lookupErr != nil {
			return fmt.Errorf("look up label %s: %w; gh label create: %w", label.Name, lookupErr, err)
		}
		return fmt.Errorf("gh label create %s: %w", label.Name, err)
	}
	return nil
}

// labelExists reports whether repo already has a label named label (GitHub
// label names are case-insensitive).
func (c *Client) labelExists(ctx context.Context, repo, label string) (bool, error) {
	out, err := c.run(ctx, "label", "list", "--repo", repo,
		"--search", label, "--json", "name", "--limit", "1000")
	if err != nil {
		return false, fmt.Errorf("gh label list: %w", err)
	}
	var labels []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal([]byte(out), &labels); err != nil {
		return false, fmt.Errorf("decode gh label list: %w", err)
	}
	for _, l := range labels {
		if strings.EqualFold(l.Name, label) {
			return true, nil
		}
	}
	return false, nil
}
