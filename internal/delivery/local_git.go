package delivery

import (
	"context"
	"io"
	"os/exec"
	"time"

	"dumb-factory/internal/hostcmd"
)

func readLocalGit(ctx context.Context, dir string, stdout io.Writer, args ...string) error {
	return readLocalGitWithEnv(ctx, dir, stdout, nil, args...)
}

func readLocalGitWithEnv(ctx context.Context, dir string, stdout io.Writer, env []string, args ...string) error {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--no-replace-objects", "--literal-pathspecs", "--no-optional-locks", "-c", "core.fsmonitor=false"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=")
	cmd.Env = append(cmd.Env, env...)
	cmd.Stdout = stdout
	cmd.WaitDelay = 2 * time.Second
	return hostcmd.NewProcessTree(cmd).Run()
}
