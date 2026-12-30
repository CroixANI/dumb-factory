package skills

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

//go:embed *.md
var bundled embed.FS

type Name string

const (
	ImplementIssue   Name = "implement-issue"
	ReviewPR         Name = "review-pr"
	FixReview        Name = "fix-review"
	ResolveConflict  Name = "resolve-conflict"
	ArchiveMilestone Name = "archive-milestone"
)

func Names() []Name {
	return []Name{ImplementIssue, ReviewPR, FixReview, ResolveConflict, ArchiveMilestone}
}

type Origin string

const (
	Explicit Origin = "explicit"
	Override Origin = "override"
	Legacy   Origin = "legacy"
	Embedded Origin = "embedded"
)

type Skill struct {
	Name    Name
	Origin  Origin
	Path    string
	Content string
}

var (
	ErrUnknown     = errors.New("unknown skill")
	ErrEscapesRoot = errors.New("path escapes the repository root")
	ErrNotRegular  = errors.New("not a regular file")
	ErrEmpty       = errors.New("file is empty")
	ErrNoRoot      = errors.New("repository root is empty")
)

func OverridePath(name Name) string { return ".dumb-factory/skills/" + string(name) + ".md" }

func LegacyPath(name Name) string { return ".agents/skills/" + string(name) + "/SKILL.md" }

func Resolve(logger *slog.Logger, root string, name Name, explicit string) (Skill, error) {
	skill, err := resolve(root, name, strings.TrimSpace(explicit))
	if err != nil {
		return Skill{}, err
	}
	if logger == nil {
		logger = slog.Default()
	}
	logger.Info("skill resolved", "skill", string(skill.Name), "source", string(skill.Origin), "path", skill.Path)
	return skill, nil
}

func resolve(root string, name Name, explicit string) (Skill, error) {
	embedded, err := bundled.ReadFile(string(name) + ".md")
	if err != nil {
		return Skill{}, fmt.Errorf("%w %q", ErrUnknown, name)
	}
	if root == "" {
		return Skill{}, fmt.Errorf("resolve skill %s: %w", name, ErrNoRoot)
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return Skill{}, fmt.Errorf("resolve skill %s: repository root: %w", name, err)
	}
	trusted, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return Skill{}, fmt.Errorf("resolve skill %s: repository root: %w", name, err)
	}
	if explicit != "" {
		content, _, err := readCandidate(trusted, explicit, false)
		if err != nil {
			return Skill{}, fmt.Errorf("resolve skill %s from configured path %s: %w", name, explicit, err)
		}
		return Skill{Name: name, Origin: Explicit, Path: explicit, Content: content}, nil
	}
	for _, candidate := range []struct {
		origin Origin
		path   string
	}{
		{Override, OverridePath(name)},
		{Legacy, LegacyPath(name)},
	} {
		content, found, err := readCandidate(trusted, candidate.path, true)
		if err != nil {
			return Skill{}, fmt.Errorf("resolve skill %s from %s: %w", name, candidate.path, err)
		}
		if found {
			return Skill{Name: name, Origin: candidate.origin, Path: candidate.path, Content: content}, nil
		}
	}
	return Skill{Name: name, Origin: Embedded, Content: string(embedded)}, nil
}

func readCandidate(root, path string, optional bool) (string, bool, error) {
	local := filepath.Clean(filepath.FromSlash(path))
	if !filepath.IsLocal(local) {
		return "", false, ErrEscapesRoot
	}
	full := filepath.Join(root, local)
	if optional {
		if _, err := os.Lstat(full); absent(err) {
			return "", false, nil
		}
	}
	target, err := filepath.EvalSymlinks(full)
	if err != nil {
		return "", true, err
	}
	inside, err := filepath.Rel(root, target)
	if err != nil || !filepath.IsLocal(inside) {
		return "", true, ErrEscapesRoot
	}
	info, err := os.Stat(target)
	if err != nil {
		return "", true, err
	}
	if !info.Mode().IsRegular() {
		return "", true, ErrNotRegular
	}
	data, err := os.ReadFile(target)
	if err != nil {
		return "", true, err
	}
	if strings.TrimSpace(string(data)) == "" {
		return "", true, ErrEmpty
	}
	return string(data), true, nil
}

func absent(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}
