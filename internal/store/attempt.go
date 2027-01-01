package store

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"dumb-factory/internal/runner"
)

const (
	attemptConfig    = "attempt.json"
	attemptStage     = "result.tmp"
	attemptResult    = "result.json"
	maxAttemptRecord = 8 << 20
)

var errUnsafeAttempt = errors.New("unsafe submission attempt path or ownership")

type AttemptScope struct {
	Edit       bool   `json:"edit,omitempty"`
	Repository string `json:"repository"`
	Issue      int    `json:"issue"`
	Run        string `json:"run"`
	Role       string `json:"role"`
	Round      int    `json:"round,omitempty"`
	Base       string `json:"base,omitempty"`
	Head       string `json:"head,omitempty"`
}

type attemptIdentity struct {
	Version int    `json:"version"`
	ID      string `json:"attempt"`
	AttemptScope
}

type Attempt struct {
	dir               string
	rootInfo, dirInfo os.FileInfo
	identity          []byte
	tool              runner.SubmissionTool
}

func (a *Attempt) Dir() string { return a.dir }

func (a *Attempt) ID() string { return strings.TrimPrefix(filepath.Base(a.dir), "attempt-") }

func (a *Attempt) Tool() runner.SubmissionTool { return a.tool }

func attemptBinding(scope AttemptScope, id string) ([]byte, runner.SubmissionTool, error) {
	tool, err := runner.SubmissionToolForRole(scope.Role)
	if err != nil {
		return nil, tool, err
	}
	if scope.Edit {
		if scope.Role != "coder" {
			return nil, tool, errors.New("edit submission requires a coder attempt")
		}
		tool = runner.EditSubmissionTool()
	}
	owner, repo, ok := strings.Cut(scope.Repository, "/")
	if !ok || owner != strings.TrimSpace(owner) || repo != strings.TrimSpace(repo) {
		return nil, tool, errors.New("invalid attempt repository")
	}
	if _, err := normalizeOwner(owner); err != nil {
		return nil, tool, err
	}
	if _, err := normalizeRepo(repo); err != nil {
		return nil, tool, err
	}
	if scope.Issue <= 0 || ValidateRunID(scope.Run) != nil {
		return nil, tool, errors.New("invalid attempt scope")
	}
	switch scope.Role {
	case "reviewer":
		if scope.Round < 1 || !validReviewSHA(scope.Base) || !validReviewSHA(scope.Head) {
			return nil, tool, errors.New("missing or invalid review revisions or round")
		}
	case "coder":
		if scope.Round != 0 || scope.Base != "" || scope.Head != "" {
			return nil, tool, errors.New("unexpected coder review scope")
		}
	}
	data, err := json.Marshal(attemptIdentity{1, id, scope})
	return data, tool, err
}

func attemptDirInfo(path string) (os.FileInfo, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, errUnsafeAttempt
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	if resolved != path {
		return nil, errUnsafeAttempt
	}
	info, err := statResumeDirectory(path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || !resumePrivateMode(info, DirPerm) || !attemptOwned(info) {
		return nil, errUnsafeAttempt
	}
	return info, nil
}

func NewAttempt(runtimeRoot string, scope AttemptScope) (*Attempt, error) {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	id := hex.EncodeToString(nonce[:])
	binding, tool, err := attemptBinding(scope, id)
	if err != nil {
		return nil, err
	}
	root, err := attemptDirInfo(runtimeRoot)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(runtimeRoot, "attempt-"+id)
	if err := os.Mkdir(dir, DirPerm); err != nil {
		return nil, err
	}
	info, err := attemptDirInfo(dir)
	if err != nil {
		return nil, err
	}
	a := &Attempt{dir, root, info, binding, tool}
	if err := a.writeExclusive(attemptConfig, binding); err != nil {
		return nil, errors.Join(err, a.Cleanup())
	}
	return a, nil
}

func NewCoderSessionDir(root string) (string, error) {
	if _, err := attemptDirInfo(root); err != nil {
		return "", err
	}
	return os.MkdirTemp(root, "coder-session-")
}

func OpenTurnEndpoint(dir string, scope AttemptScope) (runner.SubmissionEndpoint, error) {
	if !scope.Edit || scope.Role != "coder" || !strings.HasPrefix(filepath.Base(dir), "coder-session-") {
		return runner.SubmissionEndpoint{}, errors.New("missing coder edit scope")
	}
	if _, _, err := attemptBinding(scope, ""); err != nil {
		return runner.SubmissionEndpoint{}, err
	}
	root, err := attemptDirInfo(dir)
	if err != nil {
		return runner.SubmissionEndpoint{}, err
	}
	return runner.SubmissionEndpoint{SubmissionTool: runner.TurnSubmissionTool(), Submit: func(raw json.RawMessage) error {
		id, result, err := runner.TurnSubmission(raw)
		if err != nil {
			return err
		}
		if _, err := hex.DecodeString(id); err != nil {
			return err
		}
		current, err := attemptDirInfo(dir)
		if err != nil || !os.SameFile(root, current) {
			return errUnsafeAttempt
		}
		endpoint, err := OpenSubmissionEndpoint(filepath.Join(dir, "attempt-"+id), id, scope)
		if err != nil {
			return err
		}
		return endpoint.Submit(result)
	}}, nil
}

func OpenSubmissionEndpoint(dir, id string, scope AttemptScope) (runner.SubmissionEndpoint, error) {
	if filepath.Base(dir) != "attempt-"+id || len(id) != 32 || strings.ToLower(id) != id {
		return runner.SubmissionEndpoint{}, errUnsafeAttempt
	}
	if _, err := hex.DecodeString(id); err != nil {
		return runner.SubmissionEndpoint{}, errUnsafeAttempt
	}
	binding, tool, err := attemptBinding(scope, id)
	if err != nil {
		return runner.SubmissionEndpoint{}, err
	}
	root, err := attemptDirInfo(filepath.Dir(dir))
	if err != nil {
		return runner.SubmissionEndpoint{}, err
	}
	info, err := attemptDirInfo(dir)
	if err != nil {
		return runner.SubmissionEndpoint{}, err
	}
	a := &Attempt{dir, root, info, binding, tool}
	if err := a.checkBinding(); err != nil {
		return runner.SubmissionEndpoint{}, err
	}
	return runner.SubmissionEndpoint{SubmissionTool: tool, Submit: a.submit}, nil
}

func (a *Attempt) checkDir() error {
	for path, want := range map[string]os.FileInfo{filepath.Dir(a.dir): a.rootInfo, a.dir: a.dirInfo} {
		got, err := attemptDirInfo(path)
		if err != nil {
			return err
		}
		if !os.SameFile(want, got) {
			return errUnsafeAttempt
		}
	}
	return nil
}

func (a *Attempt) writeExclusive(name string, data []byte) error {
	if err := a.checkDir(); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(a.dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, FilePerm)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}

func (a *Attempt) read(name string, limit int64) ([]byte, error) {
	if err := a.checkDir(); err != nil {
		return nil, err
	}
	path := filepath.Join(a.dir, name)
	info, err := privateResumeEntry(path)
	if err != nil {
		return nil, err
	}
	if !attemptOwned(info) || info.Size() > limit {
		return nil, errUnsafeAttempt
	}
	f, err := openResumeFile(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(info, opened) || !opened.Mode().IsRegular() || !resumePrivateMode(opened, FilePerm) || !attemptOwned(opened) {
		return nil, errUnsafeAttempt
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit || !utf8.Valid(data) {
		return nil, errUnsafeAttempt
	}
	return data, a.checkDir()
}

func (a *Attempt) checkBinding() error {
	config, err := a.read(attemptConfig, int64(len(a.identity)))
	if err != nil {
		return err
	}
	if !bytes.Equal(config, a.identity) {
		return errors.New("attempt identity mismatch")
	}
	return nil
}

type attemptRecord struct {
	Identity json.RawMessage `json:"identity"`
	Result   json.RawMessage `json:"result"`
}

func (a *Attempt) submit(raw json.RawMessage) error {
	if err := a.checkBinding(); err != nil {
		return err
	}
	err := a.publishRaw(raw)
	if err != nil && a.tool == runner.EditSubmissionTool() {
		if checkErr := a.checkDir(); checkErr != nil {
			return errors.Join(err, checkErr)
		}
		return errors.Join(err, os.Remove(filepath.Join(a.dir, attemptConfig)))
	}
	return err
}

func (a *Attempt) publishRaw(raw json.RawMessage) error {
	if _, err := a.tool.Parse(a.tool.Name(), raw); err != nil {
		return err
	}
	data, err := json.Marshal(attemptRecord{a.identity, raw})
	if err != nil {
		return err
	}
	if len(data) > maxAttemptRecord {
		return errors.New("attempt record too large")
	}
	if err := a.writeExclusive(attemptStage, data); err != nil {
		return err
	}
	if err := a.checkBinding(); err != nil {
		return err
	}
	return os.Link(filepath.Join(a.dir, attemptStage), filepath.Join(a.dir, attemptResult))
}

func (a *Attempt) CheckPublished() (runner.Submission, error) {
	if err := a.checkBinding(); err != nil {
		return runner.Submission{}, err
	}
	data, err := a.read(attemptResult, maxAttemptRecord)
	if err != nil {
		return runner.Submission{}, err
	}
	var record attemptRecord
	if err := decodeResumeJSON(data, &record, "identity result"); err != nil {
		return runner.Submission{}, err
	}
	if !bytes.Equal(record.Identity, a.identity) {
		return runner.Submission{}, errors.New("unexpected result identity or version")
	}
	return a.tool.Parse(a.tool.Name(), record.Result)
}

func (a *Attempt) Consume() (runner.Submission, error) {
	if a.tool == runner.EditSubmissionTool() {
		if err := a.checkDir(); err != nil {
			return runner.Submission{}, err
		}
		sealed := *a
		sealed.dir += ".closed"
		if err := os.Rename(a.dir, sealed.dir); err != nil {
			return runner.Submission{}, errors.Join(err, a.Cleanup())
		}
		a = &sealed
	}
	result, err := a.CheckPublished()
	if err := errors.Join(err, a.Cleanup()); err != nil {
		return runner.Submission{}, err
	}
	return result, nil
}

func (a *Attempt) Revoke() error {
	if err := a.checkDir(); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(a.dir, attemptConfig)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (a *Attempt) Cleanup() error {
	for _, name := range []string{attemptConfig, attemptStage, attemptResult} {
		if err := a.checkDir(); err != nil {
			return err
		}
		path := filepath.Join(a.dir, name)
		info, err := privateResumeEntry(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !attemptOwned(info) {
			return errUnsafeAttempt
		}
		if err := os.Remove(path); err != nil {
			return err
		}
	}
	if err := a.checkDir(); err != nil {
		return err
	}
	return os.Remove(a.dir)
}
