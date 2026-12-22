package github

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"dumb-factory/internal/repoid"
)

const EscalationLabelColor = "d93f0b"

type PRLabel struct {
	Name        string
	Color       string
	Description string
}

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

func (c *Client) PostPRCommentOnce(ctx context.Context, repo, prURL, body string) error {
	if _, err := c.run(ctx, "pr", "comment", prURL, "--repo", repo, "--body", body); err != nil {
		return fmt.Errorf("gh pr comment %s: %w", prURL, err)
	}
	return nil
}

func (c *Client) ReadyPR(ctx context.Context, repo, prURL string) error {
	if _, err := c.run(ctx, "pr", "ready", prURL, "--repo", repo); err != nil {
		return fmt.Errorf("gh pr ready %s: %w", prURL, err)
	}
	return nil
}

func (c *Client) RemovePRLabelOnce(ctx context.Context, repo string, number int, label string) error {
	if _, _, err := repoid.ParsePath(repo); err != nil {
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

func (c *Client) AddPRLabelIf(ctx context.Context, repo, prURL, label string, guard func(context.Context) error) error {
	return c.AddPRLabel(ctx, repo, prURL, PRLabel{Name: label, Color: EscalationLabelColor}, slog.Default(), guard)
}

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
