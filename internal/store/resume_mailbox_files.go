package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"
)

const maxResumeJSON = 1024

var errInvalidResumeJSON = errors.New("invalid resume mailbox JSON")

// Paths below the configured state root must stay real, private directories.
// The root's ancestors are chosen by the local user (macOS, for example,
// may supply a temporary root whose ancestor is a system symlink).
type resumeDir struct {
	path  string
	chain []os.FileInfo // root, app, owner, repo, mailbox
}

func openResumeDir(repo string, create bool) (resumeDir, error) {
	if !filepath.IsAbs(repo) || !filepath.IsLocal(filepath.Base(repo)) ||
		!filepath.IsLocal(filepath.Base(filepath.Dir(repo))) {
		return resumeDir{}, errUnsafeResumePath
	}
	dir := resumeDir{path: filepath.Join(repo, resumeMailboxDir)}
	paths := dir.paths()
	for i, path := range paths {
		if i == len(paths)-1 && create {
			if err := os.Mkdir(path, DirPerm); err != nil && !errors.Is(err, os.ErrExist) {
				return resumeDir{}, err
			}
		}
		info, err := resumeDirInfo(path, i == 0)
		if err != nil {
			return resumeDir{}, err
		}
		dir.chain = append(dir.chain, info)
	}
	return dir, nil
}

func (d resumeDir) paths() [5]string {
	repo := filepath.Dir(d.path)
	owner := filepath.Dir(repo)
	app := filepath.Dir(owner)
	return [5]string{filepath.Dir(app), app, owner, repo, d.path}
}

func resumeDirInfo(path string, root bool) (os.FileInfo, error) {
	info, err := statResumeDirectory(path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || (!root && !resumePrivateMode(info, DirPerm)) {
		return nil, errUnsafeResumePath
	}
	return info, nil
}

func (d resumeDir) check() error {
	for i, path := range d.paths() {
		info, err := resumeDirInfo(path, i == 0)
		if errors.Is(err, os.ErrNotExist) {
			return errUnsafeResumePath
		}
		if err != nil {
			return err
		}
		if !os.SameFile(d.chain[i], info) {
			return errUnsafeResumePath
		}
	}
	return nil
}

func (d resumeDir) open() (*os.File, error) {
	if err := d.check(); err != nil {
		return nil, err
	}
	f, err := os.Open(d.path)
	if err != nil {
		return nil, err
	}
	if info, err := f.Stat(); err != nil || !os.SameFile(d.chain[len(d.chain)-1], info) {
		_ = f.Close()
		return nil, errUnsafeResumePath
	}
	return f, nil
}

func resumePrivateMode(info os.FileInfo, perm os.FileMode) bool {
	// Windows uses the inherited ACL of the user's LocalAppData directory.
	return runtime.GOOS == "windows" || info.Mode().Perm() == perm
}

func privateResumeEntry(path string, forJSON bool) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || !resumePrivateMode(info, FilePerm) {
		return nil, errUnsafeResumePath
	}
	if forJSON && info.Size() > maxResumeJSON {
		return nil, errInvalidResumeJSON
	}
	return info, nil
}

func (d resumeDir) read(name string, value any, fields string) error {
	if err := d.check(); err != nil {
		return err
	}
	path := filepath.Join(d.path, name)
	info, err := privateResumeEntry(path, true)
	if err != nil {
		return err
	}
	f, err := openResumeFile(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil {
		return err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return errUnsafeResumePath
	}
	if err := d.check(); err != nil {
		return err
	}
	data, err := io.ReadAll(io.LimitReader(f, maxResumeJSON+1))
	if err != nil {
		return err
	}
	if len(data) > maxResumeJSON || !utf8.Valid(data) {
		return errInvalidResumeJSON
	}
	return decodeResumeJSON(data, value, fields)
}

// Each protocol message is one flat JSON object, with exact, unique keys.
// encoding/json's struct decoder alone accepts duplicate and case-folded keys.
func decodeResumeJSON(data []byte, value any, fields string) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return errInvalidResumeJSON
	}
	names := strings.Fields(fields)
	seen := make(map[string]bool, len(names))
	for dec.More() {
		token, err := dec.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[key] || !slices.Contains(names, key) {
			return errInvalidResumeJSON
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil || string(raw) == "null" {
			return errInvalidResumeJSON
		}
		seen[key] = true
	}
	if token, err := dec.Token(); err != nil || token != json.Delim('}') || len(seen) != len(names) {
		return errInvalidResumeJSON
	}
	if err := json.Unmarshal(data, value); err != nil {
		return errInvalidResumeJSON
	}
	return nil
}

func (d resumeDir) write(ctx context.Context, name string, value any, replace bool) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if len(data) > maxResumeJSON {
		return errInvalidResumeJSON
	}
	if err := d.check(); err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(d.path, name), data, func(temp, target string) error {
		if err := d.check(); err != nil {
			return err
		}
		_, err := privateResumeEntry(target, false)
		switch {
		case errors.Is(err, os.ErrNotExist), err == nil && replace:
			if err := ctx.Err(); err != nil {
				return err
			}
			return os.Rename(temp, target)
		case err == nil:
			return os.ErrExist
		default:
			return err
		}
	})
}

func (d resumeDir) remove(name string) error {
	if err := d.check(); err != nil {
		return err
	}
	path := filepath.Join(d.path, name)
	if _, err := privateResumeEntry(path, false); err != nil {
		return err
	}
	return os.Remove(path)
}
