package delivery

import (
	"context"
	"fmt"

	"dumb-factory/internal/git"
	"dumb-factory/internal/prompts"
	"dumb-factory/internal/shutdown"
)

type implementationSnapshot func(context.Context, string) (git.ImplementationSnapshot, error)

func collectEditSnapshot(ctx context.Context, dir string, collect implementationSnapshot, role string) (prompts.ImplementationRetry, error) {
	wait, stop := shutdown.WaitContext(ctx)
	defer stop()
	snapshot, err := collect(wait, dir)
	if stopErr := shutdown.WaitErr(ctx); stopErr != nil {
		return prompts.ImplementationRetry{}, stopErr
	}
	if err != nil {
		return prompts.ImplementationRetry{}, fmt.Errorf("could not prepare %s retry: %w", role, err)
	}
	retry := prompts.ImplementationRetry{
		Branch: snapshot.Branch, StartSHA: snapshot.StartSHA, HeadSHA: snapshot.HeadSHA,
		Ahead: snapshot.Ahead, AheadOf: snapshot.AheadOf, Overflow: snapshot.Overflow, ProtectedOmitted: snapshot.ProtectedOmitted,
	}
	for _, path := range snapshot.Paths {
		retry.Paths = append(retry.Paths, prompts.ImplementationPath{Status: path.Status, Name: path.Name})
	}
	return retry, nil
}
