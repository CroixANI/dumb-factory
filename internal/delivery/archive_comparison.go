package delivery

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"

	"dumb-factory/internal/gitobject"
	"dumb-factory/internal/openspec"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
)

const (
	comparisonMissingCommit    = "missing-commit"
	comparisonCheckoutMismatch = "checkout-mismatch"
	comparisonParentMismatch   = "parent-mismatch"
	comparisonPlanIdentity     = "plan-identity"
	comparisonCanceled         = "canceled"
	comparisonDrain            = "drain"
	comparisonDeadline         = "deadline"
	comparisonWorkLimit        = "work-limit"
	comparisonObjectMissing    = "object-unavailable"
	comparisonReadFailed       = "read-failed"
	comparisonFailed           = "comparison-failed"
	comparisonPanic            = "panic"
)

var comparisonDiagnosticCodes = map[openspec.Code]struct{}{
	openspec.CodeEncoding: {}, openspec.CodeLineEnding: {}, openspec.CodeUnclosedFence: {},
	openspec.CodeHeadingSyntax: {}, openspec.CodeTitle: {}, openspec.CodeDuplicateSection: {},
	openspec.CodeMissingSection: {}, openspec.CodeEmptyPurpose: {}, openspec.CodeDeltaHeading: {},
	openspec.CodeMisplacedHeading: {}, openspec.CodeUnexpectedContent: {}, openspec.CodeEmptyName: {},
	openspec.CodeDuplicateRequirement: {}, openspec.CodeEmptyRequirements: {}, openspec.CodeMissingScenario: {},
	openspec.CodeUnknownSection: {}, openspec.CodeEmptyDelta: {}, openspec.CodeMalformedRename: {},
	openspec.CodeCapabilityName: {}, openspec.CodeOperationConflict: {}, openspec.CodeMissingTarget: {},
	openspec.CodeRenameCollision: {}, openspec.CodeDuplicateAddition: {}, openspec.CodePurposeMismatch: {},
	openspec.CodeRevision: {}, openspec.CodeDate: {}, openspec.CodeChangeName: {},
	openspec.CodeUnavailable: {}, openspec.CodeInconsistent: {}, openspec.CodeDuplicateRecord: {},
	openspec.CodeDuplicateEntry: {}, openspec.CodeCaseAlias: {}, openspec.CodeUnsafePath: {},
	openspec.CodeUnsafeMode: {}, openspec.CodePathConflict: {}, openspec.CodeDestinationExists: {},
	openspec.CodeEmptyTree: {}, openspec.CodeAbsentChange: {}, openspec.CodeUncheckedTask: {},
	openspec.CodeMissingDelta: {}, openspec.CodeOverlappingChanges: {}, openspec.CodeCompetingCreation: {},
	openspec.CodeIdenticalSpec: {}, openspec.CodeWorkLimit: {}, openspec.CodeEditBudget: {},
	openspec.CodeDuplicateEdit: {}, openspec.CodeUnexpectedEdit: {}, openspec.CodeMoveMismatch: {},
	openspec.CodeStaleContent: {},
}

type archivePlanComparer struct {
	collect func(context.Context, string, gitobject.ArchiveSnapshotRequest) (openspec.Snapshot, error)
	plan    func(openspec.Snapshot) openspec.Result
	compare func(context.Context, string, gitobject.ArchiveComparisonRequest) (gitobject.ArchiveComparison, error)
	budget  time.Duration
}

func productionArchivePlanComparer() *archivePlanComparer {
	return &archivePlanComparer{
		collect: gitobject.CollectArchiveSnapshot,
		plan:    openspec.PlanArchive,
		compare: gitobject.CompareArchivePlan,
	}
}

type comparisonTarget struct {
	milestone int
	feature   int
}

type archiveComparisonInput struct {
	repository   string
	target       comparisonTarget
	attempt      archiveAttempt
	checkoutHead string
}

func (in archiveComparisonInput) outcome(outcome string, reasons ...string) store.ArchiveComparison {
	return store.ArchiveComparison{
		Outcome:         outcome,
		MilestoneNumber: in.target.milestone,
		FeatureNumber:   in.target.feature,
		BaseSHA:         in.attempt.baseSHA,
		ArchiveSHA:      in.attempt.committedSHA,
		Resumed:         in.attempt.resumed,
		Reasons:         boundedReasons(reasons),
	}
}

func (a *archiveRunner) observeArchivePlan(ctx context.Context, logger *slog.Logger, target comparisonTarget, attempt archiveAttempt, checkoutHead string) {
	if a.cfg == nil || !a.cfg.CompareArchivePlans {
		return
	}
	comparer := a.comparer
	if comparer == nil {
		comparer = productionArchivePlanComparer()
	}
	result := comparer.observe(ctx, archiveComparisonInput{
		repository: a.repoRoot, target: target, attempt: attempt, checkoutHead: checkoutHead,
	})
	logger.Info("archive plan comparison",
		"outcome", result.Outcome,
		"differences", result.Differences,
		"missing", result.Missing,
		"unexpected", result.Unexpected,
		"content", result.Content,
		"mode", result.Mode,
		"reasons", result.Reasons,
		"resumed", result.Resumed,
		"base", result.BaseSHA,
		"archive", result.ArchiveSHA,
	)
	traceFrom(ctx).archiveComparison(result)
}

func (c *archivePlanComparer) observe(parent context.Context, in archiveComparisonInput) (result store.ArchiveComparison) {
	defer func() {
		if recover() != nil {
			result = in.outcome(store.ArchiveComparisonUnavailable, comparisonPanic)
		}
	}()
	if !in.attempt.hasCommit() {
		return in.outcome(store.ArchiveComparisonSkipped, comparisonMissingCommit)
	}
	if !strings.EqualFold(in.checkoutHead, in.attempt.committedSHA) {
		return in.outcome(store.ArchiveComparisonSkipped, comparisonCheckoutMismatch)
	}
	if reason := comparisonStopReason(parent, parent); reason != "" {
		return in.outcome(store.ArchiveComparisonUnavailable, reason)
	}
	wait, stopWait := shutdown.WaitContext(parent)
	defer stopWait()
	budget := c.budget
	if budget <= 0 || budget > gitobject.MaxReadDuration {
		budget = gitobject.MaxReadDuration
	}
	ctx, cancel := context.WithTimeout(wait, budget)
	defer cancel()

	snapshot, err := c.collect(ctx, in.repository, gitobject.ArchiveSnapshotRequest{
		Commit: in.attempt.baseSHA, Date: in.attempt.assignment.date, Changes: slices.Clone(in.attempt.assignment.changes),
	})
	if err != nil {
		return in.failure(parent, ctx, err)
	}
	planned := c.plan(snapshot)
	if reason := comparisonStopReason(parent, ctx); reason != "" {
		return in.outcome(store.ArchiveComparisonUnavailable, reason)
	}
	plan, ok := planned.Plan()
	if !ok {
		return in.rejected(planned)
	}
	comparison, err := c.compare(ctx, in.repository, gitobject.ArchiveComparisonRequest{
		Base: in.attempt.baseSHA, Commit: in.attempt.committedSHA, Plan: plan,
	})
	if err != nil {
		return in.failure(parent, ctx, err)
	}
	if comparison.Match() {
		return in.outcome(store.ArchiveComparisonMatch)
	}
	result = in.outcome(store.ArchiveComparisonMismatch)
	result.Differences = comparison.Differences
	result.Missing = comparison.Missing
	result.Unexpected = comparison.Unexpected
	result.Content = comparison.Content
	result.Mode = comparison.Mode
	return result
}

func comparisonStopReason(parent, ctx context.Context) string {
	switch {
	case parent.Err() != nil:
		return comparisonCanceled
	case shutdown.SchedulingStopped(parent):
		return comparisonDrain
	case ctx.Err() != nil:
		return comparisonDeadline
	}
	return ""
}

func (in archiveComparisonInput) failure(parent, ctx context.Context, err error) store.ArchiveComparison {
	if reason := comparisonStopReason(parent, ctx); reason != "" {
		return in.outcome(store.ArchiveComparisonUnavailable, reason)
	}
	switch {
	case errors.Is(err, gitobject.ErrParentMismatch):
		return in.outcome(store.ArchiveComparisonSkipped, comparisonParentMismatch)
	case errors.Is(err, gitobject.ErrPlanIdentity):
		return in.outcome(store.ArchiveComparisonSkipped, comparisonPlanIdentity)
	}
	return in.outcome(store.ArchiveComparisonUnavailable, comparisonErrorReason(err))
}

func comparisonErrorReason(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return comparisonCanceled
	case errors.Is(err, context.DeadlineExceeded):
		return comparisonDeadline
	case errors.Is(err, gitobject.ErrLimit):
		return comparisonWorkLimit
	case errors.Is(err, gitobject.ErrUnavailable):
		return comparisonObjectMissing
	case errors.Is(err, gitobject.ErrReadFailed):
		return comparisonReadFailed
	}
	return comparisonFailed
}

func (in archiveComparisonInput) rejected(result openspec.Result) store.ArchiveComparison {
	outcome := store.ArchiveComparisonUnsupported
	if result.Outcome() == openspec.OutcomeInvalid {
		outcome = store.ArchiveComparisonInvalid
	}
	var reasons []string
	for _, diagnostic := range result.Diagnostics() {
		if _, allowed := comparisonDiagnosticCodes[diagnostic.Code]; allowed && diagnostic.Blocking() {
			reasons = append(reasons, string(diagnostic.Code))
		}
	}
	return in.outcome(outcome, reasons...)
}

func boundedReasons(reasons []string) []string {
	if len(reasons) == 0 {
		return nil
	}
	bounded := slices.Clone(reasons)
	slices.Sort(bounded)
	bounded = slices.Compact(bounded)
	if len(bounded) > store.MaxArchiveComparisonReasons {
		bounded = bounded[:store.MaxArchiveComparisonReasons]
	}
	return bounded
}

func (tr *runTrace) archiveComparison(result store.ArchiveComparison) {
	if tr == nil {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.finished || tr.sum.ArchiveComparison != nil {
		return
	}
	tr.sum.ArchiveComparison = &result
	tr.send(nil)
}
