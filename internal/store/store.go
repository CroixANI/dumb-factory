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

	"dumb-factory/internal/atomicfile"
	"dumb-factory/internal/repoid"
)

const (
	AppDirName      = "dumb-factory"
	RunsDirName     = "runs"
	SummaryFileName = "run.json"
	EventsFileName  = "events.jsonl"

	DirPerm  os.FileMode = 0o700
	FilePerm os.FileMode = atomicfile.Mode

	runIDTimeLayout = "20060102T150405Z"
	runIDRandBytes  = 4
	maxRunIDTries   = 16
)

var ErrInvalidRunID = errors.New("invalid run id")

type Store struct {
	dir      string
	runsDir  string
	randRead func([]byte) (int, error)
}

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

func ensurePrivateDirs(stateRoot, repoDir, leaf string) error {
	if err := os.MkdirAll(leaf, DirPerm); err != nil {
		return fmt.Errorf("create telemetry directory %s: %w", leaf, err)
	}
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

func (s *Store) Dir() string { return s.dir }

func (s *Store) RunDir(runID string) (string, error) {
	if err := ValidateRunID(runID); err != nil {
		return "", err
	}
	return filepath.Join(s.runsDir, runID), nil
}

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

func (s *Store) NewRunID(t time.Time) (string, error) {
	buf := make([]byte, runIDRandBytes)
	if _, err := s.randRead(buf); err != nil {
		return "", fmt.Errorf("generate run id: %w", err)
	}
	return t.UTC().Format(runIDTimeLayout) + "-" + hex.EncodeToString(buf), nil
}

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

func (*Store) normalized(r RunSummary) RunSummary {
	r.Phases = cloneRunPhases(r.Phases)
	r.StartedAt = r.StartedAt.UTC()
	r.UpdatedAt = r.UpdatedAt.UTC()
	r.FinishedAt = utcPtr(r.FinishedAt)
	r.Delivery = cloneDelivery(r.Delivery)
	r.PRClosure = cloneDelivery(r.PRClosure)
	if r.Steps != nil {
		steps := make([]Step, len(r.Steps))
		for i, st := range r.Steps {
			st.StartedAt = utcPtr(st.StartedAt)
			st.FinishedAt = utcPtr(st.FinishedAt)
			st.CommandTime = clonePtr(st.CommandTime)
			steps[i] = st
		}
		r.Steps = steps
	}
	if r.ActiveStep != nil {
		active := *r.ActiveStep
		active.StartedAt = utcPtr(active.StartedAt)
		active.FinishedAt = utcPtr(active.FinishedAt)
		active.CommandTime = clonePtr(active.CommandTime)
		r.ActiveStep = &active
	}
	if r.DeliveryMilestones != nil {
		milestones := make([]DeliveryMilestone, len(r.DeliveryMilestones))
		for i, m := range r.DeliveryMilestones {
			m.Time = m.Time.UTC()
			milestones[i] = m
		}
		r.DeliveryMilestones = milestones
	}
	if r.StageTransitions != nil {
		transitions := make([]StageTransition, len(r.StageTransitions))
		for i, t := range r.StageTransitions {
			t.Time = t.Time.UTC()
			transitions[i] = t
		}
		r.StageTransitions = transitions
	}
	if r.CIObservations != nil {
		observations := make([]CIObservation, len(r.CIObservations))
		for i, o := range r.CIObservations {
			o.Time = o.Time.UTC()
			observations[i] = o
		}
		r.CIObservations = observations
	}
	r.ReviewRounds = cloneReviewRounds(r.ReviewRounds)
	return r
}

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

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

func WriteFileAtomic(path string, data []byte) error {
	return atomicfile.Write(path, data, os.Rename)
}

func normalizeComponent(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

func normalizedRepository(owner, repo string) string {
	return normalizeComponent(owner) + "/" + normalizeComponent(repo)
}

func normalizeOwner(owner string) (string, error) {
	o := normalizeComponent(owner)
	if !repoid.ValidOwner(o) {
		return "", fmt.Errorf("invalid repository owner %q", owner)
	}
	return o, nil
}

func normalizeRepo(repo string) (string, error) {
	r := normalizeComponent(repo)
	if !repoid.ValidName(r) {
		return "", fmt.Errorf("invalid repository name %q", repo)
	}
	return r, nil
}
