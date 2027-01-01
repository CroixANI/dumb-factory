package git

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"dumb-factory/internal/hostcmd"
)

var ErrFactoryFolder = errors.New("folder is inside a factory runtime directory")

type WorkFolder struct {
	Path   string
	Exists bool
	Repo   string
}

func FactoryRuntimeRoots() []string {
	roots := []string{filepath.Join(os.TempDir(), appDirName)}
	if cache, err := os.UserCacheDir(); err == nil && cache != "" {
		roots = append(roots, filepath.Join(cache, appDirName))
	}
	return roots
}

func ResolveWorkFolder(ctx context.Context, folder string) (WorkFolder, error) {
	return resolveWorkFolder(ctx, folder, FactoryRuntimeRoots(), hostcmd.Git)
}

func resolveWorkFolder(ctx context.Context, folder string, factoryRoots []string, run Runner) (WorkFolder, error) {
	if strings.TrimSpace(folder) == "" {
		return WorkFolder{}, errors.New("working folder is empty")
	}
	literal, err := filepath.Abs(folder)
	if err != nil {
		return WorkFolder{}, fmt.Errorf("resolve working folder: %w", err)
	}
	resolved, err := resolveExistingPrefix(literal)
	if err != nil {
		return WorkFolder{}, err
	}
	for _, root := range factoryRoots {
		if insideFactoryRoot(root, literal, resolved) {
			return WorkFolder{}, ErrFactoryFolder
		}
	}
	info, err := os.Stat(resolved)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return WorkFolder{Path: resolved}, nil
	case err != nil:
		return WorkFolder{}, fmt.Errorf("inspect working folder: %w", err)
	case !info.IsDir():
		return WorkFolder{}, errors.New("working folder is not a directory")
	}
	repo, err := localGitHubRepository(ctx, resolved, run)
	if err != nil {
		return WorkFolder{}, err
	}
	return WorkFolder{Path: resolved, Exists: true, Repo: repo}, nil
}

func resolveExistingPrefix(path string) (string, error) {
	missing := ""
	for {
		resolved, err := filepath.EvalSymlinks(path)
		if err == nil {
			return filepath.Join(resolved, missing), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("resolve links in working folder: %w", err)
		}
		parent := filepath.Dir(path)
		if parent == path {
			return filepath.Join(path, missing), nil
		}
		missing = filepath.Join(filepath.Base(path), missing)
		path = parent
	}
}

func insideFactoryRoot(root string, paths ...string) bool {
	if root == "" {
		return false
	}
	roots := []string{filepath.Clean(root)}
	if resolved, err := resolveExistingPrefix(roots[0]); err == nil && resolved != roots[0] {
		roots = append(roots, resolved)
	}
	for _, candidate := range roots {
		for _, path := range paths {
			if within(candidate, path) {
				return true
			}
		}
	}
	return false
}

func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func localGitHubRepository(ctx context.Context, dir string, run Runner) (string, error) {
	raw, err := run(ctx, dir, "remote", "get-url", "--all", "origin")
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && !errors.Is(err, hostcmd.ErrTimeout) && ctx.Err() == nil {
			return "", nil
		}
		return "", repositoryReadError("read origin URLs", err)
	}
	repo := ""
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		got, err := ParseGitHubRemote(line)
		if err != nil || (repo != "" && !strings.EqualFold(got, repo)) {
			return "", nil
		}
		repo = got
	}
	return repo, nil
}
