package release

import (
	"context"

	"dumb-factory/internal/shutdown"
)

func idleStopped(ctx context.Context) bool {
	return ctx.Err() != nil || shutdown.SchedulingStopped(ctx)
}
