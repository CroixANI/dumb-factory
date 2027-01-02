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
	"time"
	"unicode/utf8"

	"dumb-factory/internal/atomicfile"
)

const maxResumeJSON = 1024

var errInvalidResumeJSON = errors.New("invalid resume mailbox JSON")

type resumeDir struct {
	path  string
	limit int64
	chain []os.FileInfo
}

func openResumeDir(repo string, create bool) (resumeDir, error) {
	return openMailboxDir(repo, resumeMailboxDir, maxResumeJSON, create)
}

func openMailboxDir(repo, name string, limit int64, create bool) (resumeDir, error) {
	if !filepath.IsAbs(repo) || !filepath.IsLocal(filepath.Base(repo)) ||
		!filepath.IsLocal(filepath.Base(filepath.Dir(repo))) {
		return resumeDir{}, errUnsafeResumePath
	}
	dir := resumeDir{path: filepath.Join(repo, name), limit: limit}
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
	return runtime.GOOS == "windows" || info.Mode().Perm() == perm
}

func privateResumeEntry(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || !resumePrivateMode(info, FilePerm) {
		return nil, errUnsafeResumePath
	}
	return info, nil
}

func (d resumeDir) read(name string, value any, fields string, optional ...string) error {
	if err := d.check(); err != nil {
		return err
	}
	path := filepath.Join(d.path, name)
	info, err := privateResumeEntry(path)
	if err != nil {
		return err
	}
	if info.Size() > d.limit {
		return errInvalidResumeJSON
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
	data, err := io.ReadAll(io.LimitReader(f, d.limit+1))
	if err != nil {
		return err
	}
	if int64(len(data)) > d.limit || !utf8.Valid(data) {
		return errInvalidResumeJSON
	}
	return decodeResumeJSON(data, value, fields, optional...)
}

func decodeResumeJSON(data []byte, value any, fields string, optional ...string) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return errInvalidResumeJSON
	}
	names := strings.Fields(fields)
	seen := make(map[string]bool, len(names)+len(optional))
	for dec.More() {
		token, err := dec.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[key] || !slices.Contains(names, key) && !slices.Contains(optional, key) {
			return errInvalidResumeJSON
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil || string(raw) == "null" {
			return errInvalidResumeJSON
		}
		seen[key] = true
	}
	if token, err := dec.Token(); err != nil || token != json.Delim('}') {
		return errInvalidResumeJSON
	}
	if slices.ContainsFunc(names, func(name string) bool { return !seen[name] }) {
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
	if int64(len(data)) > d.limit {
		return errInvalidResumeJSON
	}
	if err := d.check(); err != nil {
		return err
	}
	return atomicfile.Write(filepath.Join(d.path, name), data, func(temp, target string) error {
		if err := d.check(); err != nil {
			return err
		}
		_, err := privateResumeEntry(target)
		publish := os.Rename
		switch {
		case err == nil && replace:
			publish = replaceSharedFile
		case err == nil:
			return os.ErrExist
		case !errors.Is(err, os.ErrNotExist):
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return publish(temp, target)
	})
}

func (d resumeDir) remove(name string) error {
	if err := d.check(); err != nil {
		return err
	}
	path := filepath.Join(d.path, name)
	if _, err := privateResumeEntry(path); err != nil {
		return err
	}
	return os.Remove(path)
}

func (d resumeDir) pendingRequest(entry os.DirEntry, now time.Time) (id string, deadline time.Time, ok bool) {
	name := entry.Name()
	kind, id, deadline, ok := resumeFileName(name)
	if !ok {
		if isResumeArtifact(name) {
			if info, err := entry.Info(); err == nil && now.Sub(info.ModTime()) >= ResumeRequestTimeout+resumeGrace {
				_ = d.remove(name)
			}
		}
		return "", time.Time{}, false
	}
	if !now.Before(deadline.Add(resumeGrace)) || kind == "request" && deadline.After(now.Add(ResumeRequestTimeout)) {
		_ = d.remove(name)
		return "", time.Time{}, false
	}
	return id, deadline, kind == "request" && liveResumeDeadline(now, deadline)
}
