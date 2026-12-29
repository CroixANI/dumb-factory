package release

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"dumb-factory/internal/atomicfile"
	"dumb-factory/internal/github"
	"dumb-factory/internal/repoid"
)

const featureArchiveRecordVersion = 1

var (
	ErrFeatureArchiveRecord    = errors.New("invalid feature archive record")
	errNoFeatureArchiveRecords = errors.New("feature archive requires a record store")
)

var (
	recordFingerprint = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	recordCommit      = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
)

type FeatureArchiveRecord struct {
	Version      int      `json:"version"`
	Repository   string   `json:"repository"`
	Feature      int      `json:"feature"`
	Fingerprint  string   `json:"fingerprint"`
	Branch       string   `json:"branch"`
	ExpectedHead string   `json:"expected_head"`
	SourceCommit string   `json:"source_commit"`
	Changes      []string `json:"changes"`
	PRURL        string   `json:"pr_url,omitempty"`
	PRNumber     int      `json:"pr_number,omitempty"`
}

func (r FeatureArchiveRecord) validate() error {
	var problem string
	_, _, repoErr := repoid.ParsePath(r.Repository)
	switch {
	case r.Version != featureArchiveRecordVersion:
		problem = "unsupported version " + strconv.Itoa(r.Version)
	case repoErr != nil:
		problem = repoErr.Error()
	case r.Feature <= 0:
		problem = "invalid feature number"
	case r.Branch != github.FeatureArchiveBranchName(r.Feature):
		problem = fmt.Sprintf("branch %q does not belong to feature #%d", r.Branch, r.Feature)
	case !recordFingerprint.MatchString(r.Fingerprint):
		problem = "invalid request fingerprint"
	case !recordCommit.MatchString(r.ExpectedHead):
		problem = "invalid expected head"
	case strings.TrimSpace(r.SourceCommit) == "":
		problem = "missing source commit"
	case len(r.Changes) == 0 || !slices.IsSorted(r.Changes) || len(slices.Compact(slices.Clone(r.Changes))) != len(r.Changes):
		problem = "changes must be a sorted non-empty set"
	case slices.ContainsFunc(r.Changes, func(change string) bool { return strings.TrimSpace(change) == "" }):
		problem = "changes must not contain an empty name"
	case (r.PRURL == "") != (r.PRNumber == 0) || r.PRNumber < 0:
		problem = "incomplete pull request binding"
	default:
		return nil
	}
	return fmt.Errorf("%w: %s", ErrFeatureArchiveRecord, problem)
}

type FeatureArchiveRecords struct {
	dir string
}

func NewFeatureArchiveRecords(dir string) *FeatureArchiveRecords {
	return &FeatureArchiveRecords{dir: dir}
}

func (s *FeatureArchiveRecords) path(feature int) string {
	return filepath.Join(s.dir, "feature-archive-"+strconv.Itoa(feature)+".json")
}

func (s *FeatureArchiveRecords) Load(feature int) (*FeatureArchiveRecord, error) {
	if feature <= 0 {
		return nil, fmt.Errorf("%w: invalid feature number %d", ErrFeatureArchiveRecord, feature)
	}
	data, err := os.ReadFile(s.path(feature))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read feature archive record: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var record FeatureArchiveRecord
	if err := dec.Decode(&record); err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrFeatureArchiveRecord, s.path(feature), err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: %s: trailing data after the record", ErrFeatureArchiveRecord, s.path(feature))
	}
	if err := record.validate(); err != nil {
		return nil, err
	}
	if record.Feature != feature {
		return nil, fmt.Errorf("%w: %s describes feature #%d", ErrFeatureArchiveRecord, s.path(feature), record.Feature)
	}
	return &record, nil
}

func (s *FeatureArchiveRecords) Save(record FeatureArchiveRecord) error {
	if err := record.validate(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return fmt.Errorf("encode feature archive record: %w", err)
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("create feature archive record directory: %w", err)
	}
	if err := atomicfile.Write(s.path(record.Feature), append(data, '\n'), os.Rename); err != nil {
		return err
	}
	saved, err := s.Load(record.Feature)
	if err != nil {
		return fmt.Errorf("read back feature archive record: %w", err)
	}
	if saved == nil || !reflect.DeepEqual(*saved, record) {
		return fmt.Errorf("%w: read back differs from the saved record", ErrFeatureArchiveRecord)
	}
	return nil
}
