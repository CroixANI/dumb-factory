package delivery

import (
	"errors"
	"log/slog"
	"strings"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

// reviewCheckpoint writes the interim review records of one ordinary issue
// review. Two points are recorded: a verified round start, before the reviewer
// runs, and the validated verdict, after the head checks and before the
// comment. A confirmed Ready, merge or closure retires the record.
//
// Every record is marked Interim. Comments, pushes, labels and promotion are
// not tracked yet, so a record cannot tell a missing write from a completed
// one and never authorizes an automatic replay.
//
// Checkpointing never changes how a review ends. The first failure to persist
// logs one warning, which names the reason and never record content, and
// stops all further writes of the run. An existing record of the PR, readable
// or not, is left exactly as it is. Only a record this run created is retired.
//
// A reviewLoop runs on one goroutine, so a checkpoint needs no lock; loops of
// different PRs share only the store, which serializes per PR. A nil
// *reviewCheckpoint is valid and does nothing.
type reviewCheckpoint struct {
	records *store.ReviewRecords
	logger  *slog.Logger
	issue   int
	pr      int
	branch  string

	// rec is the last record this run saved. A zero Revision means this run
	// has created no record, so it owns none.
	rec      store.ReviewRecord
	disabled bool
	warned   bool
	// changed is set when a save found the record replaced by another writer.
	// The record is then not this run's to retire.
	changed bool
}

// newReviewCheckpoint returns the checkpoint of the review of prURL, or nil
// when there is no record store or the URL names no pull request.
func newReviewCheckpoint(records *store.ReviewRecords, issue int, prURL, branch string, logger *slog.Logger) *reviewCheckpoint {
	if records == nil {
		return nil
	}
	if logger == nil {
		logger = slog.Default()
	}
	repo, pr, err := github.ParsePRURL(prURL)
	if err != nil {
		logger.Warn("review checkpointing disabled for this run: the pull request number is unknown")
		return nil
	}
	// A PR number alone names nothing: another repository has its own PR 9.
	if !strings.EqualFold(repo, records.Repository()) {
		logger.Warn("review checkpointing disabled for this run: the pull request belongs to another repository than the records")
		return nil
	}
	return &reviewCheckpoint{records: records, logger: logger, issue: issue, pr: pr, branch: branch}
}

// roundStarted records that the reviewer is about to run on head at round.
// The caller has verified head against the local checkout and the published
// pull request. It is used again for a round repeated on a new head after a
// conflict repair; a call skipped or interrupted by a quota pause is not a new
// start.
func (c *reviewCheckpoint) roundStarted(round, maxRounds int, head string) {
	if c == nil || c.disabled {
		return
	}
	c.save(store.ReviewRecord{
		HeadSHA:   strings.ToLower(head),
		Round:     round,
		MaxRounds: maxRounds,
		Phase:     store.ReviewPhaseReview,
	})
}

// verdictReached records the validated verdict of the round for head. provider
// and model are the names the review comment shows.
func (c *reviewCheckpoint) verdictReached(round, maxRounds int, head, provider, model string, res *runner.ReviewResult) {
	if c == nil || c.disabled || res == nil {
		return
	}
	v := &store.ReviewVerdict{Verdict: res.Verdict, Provider: provider, Model: model, Summary: res.Summary}
	for _, f := range res.Comments {
		v.Findings = append(v.Findings, store.ReviewFinding{File: f.File, Line: f.Line, Severity: f.Severity, Comment: f.Comment})
	}
	c.save(store.ReviewRecord{
		HeadSHA:   strings.ToLower(head),
		Round:     round,
		MaxRounds: maxRounds,
		Phase:     store.ReviewPhaseVerdict,
		Verdict:   v,
	})
}

// finish retires the record this run created after a directly observed
// terminal outcome of the pull request: Ready, merged or closed. Every other
// outcome keeps the record. It still runs after checkpointing was disabled,
// because it only removes this run's own interim record: the stored record
// must still be the last revision this run saved, for the same issue and
// branch. A record that is already gone is retired, so there is nothing to do.
// One that changed or cannot be read stays for a person to inspect.
func (c *reviewCheckpoint) finish(outcome reviewOutcome) {
	if c == nil || c.rec.Revision == 0 || c.changed {
		return
	}
	var terminal store.ReviewOutcome
	switch outcome {
	case reviewApproved:
		terminal = store.ReviewOutcomeReady
	case reviewMerged:
		terminal = store.ReviewOutcomeMerged
	case reviewClosed:
		terminal = store.ReviewOutcomeClosed
	default:
		return
	}
	cur, err := c.records.Load(c.pr)
	if errors.Is(err, store.ErrReviewRecordMissing) {
		return
	}
	if err != nil || cur.Revision != c.rec.Revision || !cur.Interim || cur.Issue != c.rec.Issue || cur.Branch != c.rec.Branch {
		c.warn("the review record is not the one this run saved, or cannot be read, and stays in place", err)
		return
	}
	if err := c.records.Retire(c.pr, terminal); err != nil {
		c.warn("the interim review record could not be retired and stays in place", err)
	}
}

func (c *reviewCheckpoint) save(rec store.ReviewRecord) {
	rec.Repository = c.records.Repository()
	rec.Issue = c.issue
	rec.PR = c.pr
	rec.Branch = c.branch
	rec.Interim = true
	rec.Revision = c.rec.Revision
	saved, err := c.records.Save(rec)
	if err != nil {
		c.disabled = true
		c.changed = c.changed || (c.rec.Revision > 0 && errors.Is(err, store.ErrReviewRecordStale))
		c.warn("review checkpointing disabled for this run; the review continues without durable records", err)
		return
	}
	c.rec = saved
}

// warn logs the first failure of the run. The reason is fixed text: errors
// can quote paths or parts of a file, so they are classified, never printed.
// A nil err (a record that is not ours) has no classification.
func (c *reviewCheckpoint) warn(message string, err error) {
	if c.warned {
		return
	}
	c.warned = true
	c.logger.Warn(message, "pr", c.pr, "reason", c.reason(err))
}

func (c *reviewCheckpoint) reason(err error) string {
	switch {
	case err == nil:
		return "the stored record differs from the one this run saved"
	case errors.Is(err, store.ErrReviewRecordStale) && c.rec.Revision == 0:
		return "an earlier review record of this pull request exists and was left untouched"
	case errors.Is(err, store.ErrReviewRecordStale):
		return "the review record changed outside this run"
	case errors.Is(err, store.ErrReviewRecordCorrupt):
		return "the existing review record is corrupt and was left untouched"
	case errors.Is(err, store.ErrReviewRecordVersion):
		return "the existing review record has an unsupported schema version and was left untouched"
	case errors.Is(err, store.ErrReviewRecordIdentity):
		return "the existing review record belongs to another repository or pull request"
	case errors.Is(err, store.ErrReviewRecordUnsafe):
		return "a review record path is not a plain private file"
	case errors.Is(err, store.ErrReviewRecordTooLarge):
		return "the review record exceeds the size limit"
	case errors.Is(err, store.ErrReviewRecordLimit):
		return "the repository has too many review records"
	case errors.Is(err, store.ErrRepoNotOwned):
		return "the repository ownership lock is no longer held"
	case errors.Is(err, store.ErrReviewRecordInvalid):
		return "the review does not fit the record rules or bounds"
	}
	return "the record could not be read, written or removed"
}
