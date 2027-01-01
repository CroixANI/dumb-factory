package delivery

import (
	"context"

	"dumb-factory/internal/git"
	"dumb-factory/internal/prompts"
	"dumb-factory/internal/runner"
)

func conflictCheckboxHint(ctx context.Context, merge conflictMerge) (string, error) {
	host, ok := merge.(*git.ConflictMerge)
	if !ok {
		return "", nil
	}
	plans, err := host.PlanTaskResolutions(ctx)
	if err != nil || len(plans) == 0 {
		return "", err
	}
	hints := make([]prompts.CheckboxResolution, len(plans))
	for i, plan := range plans {
		hints[i] = prompts.CheckboxResolution{Path: plan.Path, Lines: plan.Lines}
	}
	return prompts.ConflictCheckboxes(hints), nil
}

func runPreparedConflictCoder(ctx context.Context, coder runner.Coder, dir string, prepare func(context.Context) (string, error)) (*runner.CoderResult, error) {
	gated, ok := coder.(gatedCoder)
	if !ok {
		prompt, err := prepare(ctx)
		if err != nil {
			return nil, err
		}
		return coder.Run(ctx, prompt, dir)
	}
	var resp *runner.CoderResult
	provider := agentTurnFrom(ctx).provider(gated.provider)
	err := gated.gate.invoke(ctx, provider, gated.role, func(ctx context.Context) error {
		prompt, err := prepare(ctx)
		if err != nil {
			return err
		}
		resp, err = tracedCoderRun(ctx, gated.inner, gated.role, provider, prompt, dir)
		return err
	})
	return resp, err
}
