package git

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
	var walk pathWalk
	if !filepath.IsAbs(path) {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		walk.existing = wd
	}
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

func absolutePathFrom(path, base string) (string, error) {
	volume := filepath.VolumeName(path)
	rest := path[len(volume):]
	switch {
	case filepath.IsAbs(path):
		return path, nil
	case rest != "" && os.IsPathSeparator(rest[0]):
		return filepath.VolumeName(base) + rest, nil
	case volume != "":
		current, err := filepath.Abs(volume + ".")
		if err != nil {
			return "", err
		}
		return current + string(filepath.Separator) + rest, nil
	}
	return base + string(filepath.Separator) + path, nil
}

func (w *pathWalk) follow(path string) error {
	absolute, err := absolutePathFrom(path, w.existing)
	if err != nil {
		return err
	}
	volume := filepath.VolumeName(absolute)
	w.existing = volume + string(filepath.Separator)
	w.missing = nil
	for _, name := range strings.FieldsFunc(absolute[len(volume):], func(r rune) bool { return r == '/' || r == filepath.Separator }) {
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
	root, path = filepath.Clean(root), filepath.Clean(path)
	if path == root || strings.HasPrefix(path, root+string(filepath.Separator)) {
		return true
	}

	rootBase, rootMissing := splitExistingAncestor(root)
	rootInfo, err := os.Stat(rootBase)
	if err != nil {
		return false
	}
	if len(rootMissing) > 0 {
		base, missing := splitExistingAncestor(path)
		info, err := os.Stat(base)
		return err == nil && os.SameFile(info, rootInfo) && missingPathPrefix(rootBase, missing, rootMissing)
	}
	for dir := path; ; {
		if info, err := os.Stat(dir); err == nil && os.SameFile(info, rootInfo) {
			return true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return false
		}
		dir = parent
	}
}

func splitExistingAncestor(path string) (string, []string) {
	var missing []string
	dir := filepath.Clean(path)
	for {
		if _, err := os.Stat(dir); err == nil {
			return dir, missing
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return dir, missing
		}
		missing = append([]string{filepath.Base(dir)}, missing...)
		dir = parent
	}
}

func missingPathPrefix(base string, names, prefix []string) bool {
	if len(names) < len(prefix) {
		return false
	}
	names = names[:len(prefix)]
	return slices.Equal(names, prefix) || (slices.EqualFunc(names, prefix, strings.EqualFold) && caseInsensitivePath(base))
}

func caseInsensitivePath(dir string) bool {
	for {
		parent := filepath.Dir(dir)
		if parent == dir {
			return false
		}
		name := filepath.Base(dir)
		other := strings.ToUpper(name)
		if other == name {
			other = strings.ToLower(name)
		}
		if other != name {
			info, err := os.Lstat(dir)
			if err != nil {
				return false
			}
			alias, err := os.Lstat(filepath.Join(parent, other))
			return err == nil && os.SameFile(info, alias)
		}
		dir = parent
	}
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
