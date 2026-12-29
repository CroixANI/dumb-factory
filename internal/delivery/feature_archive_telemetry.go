package delivery

import (
	"context"
	"errors"
	"slices"
	"strings"

	"dumb-factory/internal/github"
	"dumb-factory/internal/store"
)

const (
	featureArchiveFailedSummary   = "feature archive failed"
	featureArchiveConflictSummary = "feature archive conflict needs a maintainer"
	featureArchiveNoPRSummary     = "feature archive returned no PR"
)

func (t *Telemetry) BeginFeatureArchive(feature int, changes []string) *ArchiveTrace {
	if t == nil || feature <= 0 {
		return nil
	}
	names := slices.Clone(changes)
	slices.Sort(names)
	names = slices.Compact(names)
	tr := t.begin(store.BlueprintArchive, store.RunSummary{
		Kind:           store.KindArchive,
		FeatureNumber:  feature,
		Branch:         github.FeatureArchiveBranchName(feature),
		ArchiveChange:  strings.Join(names, ","),
		ArchiveChanges: names,
	})
	if tr == nil {
		return nil
	}
	return &ArchiveTrace{tr: tr}
}

func (a *ArchiveTrace) FinishFeature(pub FeatureArchivePublication, err error) {
	if a == nil {
		return
	}
	tr := a.tr
	switch {
	case err == nil && pub.URL != "":
		tr.published(pub.URL, "")
		tr.milestone(store.MilestonePublished, pub.URL, pub.Head)
		tr.milestone(store.MilestoneReady, pub.URL, pub.Head)
		tr.finish(store.StatusSucceeded, store.StageCompleted, store.SummaryReady)
	case errors.Is(err, context.Canceled):
		tr.finishStopped()
	case errors.Is(err, ErrFeatureArchiveConflict):
		tr.finish(store.StatusEscalated, store.StageEscalated, featureArchiveConflictSummary)
	case err != nil:
		tr.finish(store.StatusFailed, store.StageFailed, featureArchiveFailedSummary)
	default:
		tr.finish(store.StatusFailed, store.StageFailed, featureArchiveNoPRSummary)
	}
}
