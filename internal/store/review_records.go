package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"dumb-factory/internal/runner"
)

// Review records are the durable, per-PR checkpoints of an automated review.
// They let a later owner of the repository continue an interrupted review
// without repeating a completed comment, fix or push. They are not telemetry:
// telemetry is best-effort history written by one writer goroutine, while a
// record is evidence that decides which external write may happen next.
//
// # Location and ownership
//
// Records live in <state>/dumb-factory/<owner>/<repo>/review-records/pr-<N>.json,
// next to factory.lock and never in a worktree, runtime directory or run
// directory. The only way to reach them is RepoLock.ReviewRecords, so the
// repository identity comes from the lock and every operation fails with
// ErrRepoNotOwned once the lock has been released. Release waits for
// operations that are already running, so no write lands after it returned.
// Operations on different PRs run in parallel; only operations on the same PR
// are serialized.
//
// # Lifetime
//
// A record is created when the owner first checkpoints a review of a PR and
// replaced atomically at every later checkpoint. It survives crashes and
// restarts and is never removed on its own: not by startup, by corruption, by
// age or by telemetry cleanup. Only Retire removes it, and only for a
// confirmed terminal outcome of the PR (Ready, merged or closed). A record
// that cannot be read stays in place and blocks automated recovery of that PR
// until a person or a confirmed terminal outcome retires it.
//
// # Contents and bounds
//
// A record holds identity (repository, issue, PR, branch), the head the
// review expects, the round and its maximum, the phase, the validated verdict
// with structured findings, the intended fix commit and the identity and
// confirmation of external effects. It never holds raw agent output,
// transcripts, prompts, credentials or paths. The decoder rejects unknown
// fields, so such data cannot be smuggled in. The bounds are the Max*
// constants: at most MaxReviewRecordBytes per file and MaxReviewRecords
// records per repository.
//
// # Interim records
//
// A writer that does not prove every external effect yet marks its records
// Interim. They say that a review started, produced a verdict, began a fix or
// was approved, and may name the review and escalation comments, the push of a
// fix commit or of a conflict repair, the Ready promotion and the attachment
// of the automation-stopped label. A confirmed label effect only says the
// attach call succeeded: adding a label that is already present succeeds too,
// so it never proves the factory owns the label or authorizes removing it.
// Nothing proves a technical handoff label, so a later owner must not act on an
// interim record without fresh remote evidence and a person's request.
//
// # Coverage
//
// Coverage tells a later owner how far the writer's own claim reaches. It is
// opt-in and fails closed. A record names ReviewCoverageIntentsV1 only while
// its writer saved the intent of every external write it made (comment, push,
// Ready, label) before the write; that makes the record a candidate for
// reconciliation (ReconciliationCandidate), which only means it is worth
// comparing with fresh GitHub reads. It is a claim by the writer, never proof
// and never a permission to replay a step. A writer that stops recording while
// the review goes on (a failed save, an unproven write, a write it cannot name)
// lapses the record (ReviewCoverageLapsed) when the store still lets it, and
// coverage can never be regained. A record without the field, written by an
// older build or by a writer that tracks no comments, has unknown coverage and
// is no candidate; so is every value this build does not know, which is
// corrupt.
//
// Absence is never evidence by itself, not even for a candidate. A candidate
// can be stale: when the store fails, the save of an intent and then the save
// of the lapse can both fail, and the run goes on and writes to GitHub while
// the last record still claims coverage. The record alone therefore cannot
// show that a write was not attempted. A reader reconciles every candidate
// with fresh remote reads, treats an effect the record does not name as
// unknown, and treats any remote fact the record does not explain (a head, a
// comment, a label, a Draft state) as foreign. A pending effect stays pending
// until a read settles it, whatever the coverage.
//
// # Escalation
//
// An escalation records why the factory stopped, apart from every label: a
// technical reason a later explicit retry may address, or a handoff to a
// person (see ReviewEscalationKind). A label alone never says which one it was
// or who attached it.
const (
	// ReviewRecordsDirName is the private directory of review records inside
	// the repository state directory.
	ReviewRecordsDirName = "review-records"
	// ReviewRecordSchemaVersion is the record format written by this build.
	ReviewRecordSchemaVersion = 1

	// MaxReviewRecordBytes bounds one record file, on write and on read.
	MaxReviewRecordBytes = 1 << 20
	// MaxReviewRecords bounds the records of one repository.
	MaxReviewRecords = 256
	// MaxReviewPR is the largest PR number a record can describe.
	MaxReviewPR = 1<<31 - 1
	// MaxReviewRounds bounds the recorded round budget.
	MaxReviewRounds = 20
	// MaxReviewFindings bounds the findings of one verdict.
	MaxReviewFindings = 100
	// MaxReviewEffects bounds the effects kept in one record.
	MaxReviewEffects = 32
	// MaxReviewSummaryBytes bounds a verdict summary.
	MaxReviewSummaryBytes = 8 << 10
	// MaxReviewFindingBytes bounds the comment of one finding.
	MaxReviewFindingBytes = 4 << 10
	// MaxReviewFileBytes bounds the file name of one finding.
	MaxReviewFileBytes = 512
	// MaxReviewKeyBytes bounds an effect key.
	MaxReviewKeyBytes = 200
	// MaxReviewReasonBytes bounds the reason of an escalation.
	MaxReviewReasonBytes = 256

	maxReviewBranchBytes   = 255
	maxReviewSeverityBytes = 32
	maxReviewTokenBytes    = 128
	reviewRecordPrefix     = "pr-"
	reviewRecordSuffix     = ".json"
)

// Errors reported by review records. A missing record is the only state that
// permits starting a review from scratch; every other error means the
// evidence is unusable and automated recovery must stop.
var (
	// ErrReviewRecordMissing means no record exists for the PR.
	ErrReviewRecordMissing = errors.New("review record not found")
	// ErrReviewRecordCorrupt means the file is not a valid record: it is
	// truncated, malformed, has unknown fields or violates a field rule.
	ErrReviewRecordCorrupt = errors.New("review record is corrupt")
	// ErrReviewRecordVersion means the record has an unsupported schema
	// version, for example one written by a newer build.
	ErrReviewRecordVersion = errors.New("review record has an unsupported schema version")
	// ErrReviewRecordIdentity means the record belongs to another repository
	// or PR than the file name and the lock say.
	ErrReviewRecordIdentity = errors.New("review record belongs to another repository or pull request")
	// ErrReviewRecordUnsafe means a path is a symbolic link or not a regular
	// file or directory. Nothing behind it is read or written.
	ErrReviewRecordUnsafe = errors.New("review record path is not a plain private file")
	// ErrReviewRecordTooLarge means the record exceeds MaxReviewRecordBytes.
	ErrReviewRecordTooLarge = errors.New("review record exceeds the size limit")
	// ErrReviewRecordInvalid means the argument violates the record rules and
	// nothing was written.
	ErrReviewRecordInvalid = errors.New("invalid review record")
	// ErrReviewRecordStale means the record changed since it was read: Save
	// must start from the revision that is stored.
	ErrReviewRecordStale = errors.New("review record changed since it was read")
	// ErrReviewRecordLimit means the repository already has
	// MaxReviewRecords records.
	ErrReviewRecordLimit = errors.New("too many review records")
)

// ReviewPhase is the last durable step of a review of one PR at its round.
type ReviewPhase string

// Review phases. They follow the recovery table of the resume design.
const (
	// ReviewPhaseReview means the reviewer started at the recorded head and
	// round and has no stored verdict yet.
	ReviewPhaseReview ReviewPhase = "review"
	// ReviewPhaseVerdict means a validated verdict is stored. The effect list
	// tells whether its comment was published.
	ReviewPhaseVerdict ReviewPhase = "verdict"
	// ReviewPhaseFix means changes were requested and the Developer fix is
	// pending or running.
	ReviewPhaseFix ReviewPhase = "fix"
	// ReviewPhasePush means a fix commit (FixSHA) is recorded and its push is
	// pending or unconfirmed.
	ReviewPhasePush ReviewPhase = "push"
	// ReviewPhaseApproved means the approval is stored and only handoff
	// cleanup and promotion remain.
	ReviewPhaseApproved ReviewPhase = "approved"
)

// Verdicts a reviewer can reach.
const (
	ReviewVerdictApprove        = "approve"
	ReviewVerdictRequestChanges = "request_changes"
)

// ReviewEffectKind names an external write a review performs.
type ReviewEffectKind string

// Effect kinds.
const (
	ReviewEffectComment ReviewEffectKind = "comment"
	ReviewEffectPush    ReviewEffectKind = "push"
	ReviewEffectLabel   ReviewEffectKind = "label"
	ReviewEffectReady   ReviewEffectKind = "ready"
)

// ReviewEffectState tells whether an effect is intended, confirmed or proven
// not applied.
type ReviewEffectState string

// Effect states. The intent is saved before the write and the confirmation
// after a fresh read proved it, so a crash in between leaves a pending effect
// that must be reconciled against GitHub before any retry.
//
// ReviewEffectAbsent records definitive evidence that a write did not take
// effect. The caller must never infer it from missing remote evidence or use
// it to resolve an ambiguous write. Absent keeps the effect's identity and
// normally goes through pending before confirmation. An undispatched
// preserved fix can be confirmed directly if its exact target is already on
// the remote. Once dispatched it can never return to absent.
const (
	ReviewEffectPending   ReviewEffectState = "pending"
	ReviewEffectConfirmed ReviewEffectState = "confirmed"
	ReviewEffectAbsent    ReviewEffectState = "absent"
)

// ReviewOutcome is a confirmed terminal outcome of a PR. Only such an outcome
// retires a record.
type ReviewOutcome string

// Terminal outcomes.
const (
	ReviewOutcomeReady  ReviewOutcome = "ready"
	ReviewOutcomeMerged ReviewOutcome = "merged"
	ReviewOutcomeClosed ReviewOutcome = "closed"
)

// ReviewCoverage is the writer's claim about its own records; see Coverage in
// the package documentation.
type ReviewCoverage string

// Coverage values. The zero value is unknown and never a candidate.
const (
	// ReviewCoverageNone is no claim: an older build, or a writer that tracks
	// less than every external write.
	ReviewCoverageNone ReviewCoverage = ""
	// ReviewCoverageIntentsV1 claims that every external write of the run, up to
	// this revision, had its intent saved first.
	ReviewCoverageIntentsV1 ReviewCoverage = "intents-v1"
	// ReviewCoverageLapsed means the writer stopped recording while the review
	// went on: writes after this revision may be missing.
	ReviewCoverageLapsed ReviewCoverage = "lapsed"
)

// ReviewEscalationKind tells why the factory stopped a review.
type ReviewEscalationKind string

// Escalation kinds.
const (
	// ReviewEscalationTechnical is a failure of the factory or its tools that an
	// explicit later retry may address.
	ReviewEscalationTechnical ReviewEscalationKind = "technical"
	// ReviewEscalationHandoff is a stop that needs a person's judgment: the round
	// budget is spent, or the branch or pull request changed outside the factory.
	// It is never retried automatically.
	ReviewEscalationHandoff ReviewEscalationKind = "handoff"
)

// ReviewEscalation is the recorded reason of an escalation. Reason is one of the
// fixed messages of the public escalation comment, never raw output.
type ReviewEscalation struct {
	Kind   ReviewEscalationKind `json:"kind"`
	Reason string               `json:"reason"`
}

// ReviewResumeHandoff binds a resumed fix to the original technical stop.
// Until the fix lands, the record's round holds the original evidence.
type ReviewResumeHandoff struct {
	EscalationCommentID string                 `json:"escalation_comment_id"`
	LabelEventID        string                 `json:"label_event_id"`
	LandedFix           *ReviewResumeLandedFix `json:"landed_fix,omitempty"`
	LegacyFix           *ReviewResumeLegacyFix `json:"legacy_fix,omitempty"`
}

// ReviewResumeLegacyFix identifies the exact unmarked host comments and the
// hold label proved at adoption. The historical evidence is independent of
// recorded effects. The outer handoff holds the escalation and event IDs.
type ReviewResumeLegacyFix struct {
	Label                string `json:"label"`
	ReviewCommentID      string `json:"review_comment_id"`
	ReviewBodySHA256     string `json:"review_body_sha256"`
	EscalationBodySHA256 string `json:"escalation_body_sha256"`
}

// ReviewResumeLandedFix keeps the evidence needed to reprove the original
// handoff after one recorded fix lands. The original round is Round-1 and
// used the same MaxRounds. For legacy fixes, LegacyFix and the outer handoff
// already hold the original comment and label evidence.
type ReviewResumeLandedFix struct {
	ReviewedSHA      string `json:"reviewed_sha"`
	FixSHA           string `json:"fix_sha"`
	ReviewCommentID  string `json:"review_comment_id,omitempty"`
	ReviewBodySHA256 string `json:"review_body_sha256,omitempty"`
	EscalationReason string `json:"escalation_reason,omitempty"`
	// Preserved records that the fix advanced from a confirmed preserved push.
	Preserved bool `json:"preserved,omitempty"`
	// The record-backed handoff pins the authenticated author across restarts.
	AuthorLogin string `json:"author_login,omitempty"`
	AuthorType  string `json:"author_type,omitempty"`
}

// ReviewPreviousRepairedFix keeps the settled effects of the previous round
// when a resumed review advances past a fix with conflict repairs. The new
// round has its own effects. Only the exact landed tip can use this proof.
type ReviewPreviousRepairedFix struct {
	ReviewedSHA      string         `json:"reviewed_sha"`
	FixSHA           string         `json:"fix_sha"`
	ReviewBodySHA256 string         `json:"review_body_sha256"`
	Effects          []ReviewEffect `json:"effects"`
}

// ReviewResumeFix carries one confirmed request for changes and its landed
// preserved Developer push into a new review owned by resume.
type ReviewResumeFix struct {
	Review           ReviewEffect `json:"review"`
	Push             ReviewEffect `json:"push"`
	ReviewBodySHA256 string       `json:"review_body_sha256"`
	AuthorLogin      string       `json:"author_login"`
	AuthorType       string       `json:"author_type"`
}

// ReviewFinding is one structured finding of a validated verdict.
type ReviewFinding struct {
	File     string `json:"file,omitempty"`
	Line     int    `json:"line"`
	Severity string `json:"severity,omitempty"`
	Comment  string `json:"comment"`
}

// ReviewVerdict is a validated reviewer verdict. It carries only the
// structured fields; the raw reviewer output is never stored.
type ReviewVerdict struct {
	BaseSHA string `json:"base_sha,omitempty"`
	Verdict string `json:"verdict"`
	// Provider and Model identify the reviewer that produced the verdict, as
	// the comment names it. They are stored so a restart publishes the same
	// comment even if the configuration changed. Either may be empty.
	Provider string          `json:"provider,omitempty"`
	Model    string          `json:"model,omitempty"`
	Summary  string          `json:"summary,omitempty"`
	Findings []ReviewFinding `json:"findings,omitempty"`
}

// ReviewEffect is the identity and confirmation of one external write.
type ReviewEffect struct {
	// Key is the stable marker that identifies the effect on GitHub, for
	// example repository, PR, head, round and kind. It is unique in a record.
	Key  string           `json:"key"`
	Kind ReviewEffectKind `json:"kind"`
	// State is pending from the moment before the write until confirmed.
	State ReviewEffectState `json:"state"`
	Round int               `json:"round"`
	// HeadSHA is the head the effect was decided for.
	HeadSHA string `json:"head_sha"`
	// Target is the commit a push intends to publish or the label a label
	// effect changes.
	Target string `json:"target,omitempty"`
	// CommentID is the GitHub ID of a confirmed comment.
	CommentID string `json:"comment_id,omitempty"`
}

// ReviewRecord is the versioned checkpoint of the review of one PR.
//
// Save ignores SchemaVersion and UpdatedAt, and requires Revision to be the
// revision the caller read (zero for a new record).
type ReviewRecord struct {
	SchemaVersion int `json:"schema_version"`
	// Revision counts the saves of this record, starting at one.
	Revision uint64 `json:"revision"`
	// Repository is the normalized owner/repo of the lock that owns the
	// record; see RepoLock.Repository.
	Repository string `json:"repository"`
	Issue      int    `json:"issue"`
	PR         int    `json:"pr"`
	Branch     string `json:"branch"`
	// HeadSHA is the full commit the review expects the branch to be at.
	HeadSHA string `json:"head_sha"`
	// Round is the current review round and MaxRounds the budget recorded
	// for it. The budget can only shrink.
	Round     int         `json:"round"`
	MaxRounds int         `json:"max_rounds"`
	Phase     ReviewPhase `json:"phase"`
	// Verdict is the validated verdict of the round, from ReviewPhaseVerdict on.
	Verdict *ReviewVerdict `json:"verdict,omitempty"`
	// FixSHA is the fix commit a push is pending for (ReviewPhasePush only).
	FixSHA string `json:"fix_sha,omitempty"`
	// PreservedFixRef binds a resumed Developer result to its exact local
	// ref. Its push effect starts Absent because StepDone never sends it.
	PreservedFixRef string `json:"preserved_fix_ref,omitempty"`
	// Effects are the external writes of the current round; each names that
	// round. At most one is pending. Within a round an effect is never
	// dropped, and a confirmed one never changes; a pending one may be proven
	// absent (see ReviewEffectAbsent) and then retried.
	Effects []ReviewEffect `json:"effects,omitempty"`
	// Escalation says why the factory stopped the round, once it did. It is
	// fixed within the round: a later save keeps it, and the next round starts
	// without one.
	Escalation *ReviewEscalation `json:"escalation,omitempty"`
	// ResumeHandoff is set when a local step adopts a proven technical stop.
	// Each later decision must reprove it from fresh GitHub evidence.
	ResumeHandoff *ReviewResumeHandoff `json:"resume_handoff,omitempty"`
	// LegacyPromotion journals confirmed approvals' held cleanup and Ready.
	// The field name is retained for compatibility with legacy records.
	LegacyPromotion *ReviewLegacyPromotion `json:"legacy_promotion,omitempty"`
	// PreviousRepairedFix preserves the exact chain and comment identities
	// behind a new review intent across restart.
	PreviousRepairedFix *ReviewPreviousRepairedFix `json:"previous_repaired_fix,omitempty"`
	// ResumeFixes is the ordered, settled chain to a resume-owned Review.
	ResumeFixes []ReviewResumeFix `json:"resume_fixes,omitempty"`
	// ResumedApproval records that resume consumed a proven undispatched
	// approval comment. The ordinary review ended before it could send Ready.
	ResumedApproval bool `json:"resumed_approval,omitempty"`
	// UnheldReadyAt journals the single Ready attempt for this resumed verdict.
	UnheldReadyAt *time.Time `json:"unheld_ready_at,omitempty"`
	// Coverage is the writer's claim about its records; see ReviewCoverage. It
	// only ever lapses.
	Coverage ReviewCoverage `json:"coverage,omitempty"`
	// Interim marks a record written by a build that does not prove every
	// external effect yet. It may name comment, push, Ready and label effects,
	// but a confirmed label effect never proves label ownership, so it never
	// authorizes an automatic replay. An interim Ready effect belongs to the
	// approved phase and an interim label effect names its label. A complete
	// record never becomes interim.
	Interim   bool      `json:"interim,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ReconciliationCandidate reports whether a later owner should reconcile this
// record against fresh GitHub reads: its writer claims it saved the intent of
// every external write it made. The answer is never a permission. It does not
// say the record is true, that a step is missing or that it may be repeated;
// every write still needs current remote evidence and an explicit request.
func (r ReviewRecord) ReconciliationCandidate() bool { return r.Coverage == ReviewCoverageIntentsV1 }

// ReviewRecords reads and writes the review records of one owned repository.
// Obtain it with RepoLock.ReviewRecords. It is safe for concurrent use.
type ReviewRecords struct {
	lock *RepoLock
	dir  string
	// dirInfo identifies the directory created or accepted at initialization.
	dirInfo os.FileInfo

	// write replaces a file atomically; tests replace it to inject failures.
	write func(path string, data []byte) error
	now   func() time.Time

	// prMu protects the entries for PRs with a running or waiting operation.
	prMu    sync.Mutex
	prLocks map[int]*reviewPRLock

	// mu guards creating, the PRs whose first record is being written, so the
	// record limit holds without serializing the writes themselves.
	mu       sync.Mutex
	creating map[int]struct{}
}

type reviewPRLock struct {
	mu    sync.Mutex
	users int // holders and waiters, guarded by ReviewRecords.prMu
}

// Repository returns the normalized owner/repo the records belong to. It is
// the value every saved record must carry in its Repository field.
func (r *ReviewRecords) Repository() string { return r.lock.repo }

// ReviewRecords returns the record store of the repository this lock owns.
// It creates the private directory on first use, refuses a directory that is
// a symbolic link or not a directory, and removes temporary files that an
// earlier owner left behind when it died mid-write. The same handle is
// returned on every call. It fails with ErrRepoNotOwned after Release.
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

// preparePrivateDir creates dir with owner-only permissions, refusing an
// existing entry that is not a real directory, and returns its identity.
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

// checkDir proves the directory is still the one accepted at initialization.
// A directory that was removed, replaced by a link, a file or another
// directory is unsafe, never an empty set of records: a missing directory
// must not read as "no record, start from scratch".
func (r *ReviewRecords) checkDir() error {
	fi, err := os.Lstat(r.dir)
	if err != nil || !fi.IsDir() || !os.SameFile(r.dirInfo, fi) {
		return fmt.Errorf("%w: %s was removed or replaced", ErrReviewRecordUnsafe, ReviewRecordsDirName)
	}
	return nil
}

// sweepReviewTemps removes the temporary files of interrupted atomic writes.
// Only the lock holder calls it, so no live writer owns them.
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

// lockPR serializes operations on one PR and returns the unlock function.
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

// begin checks ownership and the PR number and serializes on the PR. The
// returned function ends the operation.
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

// Load returns the record of pr. A missing record yields
// ErrReviewRecordMissing; a record that is damaged, of an unsupported
// version, of another identity, unsafe or too large yields the matching
// error. Callers must treat every error except a missing record as a reason
// to stop automated recovery of the PR.
func (r *ReviewRecords) Load(pr int) (ReviewRecord, error) {
	end, err := r.begin(pr)
	if err != nil {
		return ReviewRecord{}, err
	}
	defer end()
	return r.load(pr)
}

// DispatchPreservedFix consumes the exact revision's absent push intent.
// The repository and PR stay locked through revalidation, the pending save
// and one Git command. Callbacks must be bounded and must not use the store.
func (r *ReviewRecords) DispatchPreservedFix(ctx context.Context, want ReviewRecord, revalidate func() error, dispatch func()) (ReviewRecord, error) {
	if err := ctx.Err(); err != nil {
		return ReviewRecord{}, err
	}
	end, err := r.begin(want.PR)
	if err != nil {
		return ReviewRecord{}, err
	}
	defer end()
	rec, err := r.load(want.PR)
	if err != nil {
		return ReviewRecord{}, err
	}
	if !reflect.DeepEqual(rec, want) || rec.PreservedFixRef == "" ||
		rec.Effects[len(rec.Effects)-1] != resumeFixEffect(rec, ReviewEffectAbsent) {
		return ReviewRecord{}, ErrReviewRecordStale
	}
	if err := revalidate(); err != nil {
		return ReviewRecord{}, err
	}
	if err := ctx.Err(); err != nil {
		return ReviewRecord{}, err
	}
	if err := r.checkDir(); err != nil {
		return ReviewRecord{}, err
	}
	rec.Effects[len(rec.Effects)-1].State = ReviewEffectPending
	pending, err := r.save(rec, false)
	if err != nil {
		return ReviewRecord{}, fmt.Errorf("save the pending fix push: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return ReviewRecord{}, err
	}
	dispatch()
	return pending, nil
}

// DispatchReviewComment consumes an absent comment intent of the exact
// authorized revision. It holds repository ownership and the PR record lock
// through revalidation, the pending save, and one dispatch. The callbacks
// must be bounded and must not call the record store.
func (r *ReviewRecords) DispatchReviewComment(ctx context.Context, want ReviewRecord, key string, revalidate func() error, dispatch func()) (ReviewRecord, error) {
	if err := ctx.Err(); err != nil {
		return ReviewRecord{}, err
	}
	end, err := r.begin(want.PR)
	if err != nil {
		return ReviewRecord{}, err
	}
	defer end()
	rec, err := r.load(want.PR)
	if err != nil {
		return ReviewRecord{}, err
	}
	if !reflect.DeepEqual(rec, want) || rec.Phase != ReviewPhaseVerdict ||
		!rec.ReconciliationCandidate() && !rec.HasLegacyApprovalIntent() ||
		rec.ResumeHandoff != nil && !rec.HasLegacyApprovalIntent() && !rec.HasRecordedHandoffApprovalIntent() {
		return ReviewRecord{}, ErrReviewRecordStale
	}
	idx := slices.Index(rec.Effects, ReviewEffect{
		Key: key, Kind: ReviewEffectComment, State: ReviewEffectAbsent, Round: rec.Round, HeadSHA: rec.HeadSHA,
	})
	if idx < 0 {
		return ReviewRecord{}, ErrReviewRecordStale
	}
	if err := revalidate(); err != nil {
		return ReviewRecord{}, err
	}
	if err := ctx.Err(); err != nil {
		return ReviewRecord{}, err
	}
	if err := r.checkDir(); err != nil {
		return ReviewRecord{}, err
	}
	rec.Effects[idx].State = ReviewEffectPending
	if len(rec.ResumeFixes) == 0 && idx == len(rec.Effects)-1 && unheldApprovalEffect(rec) != nil {
		rec.ResumedApproval = true
	}
	pending, err := r.save(rec, true)
	if err != nil {
		return ReviewRecord{}, fmt.Errorf("save the pending review comment: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return ReviewRecord{}, err
	}
	dispatch()
	return pending, nil
}

// Save atomically creates or replaces the record of rec.PR and returns what it stored,
// with the next Revision and a fresh UpdatedAt. rec.Revision must be the
// revision the caller read, or zero for a new record, otherwise Save fails
// with ErrReviewRecordStale. Save never replaces a record it cannot read, so
// damaged evidence is not overwritten. A legacy adoption also requires the
// destination path to be absent at publication. A record's issue and branch never
// change, its round never decreases, its round budget never grows, and
// within a round an effect is never dropped and a confirmed effect never changes.
func (r *ReviewRecords) Save(rec ReviewRecord) (ReviewRecord, error) {
	end, err := r.begin(rec.PR)
	if err != nil {
		return ReviewRecord{}, err
	}
	defer end()
	return r.save(rec, false)
}

// save runs under begin for rec.PR.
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

// Publish the flushed temporary file without replacing a path that appeared
// after the missing-record check. The temporary file is on the same volume.
func createReviewRecord(path string, data []byte) error {
	return writeFileAtomic(path, data, func(temp, target string) error {
		if err := os.Link(temp, target); err != nil {
			if errors.Is(err, os.ErrExist) {
				return ErrReviewRecordStale
			}
			return err
		}
		_ = os.Remove(temp)
		return nil
	})
}

// Retire removes the record of pr after a confirmed terminal outcome of the
// PR. Any other outcome is refused and the record stays. Retiring a missing
// record succeeds, so a retry after a crash is harmless. A record that is
// damaged, oversized or of an unsupported version is removed too, since the
// outcome was confirmed independently; a record of another identity and an
// unsafe path are refused.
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

// List returns the PR numbers that have a record file, sorted, whether or not
// the record is readable, so a damaged record is never invisible. Temporary
// files and foreign names are ignored.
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

// reserve claims a place for the first record of pr. Records being created
// count against the limit, so concurrent creators cannot exceed it, yet the
// writes themselves run in parallel.
func (r *ReviewRecords) reserve(pr int) (func(), error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	existing, err := r.list()
	if err != nil {
		return nil, err
	}
	// A PR whose file was just published is in both sets until its
	// reservation is released, so count the union.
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

// load reads and validates the record of pr. The caller holds the lock and
// the PR.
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

// readReviewFile reads a regular file of at most MaxReviewRecordBytes without
// following a symbolic link.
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
	// The file may have been swapped for a link between the two calls.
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

// decodeReviewRecord strictly decodes data and checks its version, identity
// and fields.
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
	// A stored record has been saved at least once. Revision zero would let
	// a fresh Save, which starts from zero, replace it.
	if rec.Revision < 1 {
		return ReviewRecord{}, fmt.Errorf("%w: missing revision", ErrReviewRecordCorrupt)
	}
	if err := validateReviewRecord(rec, repo); err != nil {
		return ReviewRecord{}, fmt.Errorf("%w: %w", ErrReviewRecordCorrupt, err)
	}
	return rec, nil
}

// checkReviewIdentity separates a record that positively belongs elsewhere
// from one that merely lacks identity. A repository naming another valid
// repository, or a valid PR number other than the file's, is foreign even if
// the other field is absent or invalid, and such a record must never be
// removed or trusted. A missing or malformed repository or PR, with nothing
// that points elsewhere, is damage.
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

// parseReviewRepository normalizes a well-formed owner/repo.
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

// validateReviewRecord checks the field rules shared by Save and Load. Its
// messages name fields, never values.
func validateReviewRecord(rec ReviewRecord, repo string) error {
	switch {
	case rec.SchemaVersion != ReviewRecordSchemaVersion:
		return errors.New("schema_version is unsupported")
	case rec.Repository != repo:
		return errors.New("repository does not match the owned repository")
	case rec.Issue < 1:
		return errors.New("issue must be positive")
	case checkReviewPR(rec.PR) != nil:
		return errors.New("pr is out of range")
	case rec.UpdatedAt.IsZero():
		return errors.New("updated_at is missing")
	case !validReviewBranch(rec.Branch):
		return errors.New("branch is empty, too long or has control characters")
	case !validReviewSHA(rec.HeadSHA):
		return errors.New("head_sha is not a full lowercase commit hash")
	case rec.MaxRounds < 1 || rec.MaxRounds > MaxReviewRounds:
		return errors.New("max_rounds is out of range")
	case rec.Round < 1 || rec.Round > rec.MaxRounds:
		return errors.New("round is outside 1..max_rounds")
	}
	if err := validateReviewPhase(rec); err != nil {
		return err
	}
	switch rec.Coverage {
	case ReviewCoverageNone, ReviewCoverageIntentsV1, ReviewCoverageLapsed:
	default:
		return errors.New("coverage is unknown")
	}
	if rec.Escalation != nil {
		if err := validateReviewEscalation(*rec.Escalation); err != nil {
			return err
		}
	}
	if rec.Interim {
		for _, e := range rec.Effects {
			switch {
			case e.Kind == ReviewEffectReady && rec.Phase != ReviewPhaseApproved:
				return errors.New("an interim Ready effect needs the approved phase")
			case e.Kind == ReviewEffectLabel && e.Target == "":
				return errors.New("an interim label effect needs its label")
			}
		}
	}
	if rec.Verdict != nil {
		if err := validateReviewVerdict(*rec.Verdict); err != nil {
			return err
		}
	}
	if err := validateReviewEffects(rec.Effects, rec.Round); err != nil {
		return err
	}
	if rec.PreservedFixRef != "" {
		if rec.Phase != ReviewPhasePush || rec.PreservedFixRef != "refs/dumb-factory/preserved/resume-fix-"+rec.FixSHA ||
			rec.HeadSHA == rec.FixSHA || rec.Round >= rec.MaxRounds || len(rec.Effects) == 0 {
			return errors.New("invalid preserved resume fix")
		}
		push := rec.Effects[len(rec.Effects)-1]
		if push != resumeFixEffect(rec, push.State) {
			return errors.New("the preserved resume fix needs its exact push effect")
		}
	}
	if p := rec.PreviousRepairedFix; p != nil {
		if rec.Round < 2 || rec.Escalation != nil ||
			!validReviewSHA(p.ReviewedSHA) || !validReviewSHA(p.FixSHA) || p.FixSHA == p.ReviewedSHA ||
			len(p.ReviewBodySHA256) != 64 || !validReviewSHA(p.ReviewBodySHA256) ||
			len(p.Effects) < 3 || p.Effects[len(p.Effects)-1].Target != rec.HeadSHA {
			return errors.New("invalid previous repaired fix")
		}
		if err := validateReviewEffects(p.Effects, rec.Round-1); err != nil {
			return err
		}
		for _, e := range p.Effects {
			if e.State != ReviewEffectConfirmed || e.Kind != ReviewEffectPush && e.Kind != ReviewEffectComment {
				return errors.New("a previous repaired fix needs settled push and review effects")
			}
		}
	}
	if err := validateResumeReview(rec); err != nil {
		return err
	}
	if err := validateLegacyPromotion(rec); err != nil {
		return err
	}
	if err := validateUnheldPromotion(rec); err != nil {
		return err
	}
	return validateReviewResumeHandoff(rec)
}

func validateReviewResumeHandoff(rec ReviewRecord) error {
	b := rec.ResumeHandoff
	if b == nil {
		return nil
	}
	for _, id := range []string{b.EscalationCommentID, b.LabelEventID} {
		if id == "" || len(id) > maxReviewTokenBytes || !validReviewToken(id) {
			return errors.New("resume handoff ID is empty, too long or has unsupported characters")
		}
	}
	if p := rec.PreviousRepairedFix; p != nil {
		if b.LandedFix == nil || b.LegacyFix != nil {
			return errors.New("a carried repaired handoff requires a landed record-backed fix")
		}
		if err := validateLandedRepairedHandoff(rec, p); err != nil {
			return err
		}
	}
	if landed := b.LandedFix; landed != nil {
		switch {
		case rec.Round < 2 || rec.HeadSHA != landed.FixSHA || !validReviewSHA(landed.ReviewedSHA) || landed.ReviewedSHA == rec.HeadSHA:
			return errors.New("landed resume fix must link the previous reviewed head to the current head")
		case rec.Phase != ReviewPhaseReview && rec.Phase != ReviewPhaseVerdict || rec.Escalation != nil:
			return errors.New("landed resume fix covers only the next review and its verdict")
		}
		if b.LegacyFix != nil {
			return validateLegacyResumeFix(rec)
		}
		switch {
		case landed.Preserved && (!rec.RecordedPreservedHandoff() ||
			len(rec.Effects) != 0 && !rec.HasRecordedHandoffApprovalIntent()):
			return errors.New("a preserved record-backed handoff permits only its own approval effect")
		case !landed.Preserved && (len(rec.Effects) != 0 || landed.AuthorLogin != "" || landed.AuthorType != ""):
			return errors.New("a record-backed handoff without preserved provenance permits only a local verdict")
		case landed.ReviewCommentID == "" || landed.ReviewCommentID == b.EscalationCommentID ||
			len(landed.ReviewCommentID) > maxReviewTokenBytes || !validReviewToken(landed.ReviewCommentID):
			return errors.New("landed resume fix has an invalid review comment ID")
		case len(landed.ReviewBodySHA256) != 64 || !validReviewSHA(landed.ReviewBodySHA256):
			return errors.New("landed resume fix has an invalid review body digest")
		}
		return validateReviewEscalation(ReviewEscalation{Kind: ReviewEscalationTechnical, Reason: landed.EscalationReason})
	}
	if b.LegacyFix != nil {
		return validateLegacyResumeFix(rec)
	}
	return validateBoundReviewStop(rec)
}

func validateLegacyResumeFix(rec ReviewRecord) error {
	b := rec.ResumeHandoff
	l := b.LegacyFix
	switch {
	case rec.Coverage != ReviewCoverageNone || rec.Interim || rec.Escalation != nil:
		return errors.New("legacy resume fix must carry only the original comment and label evidence")
	case l.Label != "needs-human-review" && l.Label != "automation-stopped":
		return errors.New("legacy resume fix has an invalid hold label")
	case l.ReviewCommentID == "" || l.ReviewCommentID == b.EscalationCommentID ||
		len(l.ReviewCommentID) > maxReviewTokenBytes || !validReviewToken(l.ReviewCommentID):
		return errors.New("legacy resume fix has an invalid review comment ID")
	case len(l.ReviewBodySHA256) != 64 || !validReviewSHA(l.ReviewBodySHA256) ||
		len(l.EscalationBodySHA256) != 64 || !validReviewSHA(l.EscalationBodySHA256):
		return errors.New("legacy resume fix has an invalid comment digest")
	case b.LandedFix != nil:
		if landed := b.LandedFix; landed.ReviewCommentID != "" || landed.ReviewBodySHA256 != "" || landed.EscalationReason != "" ||
			landed.AuthorLogin != "" || landed.AuthorType != "" {
			return errors.New("legacy landed fix must use the original legacy comment evidence")
		}
		if len(rec.Effects) == 0 || rec.HasLegacyApprovalIntent() {
			return nil
		}
		return errors.New("a landed legacy fix permits only its own approval comment")
	case rec.Round >= rec.MaxRounds:
		return errors.New("legacy resume fix needs a round after the fix")
	case rec.Phase == ReviewPhaseFix && len(rec.Effects) == 0:
		return nil
	case rec.Phase == ReviewPhasePush && len(rec.Effects) == 1 &&
		rec.Effects[0] == resumeFixEffect(rec, rec.Effects[0].State) &&
		(rec.PreservedFixRef != "" || rec.Effects[0].State == ReviewEffectPending):
		return nil
	default:
		return errors.New("legacy resume fix permits only its exact fix push")
	}
}

func resumeFixEffect(rec ReviewRecord, state ReviewEffectState) ReviewEffect {
	return ReviewEffect{Key: "push:" + rec.HeadSHA + ":" + rec.FixSHA, Kind: ReviewEffectPush,
		State: state, Round: rec.Round, HeadSHA: rec.HeadSHA, Target: rec.FixSHA}
}

func validateReviewEscalation(e ReviewEscalation) error {
	switch e.Kind {
	case ReviewEscalationTechnical, ReviewEscalationHandoff:
	default:
		return errors.New("escalation kind is unknown")
	}
	if e.Reason == "" || len(e.Reason) > MaxReviewReasonBytes || !validReviewText(e.Reason) {
		return errors.New("escalation reason is empty, too long or has control characters")
	}
	return nil
}

func validateReviewPhase(rec ReviewRecord) error {
	v := rec.Verdict
	if rec.FixSHA != "" && rec.Phase != ReviewPhasePush {
		return errors.New("fix_sha is only valid in the push phase")
	}
	switch rec.Phase {
	case ReviewPhaseReview:
		if v != nil {
			return errors.New("the review phase has no verdict yet")
		}
	case ReviewPhaseVerdict:
		if v == nil {
			return errors.New("the verdict phase needs a verdict")
		}
	case ReviewPhaseFix:
		if v == nil || v.Verdict != ReviewVerdictRequestChanges {
			return errors.New("the fix phase needs a request_changes verdict")
		}
	case ReviewPhasePush:
		if v == nil || v.Verdict != ReviewVerdictRequestChanges {
			return errors.New("the push phase needs a request_changes verdict")
		}
		if !validReviewSHA(rec.FixSHA) || rec.FixSHA == rec.HeadSHA {
			return errors.New("the push phase needs a fix_sha different from head_sha")
		}
	case ReviewPhaseApproved:
		if v == nil || v.Verdict != ReviewVerdictApprove {
			return errors.New("the approved phase needs an approve verdict")
		}
	default:
		return errors.New("phase is unknown")
	}
	return nil
}

func validateReviewVerdict(v ReviewVerdict) error {
	if v.BaseSHA != "" && !validReviewSHA(v.BaseSHA) {
		return errors.New("invalid reviewed base")
	}
	if v.Verdict != ReviewVerdictApprove && v.Verdict != ReviewVerdictRequestChanges {
		return errors.New("verdict is unknown")
	}
	if len(v.Provider) > maxReviewTokenBytes || !validReviewText(v.Provider) ||
		len(v.Model) > maxReviewTokenBytes || !validReviewText(v.Model) {
		return errors.New("reviewer provider or model is too long or has control characters")
	}
	if len(v.Summary) > MaxReviewSummaryBytes || !utf8.ValidString(v.Summary) {
		return errors.New("summary is too long or not UTF-8")
	}
	if len(v.Findings) > MaxReviewFindings {
		return errors.New("too many findings")
	}
	for _, f := range v.Findings {
		switch {
		case len(f.File) > MaxReviewFileBytes || !utf8.ValidString(f.File):
			return errors.New("finding file is too long or not UTF-8")
		case f.Line < 0:
			return errors.New("finding line is negative")
		case len(f.Severity) > maxReviewSeverityBytes || !utf8.ValidString(f.Severity):
			return errors.New("finding severity is too long or not UTF-8")
		case v.Verdict == ReviewVerdictApprove && !runner.IsSuggestionSeverity(f.Severity):
			return errors.New("approval contains a non-suggestion finding")
		case len(f.Comment) > MaxReviewFindingBytes || !utf8.ValidString(f.Comment):
			return errors.New("finding comment is too long or not UTF-8")
		}
	}
	return nil
}

func validateReviewEffects(effects []ReviewEffect, round int) error {
	if len(effects) > MaxReviewEffects {
		return errors.New("too many effects")
	}
	seen := make(map[string]struct{}, len(effects))
	pending := 0
	for _, e := range effects {
		if !validReviewKey(e.Key) {
			return errors.New("effect key is empty, too long or has unsupported characters")
		}
		if _, dup := seen[e.Key]; dup {
			return errors.New("effect keys are not unique")
		}
		seen[e.Key] = struct{}{}
		switch e.Kind {
		case ReviewEffectComment, ReviewEffectPush, ReviewEffectLabel, ReviewEffectReady:
		default:
			return errors.New("effect kind is unknown")
		}
		switch e.State {
		case ReviewEffectPending:
			pending++
		case ReviewEffectConfirmed, ReviewEffectAbsent:
		default:
			return errors.New("effect state is unknown")
		}
		switch {
		case e.Round != round:
			return errors.New("effect names a round other than the record's round")
		case !validReviewSHA(e.HeadSHA):
			return errors.New("effect head_sha is not a full lowercase commit hash")
		case len(e.Target) > maxReviewTokenBytes || !validReviewText(e.Target):
			return errors.New("effect target is too long or has control characters")
		case len(e.CommentID) > maxReviewTokenBytes || !validReviewToken(e.CommentID):
			return errors.New("effect comment_id is too long or has unsupported characters")
		case e.CommentID != "" && (e.Kind != ReviewEffectComment || e.State != ReviewEffectConfirmed):
			return errors.New("only a confirmed comment has a comment_id")
		case e.Kind == ReviewEffectComment && e.State == ReviewEffectConfirmed && e.CommentID == "":
			return errors.New("a confirmed comment needs its comment_id")
		}
	}
	if pending > 1 {
		return errors.New("more than one effect is pending")
	}
	return nil
}

// checkReviewTransition enforces what may change between two saves.
func checkReviewTransition(prev, next ReviewRecord) error {
	switch {
	case next.Issue != prev.Issue:
		return errors.New("issue cannot change")
	case next.Branch != prev.Branch:
		return errors.New("branch cannot change")
	case next.Round < prev.Round:
		return errors.New("round cannot decrease")
	case next.MaxRounds > prev.MaxRounds:
		return errors.New("max_rounds cannot grow")
	case next.Interim && !prev.Interim:
		return errors.New("a complete record cannot become interim")
	case next.Coverage != prev.Coverage && (prev.Coverage != ReviewCoverageIntentsV1 || next.Coverage != ReviewCoverageLapsed):
		return errors.New("coverage can only lapse")
	}
	if err := checkReviewResumeHandoffTransition(prev, next); err != nil {
		return err
	}
	if err := checkLegacyPromotionTransition(prev, next); err != nil {
		return err
	}
	if err := checkResumeReviewTransition(prev, next); err != nil {
		return err
	}
	if next.Round != prev.Round {
		if next.PreservedFixRef != "" || prev.PreservedFixRef != "" &&
			(prev.Effects[len(prev.Effects)-1].State != ReviewEffectConfirmed || next.Round != prev.Round+1 ||
				next.HeadSHA != prev.FixSHA || next.Phase != ReviewPhaseReview) {
			return errors.New("a confirmed preserved resume fix can advance only to its next review")
		}
		if p := next.PreviousRepairedFix; p != nil {
			if next.Round != prev.Round+1 || prev.Phase != ReviewPhasePush || next.Phase != ReviewPhaseReview ||
				p.ReviewedSHA != prev.HeadSHA || p.FixSHA != prev.FixSHA {
				return errors.New("the next review must carry the previous repaired fix")
			}
			effects := prev.Effects
			switch {
			case prev.ResumeHandoff != nil && prev.ResumeHandoff.LegacyFix == nil && next.ResumeHandoff != nil:
				// The handoff binding carries these two effects separately.
				n := len(effects)
				effects = append(slices.Clone(effects[:n-3]), effects[n-1])
			case prev.ResumeHandoff != nil || prev.Escalation != nil || next.ResumeHandoff != nil:
				return errors.New("the repaired fix must keep its original handoff")
			}
			if len(p.Effects) != len(effects) {
				return errors.New("the next review must carry every effect of the repaired fix")
			}
			for i, old := range effects {
				if i == len(effects)-1 && old.Kind == ReviewEffectPush && old.State == ReviewEffectPending {
					old.State = ReviewEffectConfirmed
				}
				if p.Effects[i] != old {
					return errors.New("a carried effect changed")
				}
			}
		}
		return nil
	}
	if err := checkPreservedFixTransition(prev, next); err != nil {
		return err
	}
	if !reflect.DeepEqual(prev.PreviousRepairedFix, next.PreviousRepairedFix) {
		return errors.New("the previous repaired fix changed within the round")
	}
	if prev.Escalation != nil && (next.Escalation == nil || *next.Escalation != *prev.Escalation) {
		return errors.New("the escalation of the round cannot change")
	}
	now := make(map[string]ReviewEffect, len(next.Effects))
	for _, e := range next.Effects {
		now[e.Key] = e
	}
	for _, old := range prev.Effects {
		e, ok := now[old.Key]
		switch {
		case !ok:
			return errors.New("an effect of the round was dropped")
		case e.Kind != old.Kind || e.Round != old.Round || e.HeadSHA != old.HeadSHA || e.Target != old.Target:
			return errors.New("an effect of the round changed identity")
		case old.State == ReviewEffectConfirmed && (e.State != ReviewEffectConfirmed || e.CommentID != old.CommentID):
			return errors.New("a confirmed effect changed")
		case old.State == ReviewEffectAbsent && e.State == ReviewEffectConfirmed:
			if prev.PreservedFixRef == "" || old != resumeFixEffect(prev, ReviewEffectAbsent) {
				return errors.New("an absent effect must be pending again before it is confirmed")
			}
		}
	}
	return nil
}

func checkPreservedFixTransition(prev, next ReviewRecord) error {
	switch {
	case prev.PreservedFixRef == "" && next.PreservedFixRef != "":
		if prev.Phase != ReviewPhaseFix || prev.HeadSHA != next.HeadSHA || !sameReviewVerdict(prev.Verdict, next.Verdict) ||
			len(next.Effects) != len(prev.Effects)+1 || !slices.Equal(prev.Effects, next.Effects[:len(prev.Effects)]) ||
			next.Effects[len(prev.Effects)] != resumeFixEffect(next, ReviewEffectAbsent) {
			return errors.New("a preserved fix must be saved as an undispatched result of the fix phase")
		}
	case prev.PreservedFixRef != "":
		if prev.PreservedFixRef != next.PreservedFixRef || prev.HeadSHA != next.HeadSHA || prev.FixSHA != next.FixSHA ||
			!sameReviewVerdict(prev.Verdict, next.Verdict) || len(prev.Effects) != len(next.Effects) {
			return errors.New("the preserved fix evidence cannot change within the round")
		}
		if prev.Effects[len(prev.Effects)-1].State == ReviewEffectPending && next.Effects[len(next.Effects)-1].State == ReviewEffectAbsent {
			return errors.New("a dispatched resume fix cannot become absent")
		}
	}
	return nil
}

func checkReviewResumeHandoffTransition(prev, next ReviewRecord) error {
	before, after := prev.ResumeHandoff, next.ResumeHandoff
	if before == nil && after == nil {
		return nil
	}
	if before != nil && (after == nil || before.EscalationCommentID != after.EscalationCommentID || before.LabelEventID != after.LabelEventID) {
		return errors.New("resume handoff binding cannot change")
	}
	if after.LegacyFix != nil {
		if before == nil || before.LegacyFix == nil || *before.LegacyFix != *after.LegacyFix {
			return errors.New("legacy resume handoff evidence cannot be introduced or changed")
		}
	} else if before != nil && before.LegacyFix != nil {
		return errors.New("legacy resume handoff evidence cannot be dropped")
	}
	if before != nil && before.LandedFix != nil {
		if after.LandedFix == nil || *before.LandedFix != *after.LandedFix ||
			prev.Round != next.Round || prev.HeadSHA != next.HeadSHA || prev.MaxRounds != next.MaxRounds ||
			prev.Phase == ReviewPhaseVerdict && (next.Phase != ReviewPhaseVerdict || !sameReviewVerdict(prev.Verdict, next.Verdict)) {
			return errors.New("landed resume fix evidence and saved verdict cannot change")
		}
		if next.HasLegacyApprovalIntent() || next.HasRecordedHandoffApprovalIntent() {
			switch {
			case prev.Phase == ReviewPhaseReview && next.Effects[0].State == ReviewEffectAbsent:
			case (prev.HasLegacyApprovalIntent() || prev.HasRecordedHandoffApprovalIntent()) &&
				(prev.Effects[0].State != ReviewEffectPending || next.Effects[0].State != ReviewEffectAbsent):
			default:
				return errors.New("a held approval intent must start with the verdict and cannot become absent again")
			}
		}
		return nil
	}
	if after.LandedFix != nil {
		landed := after.LandedFix
		if before == nil || prev.Phase != ReviewPhasePush || next.Phase != ReviewPhaseReview ||
			next.Round != prev.Round+1 || next.MaxRounds != prev.MaxRounds ||
			landed.ReviewedSHA != prev.HeadSHA || landed.FixSHA != prev.FixSHA {
			return errors.New("landed resume fix must advance the bound push to the next review")
		}
		if after.LegacyFix == nil {
			n := len(prev.Effects)
			if !prev.ReconciliationCandidate() || !next.ReconciliationCandidate() ||
				landed.ReviewCommentID != prev.Effects[n-4].CommentID || landed.EscalationReason != prev.Escalation.Reason ||
				prev.Effects[n-1].Key != "push:"+prev.HeadSHA+":"+prev.FixSHA ||
				(n > 4) != (next.PreviousRepairedFix != nil) {
				return errors.New("landed resume fix must carry the bound push and its repair evidence into the next review")
			}
			if landed.Preserved && (n != 4 || prev.PreservedFixRef == "" || prev.Effects[n-1] != resumeFixEffect(prev, ReviewEffectConfirmed)) {
				return errors.New("record-backed publication needs the exact confirmed preserved push without repairs")
			}
		} else if landed.Preserved && (prev.PreservedFixRef == "" || prev.Effects[0] != resumeFixEffect(prev, ReviewEffectConfirmed)) {
			return errors.New("landed legacy fix publication needs the confirmed preserved push")
		}
		return nil
	}
	if after.LegacyFix != nil {
		progresses := prev.Phase == ReviewPhaseFix && next.Phase == ReviewPhasePush ||
			prev.PreservedFixRef != "" && next.PreservedFixRef == prev.PreservedFixRef
		if !progresses ||
			prev.HeadSHA != next.HeadSHA || prev.Round != next.Round || prev.MaxRounds != next.MaxRounds ||
			!sameReviewVerdict(prev.Verdict, next.Verdict) {
			return errors.New("a legacy resume fix can only advance to its exact push")
		}
		return nil
	}
	if next.Phase == ReviewPhaseReview || next.Phase == ReviewPhaseVerdict {
		return checkBoundReviewerStopTransition(prev, next)
	}
	if before != nil && (prev.Phase == ReviewPhaseReview || prev.Phase == ReviewPhaseVerdict) {
		return errors.New("a bound reviewer stop can only record its local verdict")
	}
	if prev.HeadSHA != next.HeadSHA || prev.Round != next.Round || prev.MaxRounds != next.MaxRounds ||
		!sameReviewVerdict(prev.Verdict, next.Verdict) {
		return errors.New("resume handoff must keep the original head, round, budget and verdict")
	}
	if before == nil {
		if next.Phase != ReviewPhaseFix || prev.Phase != ReviewPhaseVerdict && prev.Phase != ReviewPhaseFix ||
			prev.Escalation == nil || !prev.ReconciliationCandidate() || !next.ReconciliationCandidate() ||
			!slices.Equal(prev.Effects, next.Effects) {
			return errors.New("resume handoff can only be adopted at the start of the recorded fix")
		}
	} else if prev.Phase == ReviewPhaseFix && next.Phase == ReviewPhasePush && next.PreservedFixRef == "" &&
		next.Effects[len(next.Effects)-1].State != ReviewEffectPending {
		return errors.New("a new resume fix push starts pending")
	}
	return nil
}

func sameReviewVerdict(a, b *ReviewVerdict) bool {
	return a != nil && b != nil && a.Verdict == b.Verdict && a.Provider == b.Provider &&
		a.BaseSHA == b.BaseSHA && a.Model == b.Model && a.Summary == b.Summary && slices.Equal(a.Findings, b.Findings)
}

func cloneReviewRecord(rec ReviewRecord) ReviewRecord {
	if rec.Verdict != nil {
		v := *rec.Verdict
		v.Findings = append([]ReviewFinding(nil), v.Findings...)
		rec.Verdict = &v
	}
	rec.Effects = append([]ReviewEffect(nil), rec.Effects...)
	rec.ResumeFixes = append([]ReviewResumeFix(nil), rec.ResumeFixes...)
	if rec.PreviousRepairedFix != nil {
		p := *rec.PreviousRepairedFix
		p.Effects = slices.Clone(p.Effects)
		rec.PreviousRepairedFix = &p
	}
	if rec.Escalation != nil {
		e := *rec.Escalation
		rec.Escalation = &e
	}
	if rec.ResumeHandoff != nil {
		b := *rec.ResumeHandoff
		if b.LegacyFix != nil {
			fix := *b.LegacyFix
			b.LegacyFix = &fix
		}
		if b.LandedFix != nil {
			fix := *b.LandedFix
			b.LandedFix = &fix
		}
		rec.ResumeHandoff = &b
	}
	if rec.LegacyPromotion != nil {
		p := *rec.LegacyPromotion
		if p.ReadyAt != nil {
			at := *p.ReadyAt
			p.ReadyAt = &at
		}
		rec.LegacyPromotion = &p
	}
	if rec.UnheldReadyAt != nil {
		at := *rec.UnheldReadyAt
		rec.UnheldReadyAt = &at
	}
	return rec
}

func validReviewSHA(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// validReviewText accepts valid UTF-8 without control characters.
func validReviewText(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, c := range s {
		if c < 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}

func validReviewBranch(s string) bool {
	return s != "" && len(s) <= maxReviewBranchBytes && validReviewText(s)
}

// validReviewToken accepts printable ASCII without spaces, or nothing.
func validReviewToken(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] <= 0x20 || s[i] >= 0x7f {
			return false
		}
	}
	return true
}

// validReviewKey accepts a non-empty marker of letters, digits and
// ._:/@#=+- only.
func validReviewKey(s string) bool {
	if s == "" || len(s) > MaxReviewKeyBytes {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.IndexByte("._:/@#=+-", c) >= 0:
		default:
			return false
		}
	}
	return true
}

// syncDir flushes a directory so a completed rename or removal survives power
// loss. It is best effort: some platforms cannot sync directories.
func syncDir(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	_ = d.Sync()
	_ = d.Close()
}
