package acp

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"dumb-factory/internal/git"
)

type sessionPolicy int

const (
	reviewPolicy sessionPolicy = iota
	coderPolicy
)

func (p sessionPolicy) role() string {
	if p == coderPolicy {
		return "coder"
	}
	return "reviewer"
}

func (p sessionPolicy) modeID() string {
	if p == coderPolicy {
		return "accept-edits"
	}
	return "plan"
}

func coderCheckout(path string) (string, os.FileInfo, error) {
	dir, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", nil, err
	}
	file, err := os.Open(dir)
	if err != nil {
		return "", nil, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return "", nil, err
	}
	if !info.IsDir() {
		return "", nil, errors.New("invalid ACP coder worktree")
	}
	return dir, info, nil
}

func (c *client) sameCheckout() bool {
	dir, info, err := coderCheckout(c.Dir)
	return err == nil && dir == c.Dir && os.SameFile(c.checkout, info)
}

func (c *client) coderPermitted(t toolCall) bool {
	if !c.editsActive || c.ctx.Err() != nil || !c.sameCheckout() {
		return false
	}
	if t.Kind == "other" {
		return c.gate != nil && t.Name == "" && t.Args == nil && len(t.Locations) == 0 && c.submissionPermitted(t, "submit_result")
	}
	var target string
	switch {
	case t.Name == "" && t.Args == nil:
		var input struct {
			Tool, Cwd, Path string
			Content         *string
		}
		if !exactInput(t.RawInput, &input) || input.Cwd != c.Dir {
			return false
		}
		read := t.Kind == "read" && input.Tool == "read_file" && input.Content == nil
		write := t.Kind == "edit" && input.Tool == "write_file"
		if !read && !write {
			return false
		}
		target = input.Path
	case t.Kind == "edit" && t.Name == "write_to_file" && bytes.Equal(t.Args, t.RawInput):
		var input struct {
			TargetFile, Description, ToolSummary string
			CodeContent                          *string
			Overwrite                            bool
		}
		if !exactInput(t.RawInput, &input) || input.CodeContent == nil {
			return false
		}
		target = input.TargetFile
	default:
		return false
	}
	path := c.checkoutRelative(target)
	if path == "" {
		return false
	}
	for _, location := range t.Locations {
		if c.checkoutRelative(location.Path) != path {
			return false
		}
	}
	return c.regularTarget(path, t.Kind == "edit")
}

var coderPath = regexp.MustCompile(`^[\pL\pN ._/-]+$`)

func (c *client) checkoutRelative(target string) string {
	if filepath.IsAbs(target) {
		prefix := strings.TrimSuffix(filepath.ToSlash(c.Dir), "/") + "/"
		rel, ok := strings.CutPrefix(filepath.ToSlash(target), prefix)
		if !ok {
			return ""
		}
		target = rel
	}
	if !fs.ValidPath(target) || target == "." || !filepath.IsLocal(target) || !coderPath.MatchString(target) {
		return ""
	}
	for _, part := range strings.Split(target, "/") {
		if strings.TrimSpace(part) != part || strings.HasSuffix(part, ".") || git.ProtectedEditComponent(part) {
			return ""
		}
	}
	return target
}

func (c *client) regularTarget(path string, allowNew bool) bool {
	current := c.Dir
	parts := strings.Split(path, "/")
	for i, part := range parts {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err != nil {
			return allowNew && errors.Is(err, os.ErrNotExist)
		}
		if i == len(parts)-1 {
			return info.Mode().IsRegular() && singleLink(current, info)
		}
		if info.Mode().Type() != os.ModeDir {
			return false
		}
	}
	return false
}
