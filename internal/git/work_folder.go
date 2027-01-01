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

const maxWorkFolderLinks = 255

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
	resolved, err := resolveWorkFolderPath(folder)
	if err != nil {
		return WorkFolder{}, fmt.Errorf("resolve links in working folder: %w", err)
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

func resolveWorkFolderPath(path string) (string, error) {
	if !filepath.IsAbs(path) {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		path = wd + string(filepath.Separator) + path
	}
	var walk pathWalk
	if err := walk.follow(path); err != nil {
		return "", err
	}
	existing := walk.existing
	if normalized, err := filepath.EvalSymlinks(existing); err == nil {
		existing = normalized
	}
	return filepath.Join(append([]string{existing}, walk.missing...)...), nil
}

type pathWalk struct {
	existing string
	missing  []string
	links    int
}

func (w *pathWalk) follow(path string) error {
	if filepath.IsAbs(path) {
		volume := filepath.VolumeName(path)
		w.existing = volume + string(filepath.Separator)
		w.missing = nil
		path = path[len(volume):]
	}
	for _, name := range strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == filepath.Separator }) {
		if err := w.step(name); err != nil {
			return err
		}
	}
	return nil
}

func (w *pathWalk) step(name string) error {
	switch {
	case name == ".":
		return nil
	case name == ".." && len(w.missing) > 0:
		w.missing = w.missing[:len(w.missing)-1]
		return nil
	case name == "..":
		w.existing = filepath.Dir(w.existing)
		return nil
	case len(w.missing) > 0:
		w.missing = append(w.missing, name)
		return nil
	}
	next := filepath.Join(w.existing, name)
	info, err := os.Lstat(next)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		w.missing = []string{name}
		return nil
	case err != nil:
		return err
	case info.Mode()&fs.ModeSymlink == 0:
		w.existing = next
		return nil
	}
	w.links++
	if w.links > maxWorkFolderLinks {
		return errors.New("too many symbolic links")
	}
	target, err := os.Readlink(next)
	if err != nil {
		return err
	}
	return w.follow(target)
}

func insideFactoryRoot(root string, paths ...string) bool {
	if root == "" {
		return false
	}
	roots := []string{filepath.Clean(root)}
	if resolved, err := resolveWorkFolderPath(roots[0]); err == nil && resolved != roots[0] {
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
