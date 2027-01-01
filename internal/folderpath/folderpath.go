package folderpath

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const maxLinks = 255

func Resolve(path string) (string, error) {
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
	if w.links > maxLinks {
		return errors.New("too many symbolic links")
	}
	target, err := os.Readlink(next)
	if err != nil {
		return err
	}
	return w.follow(target)
}
