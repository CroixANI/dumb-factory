package main

import (
	"context"
	"log/slog"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/store"
	"dumb-factory/internal/toolversion"
)

func readToolVersions(ctx context.Context, cfg *config.Config, timeout time.Duration) []store.ToolVersion {
	var binaries []string
	for _, worker := range cfg.Workers() {
		binaries = append(binaries, worker.Agent.Binary)
	}
	read := toolversion.Read(ctx, timeout, toolversion.Tools(binaries...))
	versions := make([]store.ToolVersion, 0, len(read))
	for _, v := range read {
		versions = append(versions, store.ToolVersion{Name: v.Name, Version: v.Version})
	}
	return versions
}

func toolVersionsAttr(versions []store.ToolVersion) slog.Attr {
	attrs := make([]any, 0, len(versions))
	for _, v := range versions {
		attrs = append(attrs, slog.String(v.Name, v.Version))
	}
	return slog.Group("versions", attrs...)
}
