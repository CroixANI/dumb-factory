package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/store"
)

const controlPollInterval = time.Second

type agentControl struct {
	interval  time.Duration
	live      *config.LiveAgents
	load      func(context.Context) (*config.Config, error)
	effective func(store.ControlCommand) bool
	logger    *slog.Logger
}

func (c *agentControl) pollInterval() time.Duration {
	if c.interval > 0 {
		return c.interval
	}
	return controlPollInterval
}

func effectiveControl(command store.ControlCommand) bool {
	return command.Role == string(config.AgentReviewer)
}

func startAgentControl(ctx context.Context, lock *store.RepoLock, control *agentControl) (stop func()) {
	mailbox, err := lock.StartControlMailbox(controlAgents(control.live.Snapshot()))
	if err != nil {
		control.logger.Warn("live agent commands are unavailable", "err", err)
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(control.pollInterval())
		defer ticker.Stop()
		control.serve(ctx, mailbox, ticker.C)
	}()
	return func() {
		cancel()
		<-done
	}
}

func (c *agentControl) serve(ctx context.Context, mailbox *store.ControlMailbox, ticks <-chan time.Time) {
	defer func() {
		if err := mailbox.Close(); err != nil {
			c.logger.Warn("could not withdraw the control mailbox", "err", err)
		}
	}()
	failing := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
			err := mailbox.Poll(ctx, c.handle)
			if err != nil && !failing && ctx.Err() == nil {
				c.logger.Warn("could not process the control mailbox", "err", err)
			}
			failing = err != nil
		}
	}
}

func (c *agentControl) handle(ctx context.Context, req store.ControlRequest) store.ControlResult {
	result := c.resolve(ctx, req)
	c.logger.Info("live agent request", "request_id", req.ID, "command", req.Name, "role", req.Role,
		"outcome", string(result.Outcome), "detail", result.Detail)
	return result
}

func (c *agentControl) resolve(ctx context.Context, req store.ControlRequest) store.ControlResult {
	command := req.ControlCommand
	effective := c.effective(command)
	target := c.live
	if !effective {
		target = c.live.Clone()
	}
	update, err := c.apply(ctx, target, req)
	switch {
	case err != nil:
		return store.ControlResult{Outcome: store.ControlRefused, Detail: err.Error()}
	case !effective:
		return store.ControlResult{Outcome: store.ControlRefused,
			Detail: "the request is valid, but this version of the factory cannot apply " + strings.TrimSpace(command.Name+" "+command.Role) + " yet; nothing changed"}
	case !update.Changed():
		return store.ControlResult{Outcome: store.ControlUnchanged}
	}
	agents := controlAgents(update.After)
	return store.ControlResult{Outcome: store.ControlApplied, Agents: &agents}
}

func (c *agentControl) apply(ctx context.Context, target *config.LiveAgents, req store.ControlRequest) (config.AgentUpdate, error) {
	command := req.ControlCommand
	stillPending := func() error { return controlRequestPending(ctx, req.Deadline) }
	role := config.AgentRole(command.Role)
	switch {
	case command.Name == store.ControlSwitch && command.Change != nil:
		return target.Switch(role, config.AgentChange(*command.Change), stillPending)
	case command.Name == store.ControlReset && command.Change == nil:
		return target.Reset(role, stillPending)
	case command.Name == store.ControlReload && command.Role == "" && command.Change == nil:
		cfg, err := c.load(ctx)
		if err == nil {
			err = ctx.Err()
		}
		if err != nil {
			return config.AgentUpdate{}, fmt.Errorf("reload: %w", err)
		}
		return target.Reload(cfg)
	}
	return config.AgentUpdate{}, fmt.Errorf("unsupported request %q", command.Name)
}

func controlRequestPending(ctx context.Context, deadline time.Time) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("the request ended before it could be applied; nothing changed: %w", err)
	}
	if !time.Now().Before(deadline) {
		return errors.New("the request expired before it could be applied; nothing changed")
	}
	return nil
}

func controlAgents(snap config.AgentSnapshot) store.ControlAgents {
	role := func(r config.RoleSnapshot) store.ControlRole {
		s := r.Settings
		return store.ControlRole{
			Enabled: r.Enabled, Provider: s.Provider, Binary: s.Binary, Transport: s.Transport,
			Model: s.Model, Effort: s.Effort, Temporary: r.Temporary,
		}
	}
	return store.ControlAgents{Coder: role(snap.Coder), Reviewer: role(snap.Reviewer)}
}

type startupFile struct {
	path      string
	repoRoot  string
	slotsFlag int
	slotsSet  bool
}

func absoluteStartupPath(path string) (string, error) {
	if runtime.GOOS == "windows" {
		return filepath.Abs(path)
	}
	if filepath.IsAbs(path) {
		return path, nil
	}
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return dir + string(filepath.Separator) + path, nil
}

func (f startupFile) load(ctx context.Context) (*config.Config, error) {
	info, err := os.Stat(f.path)
	if err != nil {
		return nil, fmt.Errorf("read the startup file: %w", err)
	}
	if !filepath.IsAbs(f.path) || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("the startup file %s is not a regular file at an absolute path", f.path)
	}
	linked, err := git.LinkedWorktrees(ctx, f.repoRoot)
	if err != nil {
		return nil, fmt.Errorf("list linked worktrees of %s: %w", f.repoRoot, err)
	}
	err = config.CheckCommandSource(f.path, linked)
	inside := errors.Is(err, config.ErrCommandSourceInLinkedWorktree)
	if err == nil {
		inside, err = git.InLinkedWorktree(ctx, f.path)
	}
	if inside {
		return nil, fmt.Errorf("the startup file %s is inside a linked worktree, where agents can write", f.path)
	}
	if err != nil {
		return nil, err
	}
	cfg, err := config.Load(f.path)
	if err != nil {
		return nil, err
	}
	if cfg == nil {
		return nil, fmt.Errorf("the startup file %s does not exist", f.path)
	}
	if _, err := resolveSlots(f.slotsFlag, f.slotsSet, cfg); err != nil {
		return nil, err
	}
	if _, err := cfg.PollDuration(); err != nil {
		return nil, err
	}
	return cfg, nil
}
