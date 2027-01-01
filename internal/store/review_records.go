package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"dumb-factory/internal/atomicfile"
)

type ReviewRecords struct {
	lock    *RepoLock
	dir     string
	dirInfo os.FileInfo

	write func(path string, data []byte) error
	now   func() time.Time

	prMu    sync.Mutex
	prLocks map[int]*reviewPRLock

	mu       sync.Mutex
	creating map[int]struct{}
}

type reviewPRLock struct {
	mu    sync.Mutex
	users int
}

func (r *ReviewRecords) Repository() string { return r.lock.repo }

func (l *RepoLock) ReviewRecords() (*ReviewRecords, error) {
	done, err := l.hold()
	if err != nil {
		return nil, err
	}
	defer done()
	l.recMu.Lock()
	defer l.recMu.Unlock()
	if l.records != nil {
		return l.records, nil
	}
	dir := filepath.Join(filepath.Dir(l.path), ReviewRecordsDirName)
	info, err := preparePrivateDir(dir)
	if err != nil {
		return nil, err
	}
	sweepReviewTemps(dir)
	l.records = &ReviewRecords{
		lock:     l,
		dir:      dir,
		dirInfo:  info,
		write:    WriteFileAtomic,
		now:      time.Now,
		prLocks:  make(map[int]*reviewPRLock),
		creating: map[int]struct{}{},
	}
	return l.records, nil
}

func preparePrivateDir(dir string) (os.FileInfo, error) {
	fi, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir(dir, DirPerm); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("create review records directory: %w", err)
		}
		fi, err = os.Lstat(dir)
	}
	if err != nil {
		return nil, fmt.Errorf("inspect review records directory: %w", err)
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("%w: %s is not a directory", ErrReviewRecordUnsafe, ReviewRecordsDirName)
	}
	if err := os.Chmod(dir, DirPerm); err != nil {
		return nil, fmt.Errorf("set permissions on review records directory: %w", err)
	}
	return fi, nil
}

func (r *ReviewRecords) checkDir() error {
	fi, err := os.Lstat(r.dir)
	if err != nil || !fi.IsDir() || !os.SameFile(r.dirInfo, fi) {
		return fmt.Errorf("%w: %s was removed or replaced", ErrReviewRecordUnsafe, ReviewRecordsDirName)
	}
	return nil
}

func sweepReviewTemps(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if e.Type().IsRegular() && strings.HasPrefix(name, "."+reviewRecordPrefix) && strings.Contains(name, reviewRecordSuffix+".tmp-") {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}

func (r *ReviewRecords) path(pr int) string {
	return filepath.Join(r.dir, reviewRecordPrefix+strconv.Itoa(pr)+reviewRecordSuffix)
}

func (r *ReviewRecords) lockPR(pr int) func() {
	r.prMu.Lock()
	entry := r.prLocks[pr]
	if entry == nil {
		entry = &reviewPRLock{}
		r.prLocks[pr] = entry
	}
	entry.users++
	r.prMu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		r.prMu.Lock()
		entry.users--
		if entry.users == 0 {
			delete(r.prLocks, pr)
		}
		r.prMu.Unlock()
	}
}

func (r *ReviewRecords) begin(pr int) (func(), error) {
	done, err := r.lock.hold()
	if err != nil {
		return nil, err
	}
	if err := checkReviewPR(pr); err != nil {
		done()
		return nil, err
	}
	unlock := r.lockPR(pr)
	if err := r.checkDir(); err != nil {
		unlock()
		done()
		return nil, err
	}
	return func() { unlock(); done() }, nil
}

func checkReviewPR(pr int) error {
	if pr < 1 || int64(pr) > MaxReviewPR {
		return fmt.Errorf("%w: pull request number out of range", ErrReviewRecordInvalid)
	}
	return nil
}

func (r *ReviewRecords) Load(pr int) (ReviewRecord, error) {
	end, err := r.begin(pr)
	if err != nil {
		return ReviewRecord{}, err
	}
	defer end()
	return r.load(pr)
}

func (r *ReviewRecords) Save(rec ReviewRecord) (ReviewRecord, error) {
	end, err := r.begin(rec.PR)
	if err != nil {
		return ReviewRecord{}, err
	}
	defer end()
	return r.save(rec, false)
}

func (r *ReviewRecords) save(rec ReviewRecord, guardedDispatch bool) (ReviewRecord, error) {
	rec = cloneReviewRecord(rec)
	rec.SchemaVersion = ReviewRecordSchemaVersion
	rec.UpdatedAt = r.now().UTC()
	if err := validateReviewRecord(rec, r.lock.repo); err != nil {
		return ReviewRecord{}, fmt.Errorf("%w: %w", ErrReviewRecordInvalid, err)
	}

	prev, err := r.load(rec.PR)
	write := r.write
	switch {
	case errors.Is(err, ErrReviewRecordMissing):
		if rec.Revision != 0 {
			return ReviewRecord{}, fmt.Errorf("%w: no record exists for revision %d", ErrReviewRecordStale, rec.Revision)
		}
		if rec.PreviousRepairedFix != nil {
			return ReviewRecord{}, fmt.Errorf("%w: a previous repaired fix requires an existing record", ErrReviewRecordInvalid)
		}
		if len(rec.ResumeFixes) != 0 {
			return ReviewRecord{}, fmt.Errorf("%w: resume review provenance requires an existing fix record", ErrReviewRecordInvalid)
		}
		if rec.ResumedApproval || rec.UnheldReadyAt != nil {
			return ReviewRecord{}, fmt.Errorf("%w: unheld promotion needs an existing review record", ErrReviewRecordInvalid)
		}
		if rec.PreservedFixRef != "" {
			return ReviewRecord{}, fmt.Errorf("%w: a preserved fix requires an existing fix record", ErrReviewRecordInvalid)
		}
		if b := rec.ResumeHandoff; b != nil {
			if b.LegacyFix == nil || rec.Phase != ReviewPhaseFix {
				return ReviewRecord{}, fmt.Errorf("%w: a resume handoff requires an existing record", ErrReviewRecordInvalid)
			}
			write = createReviewRecord
		}
		release, rerr := r.reserve(rec.PR)
		if rerr != nil {
			return ReviewRecord{}, rerr
		}
		defer release()
	case err != nil:
		return ReviewRecord{}, err
	default:
		if prev.Revision != rec.Revision {
			return ReviewRecord{}, fmt.Errorf("%w: stored revision %d, saved from %d", ErrReviewRecordStale, prev.Revision, rec.Revision)
		}
		if err := checkReviewTransition(prev, rec); err != nil {
			return ReviewRecord{}, fmt.Errorf("%w: %w", ErrReviewRecordInvalid, err)
		}
		if err := checkUnheldPromotionTransition(prev, rec, guardedDispatch); err != nil {
			return ReviewRecord{}, fmt.Errorf("%w: %w", ErrReviewRecordInvalid, err)
		}
		if err := checkRecordedHandoffDispatch(prev, rec, guardedDispatch); err != nil {
			return ReviewRecord{}, fmt.Errorf("%w: %w", ErrReviewRecordInvalid, err)
		}
	}

	return r.persist(rec, write)
}

func (r *ReviewRecords) persist(rec ReviewRecord, write func(string, []byte) error) (ReviewRecord, error) {
	if rec.Revision == math.MaxUint64 {
		return ReviewRecord{}, fmt.Errorf("%w: revision counter is exhausted", ErrReviewRecordInvalid)
	}
	rec.Revision++
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return ReviewRecord{}, fmt.Errorf("encode review record: %w", err)
	}
	data = append(data, '\n')
	if len(data) > MaxReviewRecordBytes {
		return ReviewRecord{}, fmt.Errorf("%w: %d bytes, limit %d", ErrReviewRecordTooLarge, len(data), MaxReviewRecordBytes)
	}
	if err := write(r.path(rec.PR), data); err != nil {
		return ReviewRecord{}, fmt.Errorf("write review record: %w", err)
	}
	syncDir(r.dir)
	return rec, nil
}

func createReviewRecord(path string, data []byte) error {
	return atomicfile.Write(path, data, func(temp, target string) error {
		err := atomicfile.PublishNew(temp, target)
		if errors.Is(err, os.ErrExist) {
			return ErrReviewRecordStale
		}
		return err
	})
}

func (r *ReviewRecords) Retire(pr int, outcome ReviewOutcome) error {
	end, err := r.begin(pr)
	if err != nil {
		return err
	}
	defer end()
	switch outcome {
	case ReviewOutcomeReady, ReviewOutcomeMerged, ReviewOutcomeClosed:
	default:
		return fmt.Errorf("%w: %q is not a confirmed terminal outcome", ErrReviewRecordInvalid, string(outcome))
	}
	_, err = r.load(pr)
	switch {
	case err == nil, errors.Is(err, ErrReviewRecordCorrupt), errors.Is(err, ErrReviewRecordVersion), errors.Is(err, ErrReviewRecordTooLarge):
	case errors.Is(err, ErrReviewRecordMissing):
		return nil
	default:
		return err
	}
	return r.remove(pr)
}

func (r *ReviewRecords) remove(pr int) error {
	if err := os.Remove(r.path(pr)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove review record pr %d: %w", pr, err)
	}
	syncDir(r.dir)
	return nil
}

func (r *ReviewRecords) List() ([]int, error) {
	done, err := r.lock.hold()
	if err != nil {
		return nil, err
	}
	defer done()
	if err := r.checkDir(); err != nil {
		return nil, err
	}
	return r.list()
}

func (r *ReviewRecords) list() ([]int, error) {
	entries, err := os.ReadDir(r.dir)
	if err != nil {
		return nil, fmt.Errorf("list review records: %w", err)
	}
	var prs []int
	for _, e := range entries {
		name, ok := strings.CutPrefix(e.Name(), reviewRecordPrefix)
		if !ok {
			continue
		}
		name, ok = strings.CutSuffix(name, reviewRecordSuffix)
		if !ok {
			continue
		}
		pr, err := strconv.Atoi(name)
		if err != nil || pr < 1 || int64(pr) > MaxReviewPR || strconv.Itoa(pr) != name {
			continue
		}
		prs = append(prs, pr)
	}
	sort.Ints(prs)
	return prs, nil
}

func (r *ReviewRecords) reserve(pr int) (func(), error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	existing, err := r.list()
	if err != nil {
		return nil, err
	}
	total := len(existing)
	onDisk := make(map[int]struct{}, len(existing))
	for _, n := range existing {
		onDisk[n] = struct{}{}
	}
	for n := range r.creating {
		if _, ok := onDisk[n]; !ok {
			total++
		}
	}
	if total >= MaxReviewRecords {
		return nil, fmt.Errorf("%w: limit %d", ErrReviewRecordLimit, MaxReviewRecords)
	}
	r.creating[pr] = struct{}{}
	return func() {
		r.mu.Lock()
		delete(r.creating, pr)
		r.mu.Unlock()
	}, nil
}

func (r *ReviewRecords) load(pr int) (ReviewRecord, error) {
	data, err := readReviewFile(r.path(pr))
	if err != nil {
		return ReviewRecord{}, fmt.Errorf("review record pr %d: %w", pr, err)
	}
	rec, err := decodeReviewRecord(data, r.lock.repo, pr)
	if err != nil {
		return ReviewRecord{}, fmt.Errorf("review record pr %d: %w", pr, err)
	}
	return rec, nil
}

func readReviewFile(path string) ([]byte, error) {
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrReviewRecordMissing
	}
	if err != nil {
		return nil, fmt.Errorf("inspect: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return nil, ErrReviewRecordUnsafe
	}
	if fi.Size() > MaxReviewRecordBytes {
		return nil, ErrReviewRecordTooLarge
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open: %w", err)
	}
	defer func() { _ = f.Close() }()
	if opened, err := f.Stat(); err != nil || !os.SameFile(fi, opened) {
		return nil, ErrReviewRecordUnsafe
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxReviewRecordBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read: %w", err)
	}
	if len(data) > MaxReviewRecordBytes {
		return nil, ErrReviewRecordTooLarge
	}
	return data, nil
}

func decodeReviewRecord(data []byte, repo string, pr int) (ReviewRecord, error) {
	var head struct {
		SchemaVersion int `json:"schema_version"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return ReviewRecord{}, fmt.Errorf("%w: not a JSON object", ErrReviewRecordCorrupt)
	}
	switch {
	case head.SchemaVersion > ReviewRecordSchemaVersion:
		return ReviewRecord{}, fmt.Errorf("%w: version %d", ErrReviewRecordVersion, head.SchemaVersion)
	case head.SchemaVersion < 1:
		return ReviewRecord{}, fmt.Errorf("%w: missing schema version", ErrReviewRecordCorrupt)
	}
	var rec ReviewRecord
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rec); err != nil {
		return ReviewRecord{}, fmt.Errorf("%w: %w", ErrReviewRecordCorrupt, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return ReviewRecord{}, fmt.Errorf("%w: data after the record", ErrReviewRecordCorrupt)
	}
	if err := checkReviewIdentity(rec, repo, pr); err != nil {
		return ReviewRecord{}, err
	}
	if rec.Revision < 1 {
		return ReviewRecord{}, fmt.Errorf("%w: missing revision", ErrReviewRecordCorrupt)
	}
	if err := validateReviewRecord(rec, repo); err != nil {
		return ReviewRecord{}, fmt.Errorf("%w: %w", ErrReviewRecordCorrupt, err)
	}
	return rec, nil
}

func checkReviewIdentity(rec ReviewRecord, repo string, pr int) error {
	recRepo, repoOK := parseReviewRepository(rec.Repository)
	prOK := checkReviewPR(rec.PR) == nil
	if (repoOK && recRepo != repo) || (prOK && rec.PR != pr) {
		return ErrReviewRecordIdentity
	}
	if !repoOK || !prOK {
		return fmt.Errorf("%w: repository or pr is missing or malformed", ErrReviewRecordCorrupt)
	}
	return nil
}

func parseReviewRepository(s string) (string, bool) {
	owner, name, ok := strings.Cut(s, "/")
	if !ok {
		return "", false
	}
	o, oerr := normalizeOwner(owner)
	r, rerr := normalizeRepo(name)
	if oerr != nil || rerr != nil {
		return "", false
	}
	return o + "/" + r, true
}

func syncDir(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	_ = d.Sync()
	_ = d.Close()
}
