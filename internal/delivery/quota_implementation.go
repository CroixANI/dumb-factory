package delivery

import "context"

func implementationRetryPrompt(ctx context.Context, dir string, collect implementationSnapshot) (string, error) {
	retry, err := collectEditSnapshot(ctx, dir, collect, "implementation")
	if err != nil {
		return "", err
	}
	return retry.Render(), nil
}
