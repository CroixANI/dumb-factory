package main

import (
	"context"
	"fmt"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
)

func verifyCommandSource(ctx context.Context, repoRoot, cfgPath string, cfg *config.Config) error {
	if !cfg.Repository.DeclaresCommands() {
		return nil
	}
	linked, err := git.LinkedWorktrees(ctx, repoRoot)
	if err != nil {
		return fmt.Errorf("list linked worktrees of %s: %w", repoRoot, err)
	}
	return config.CheckCommandSource(cfgPath, linked)
}
