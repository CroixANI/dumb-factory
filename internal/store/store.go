// Package store persists dumb-factory run telemetry under
// <stateRoot>/dumb-factory/<owner>/<repo>/ using only the standard library:
// a versioned runs/<run-id>/run.json summary replaced atomically and an
// append-only runs/<run-id>/events.jsonl per run. Raw harness transcripts
// are kept in separate logs; summaries only reference their paths.
//
// The store is not safe for concurrent writers. The factory owns it through a
// single telemetry Writer goroutine.
package store

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// AppDirName is the directory created under the user state root.
	AppDirName = "dumb-factory"
	// RunsDirName holds one subdirectory per run attempt.
	RunsDirName = "runs"
	// SummaryFileName is the versioned run summary inside a run directory.
	SummaryFileName = "run.json"
	// EventsFileName is the JSONL event log inside a run directory.
	EventsFileName = "events.jsonl"

	// DirPerm is the owner-only permission for telemetry directories.
	DirPerm os.FileMode = 0o700
	// FilePerm is the owner-only permission for telemetry files.
	FilePerm os.FileMode = 0o600

	runIDTimeLayout = "20060102T150405Z"
	runIDRandBytes  = 4
	maxRunIDTries   = 16
)

// ErrInvalidRunID reports a run ID that is not a safe single path component.
var ErrInvalidRunID = errors.New("invalid run id")

// Store reads and writes the telemetry of one repository.
type Store struct {
	dir     string
	runsDir string
	// randRead is crypto/rand.Read, replaceable in tests.
	randRead func([]byte) (int, error)
}

// RepoDir returns <stateRoot>/dumb-factory/<owner>/<repo> with lowercase,
// validated owner and repository components. Keeping them as separate
// components keeps a-b/c and a/b-c distinct.
func RepoDir(stateRoot, owner, repo string) (string, error) {
	if strings.TrimSpace(stateRoot) == "" {
		return "", errors.New("state directory is empty")
	}
	o, err := normalizeOwner(owner)
	if err != nil {
		return "", err
	}
	r, err := normalizeRepo(repo)
	if err != nil {
		return "", err
	}
	return filepath.Join(stateRoot, AppDirName, o, r), nil
}

// Open creates (if needed) the private telemetry directories for owner/repo
// under stateRoot and returns a store for them.
func Open(stateRoot, owner, repo string) (*Store, error) {
	dir, err := RepoDir(stateRoot, owner, repo)
	if err != nil {
		return nil, err
	}
	runs := filepath.Join(dir, RunsDirName)
	if err := ensurePrivateDirs(stateRoot, dir, runs); err != nil {
		return nil, err
	}
	return &Store{dir: dir, runsDir: runs, randRead: rand.Read}, nil
}

// ensurePrivateDirs creates leaf (a directory under repoDir, or repoDir
// itself) and enforces owner-only permissions on every directory the factory
// owns between stateRoot and leaf.
func ensurePrivateDirs(stateRoot, repoDir, leaf string) error {
	if err := os.MkdirAll(leaf, DirPerm); err != nil {
		return fmt.Errorf("create telemetry directory %s: %w", leaf, err)
	}
	// MkdirAll honors umask and leaves existing directories untouched;
	// enforce owner-only permissions on every directory the factory owns.
	dirs := []string{filepath.Join(stateRoot, AppDirName), filepath.Dir(repoDir), repoDir}
	if leaf != repoDir {
		dirs = append(dirs, leaf)
	}
	for _, d := range dirs {
		if err := os.Chmod(d, DirPerm); err != nil {
			return fmt.Errorf("set permissions on %s: %w", d, err)
		}
	}
	return nil
}

// Dir returns the repository telemetry directory.
func (s *Store) Dir() string { return s.dir }

// RunDir returns the directory of a run, validating the run ID.
func (s *Store) RunDir(runID string) (string, error) {
	if err := ValidateRunID(runID); err != nil {
		return "", err
	}
	return filepath.Join(s.runsDir, runID), nil
}

// StartRun allocates a unique run ID, creates its private directory and
// writes the initial summary. Every call yields a new run, including repeated
// work on the same issue or in a reused slot. Zero StartedAt defaults to now;
// an empty status defaults to running. The stored summary is returned.
func (s *Store) StartRun(r RunSummary, now time.Time) (RunSummary, error) {
	if r.StartedAt.IsZero() {
		r.StartedAt = now
	}
	id, err := s.createRunDir(r.StartedAt)
	if err != nil {
		return RunSummary{}, err
	}
	r.RunID = id
	r.SchemaVersion = SchemaVersion
	if r.Status == "" {
		r.Status = StatusRunning
	}
	if r.UpdatedAt.IsZero() {
		r.UpdatedAt = now
	}
	if err := s.WriteSummary(r); err != nil {
		return RunSummary{}, err
	}
	return s.normalized(r), nil
}

// createRunDir reserves runs/<id> with an exclusive mkdir so two attempts
// started in the same second can never share a directory.
func (s *Store) createRunDir(t time.Time) (string, error) {
	for i := 0; i < maxRunIDTries; i++ {
		id, err := s.NewRunID(t)
		if err != nil {
			return "", err
		}
		err = s.CreateRunDir(id)
		if err == nil {
			return id, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", err
		}
	}
	return "", errors.New("generate run id: too many collisions")
}

// NewRunID returns a candidate run ID for a run started at t without touching
// the file system. CreateRunDir reserves it exclusively.
func (s *Store) NewRunID(t time.Time) (string, error) {
	buf := make([]byte, runIDRandBytes)
	if _, err := s.randRead(buf); err != nil {
		return "", fmt.Errorf("generate run id: %w", err)
	}
	return t.UTC().Format(runIDTimeLayout) + "-" + hex.EncodeToString(buf), nil
}

// CreateRunDir creates the private directory of run id with an exclusive
// mkdir. An existing directory yields an error matching fs.ErrExist.
func (s *Store) CreateRunDir(id string) error {
	dir, err := s.RunDir(id)
	if err != nil {
		return err
	}
	if err := os.Mkdir(dir, DirPerm); err != nil {
		return fmt.Errorf("create run directory %s: %w", id, err)
	}
	if err := os.Chmod(dir, DirPerm); err != nil {
		return fmt.Errorf("set permissions on run %s: %w", id, err)
	}
	return nil
}

// RunIDs lists the names of all valid run directories, including runs whose
// summaries are unreadable, so new IDs never reuse them.
func (s *Store) RunIDs() ([]string, error) {
	entries, err := os.ReadDir(s.runsDir)
	if err != nil {
		return nil, fmt.Errorf("list runs: %w", err)
	}
	ids := make([]string, 0, len(entries))
	for _, ent := range entries {
		if ent.IsDir() && ValidateRunID(ent.Name()) == nil {
			ids = append(ids, ent.Name())
		}
	}
	return ids, nil
}

// WriteSummary atomically replaces runs/<run-id>/run.json. The run directory
// must already exist (see StartRun). Readers always see either the previous
// or the new complete summary.
func (s *Store) WriteSummary(r RunSummary) error {
	dir, err := s.RunDir(r.RunID)
	if err != nil {
		return err
	}
	if _, err := os.Stat(dir); err != nil {
		return fmt.Errorf("run %s: %w", r.RunID, err)
	}
	data, err := json.MarshalIndent(s.normalized(r), "", "  ")
	if err != nil {
		return fmt.Errorf("encode run %s: %w", r.RunID, err)
	}
	return WriteFileAtomic(filepath.Join(dir, SummaryFileName), append(data, '\n'))
}

// normalized returns r with UTC timestamps.
func (*Store) normalized(r RunSummary) RunSummary {
	r.StartedAt = r.StartedAt.UTC()
	r.UpdatedAt = r.UpdatedAt.UTC()
	r.FinishedAt = utcPtr(r.FinishedAt)
	if r.Steps != nil {
		steps := make([]Step, len(r.Steps))
		for i, st := range r.Steps {
			st.StartedAt = utcPtr(st.StartedAt)
			st.FinishedAt = utcPtr(st.FinishedAt)
			steps[i] = st
		}
		r.Steps = steps
	}
	return r
}

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

// ReadSummary reads and decodes runs/<run-id>/run.json. Summaries written by
// a newer, unsupported schema version are rejected. A summary without a
// run_id takes the ID of its directory; a different run_id is an error.
func (s *Store) ReadSummary(runID string) (RunSummary, error) {
	dir, err := s.RunDir(runID)
	if err != nil {
		return RunSummary{}, err
	}
	data, err := os.ReadFile(filepath.Join(dir, SummaryFileName))
	if err != nil {
		return RunSummary{}, fmt.Errorf("read run %s: %w", runID, err)
	}
	var r RunSummary
	if err := json.Unmarshal(data, &r); err != nil {
		return RunSummary{}, fmt.Errorf("decode run %s: %w", runID, err)
	}
	if r.SchemaVersion > SchemaVersion {
		return RunSummary{}, fmt.Errorf("run %s: unsupported schema version %d", runID, r.SchemaVersion)
	}
	switch r.RunID {
	case "":
		r.RunID = runID
	case runID:
	default:
		return RunSummary{}, fmt.Errorf("run %s: summary has run_id %q", runID, r.RunID)
	}
	return r, nil
}

// ValidateRunID reports whether id is a safe single path component of at most
// 128 ASCII letters, digits, '-' and '_', starting with a letter or digit.
func ValidateRunID(id string) error {
	if id == "" || len(id) > 128 {
		return fmt.Errorf("%w: %q", ErrInvalidRunID, id)
	}
	for i, c := range id {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case c >= 'A' && c <= 'Z':
		case (c == '-' || c == '_') && i > 0:
		default:
			return fmt.Errorf("%w: %q", ErrInvalidRunID, id)
		}
	}
	return nil
}

// WriteFileAtomic replaces path with data via a private temporary file in the
// same directory followed by a rename, so readers never observe a partial
// file. The result has FilePerm permissions where supported.
func WriteFileAtomic(path string, data []byte) error {
	return writeFileAtomic(path, data, os.Rename)
}

func writeFileAtomic(path string, data []byte, publish func(string, string) error) (err error) {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temporary file for %s: %w", path, err)
	}
	tmpName := tmp.Name()
	defer func() {
		if err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()
	if err = tmp.Chmod(FilePerm); err != nil {
		return fmt.Errorf("set permissions on %s: %w", tmpName, err)
	}
	if _, err = tmp.Write(data); err != nil {
		return fmt.Errorf("write %s: %w", tmpName, err)
	}
	if err = tmp.Sync(); err != nil {
		return fmt.Errorf("sync %s: %w", tmpName, err)
	}
	if err = tmp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", tmpName, err)
	}
	if err = publish(tmpName, path); err != nil {
		return fmt.Errorf("publish %s: %w", path, err)
	}
	return nil
}

// normalizeOwner lowercases and validates a GitHub owner login: 1-39 ASCII
// letters, digits, hyphens or underscores (managed user suffixes), not starting
// or ending with a hyphen.
func normalizeOwner(owner string) (string, error) {
	o := strings.ToLower(strings.TrimSpace(owner))
	if o == "" || len(o) > 39 || strings.HasPrefix(o, "-") || strings.HasSuffix(o, "-") {
		return "", fmt.Errorf("invalid repository owner %q", owner)
	}
	for _, c := range o {
		if !isNameChar(c, false) {
			return "", fmt.Errorf("invalid repository owner %q", owner)
		}
	}
	return o, nil
}

// normalizeRepo lowercases and validates a GitHub repository name: 1-100
// ASCII letters, digits, '.', '-' or '_', excluding "." and "..". Leading
// and trailing dots are rejected so the name is a portable path component.
func normalizeRepo(repo string) (string, error) {
	r := strings.ToLower(strings.TrimSpace(repo))
	if r == "" || len(r) > 100 || strings.HasPrefix(r, ".") || strings.HasSuffix(r, ".") {
		return "", fmt.Errorf("invalid repository name %q", repo)
	}
	for _, c := range r {
		if !isNameChar(c, true) {
			return "", fmt.Errorf("invalid repository name %q", repo)
		}
	}
	return r, nil
}

// isNameChar reports whether c may appear in a lowercase owner or repository
// path component.
func isNameChar(c rune, allowDot bool) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_':
		return true
	case c == '.':
		return allowDot
	default:
		return false
	}
}
