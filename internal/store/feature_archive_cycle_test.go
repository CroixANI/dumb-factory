package store

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"
)

func featureArchiveRun(feature int, changes ...string) RunSummary {
	return RunSummary{Kind: KindArchive, BlueprintID: BlueprintArchive, FeatureNumber: feature,
		Branch: featureArchiveBranchPrefix + strconv.Itoa(feature), ArchiveChanges: changes, Stage: StagePreparingWorktree}
}

func TestCycleFeatureArchiveStaysSeparateFromIssueAndMilestone(t *testing.T) {
	h := newCycleHarness(t)
	issue := h.begin(issueRun(7))
	h.finish(issue, StatusFailed, StageFailed, "failed")
	milestone := h.begin(archiveRun(7, "alpha"))
	h.finish(milestone, StatusFailed, StageFailed, "archive failed")
	feature := h.begin(featureArchiveRun(7, "alpha"))
	h.finish(feature, StatusFailed, StageFailed, "feature archive failed")

	issueCycle, milestoneCycle, featureCycle := h.read(issue.RunID).CycleID, h.read(milestone.RunID).CycleID, h.read(feature.RunID).CycleID
	if issueCycle == "" || milestoneCycle == "" || featureCycle == "" ||
		issueCycle == featureCycle || milestoneCycle == featureCycle || issueCycle == milestoneCycle {
		t.Fatalf("cycles = issue %q, milestone %q, feature %q; want three separate cycles", issueCycle, milestoneCycle, featureCycle)
	}

	nextMilestone := h.begin(archiveRun(7))
	h.finish(nextMilestone, StatusFailed, StageFailed, "archive failed")
	checkCycle(t, h.read(nextMilestone.RunID), milestoneCycle, 2)
	nextFeature := h.begin(featureArchiveRun(7))
	h.finish(nextFeature, StatusFailed, StageFailed, "feature archive failed")
	got := h.read(nextFeature.RunID)
	checkCycle(t, got, featureCycle, 2)
	if got.FeatureNumber != 7 || got.MilestoneNumber != 0 {
		t.Errorf("feature run identity = feature %d milestone %d", got.FeatureNumber, got.MilestoneNumber)
	}
}

func TestCycleFeatureArchiveSurvivesRestartAndSettlesMerge(t *testing.T) {
	h := newCycleHarness(t)
	interrupted := h.begin(featureArchiveRun(9, "alpha"))
	interrupted.Steps = []Step{identityStep("archive", 1, 0, "quota")}
	h.update(interrupted)
	h.restart()
	cycle := h.read(interrupted.RunID).CycleID
	if cycle == "" {
		t.Fatal("interrupted feature archive has no cycle")
	}

	published := h.begin(featureArchiveRun(9, "alpha"))
	published.PRURL = cyclePR2
	h.finish(published, StatusSucceeded, StageCompleted, SummaryReady)
	checkCycle(t, h.read(published.RunID), cycle, 2)
	waiting := waitOutcome(t, h.w, published.RunID, TaskWaiting)
	if waiting.FeatureNumber != 9 || waiting.MilestoneNumber != 0 || waiting.Kind != KindArchive || waiting.PRURL != cyclePR2 {
		t.Fatalf("waiting outcome = %+v, want the Feature archive cycle with its PR", waiting)
	}
	waitUnresolved(t, h.w, cycle, true)

	reused := h.begin(featureArchiveRun(9))
	reused.PRURL = cyclePR2
	h.finish(reused, StatusSucceeded, StageCompleted, SummaryReady)
	checkCycle(t, h.read(reused.RunID), cycle, 3)

	mergedAt := t0.Add(time.Hour)
	if !h.w.SettleCycle(cycle, DeliveryEvidence{Kind: DeliveryMerged, At: mergedAt, PRURL: cyclePR2}) {
		t.Fatal("settlement dropped")
	}
	merged := waitOutcome(t, h.w, reused.RunID, TaskSucceeded)
	waitUnresolved(t, h.w, cycle, false)
	if merged.Reason != DeliveryMerged || !merged.EffectiveAt.Equal(mergedAt) || merged.MilestoneNumber != 0 || merged.FeatureNumber != 9 {
		t.Errorf("merged outcome = %+v, want the same Feature archive cycle merged without a milestone", merged)
	}

	after := h.begin(featureArchiveRun(9, "beta"))
	h.finish(after, StatusFailed, StageFailed, "feature archive failed")
	if got := h.read(after.RunID).CycleID; got == "" || got == cycle {
		t.Errorf("run after the merged Feature archive joined %q", got)
	}
}

func TestCycleLegacyFeatureArchiveBranchJoinsNewRecord(t *testing.T) {
	h := newCycleHarness(t)
	closeWriter(t, h.w)
	writeLegacyRun(t, h.s, legacyArchive("legacy-feature", 0, "", featureArchiveBranchPrefix+"4", StatusFailed))
	writeLegacyRun(t, h.s, legacyArchive("legacy-milestone", time.Hour, "", archiveBranchPrefix+"4", StatusFailed))
	h.start()
	feature, milestone := h.w.cycles.cycleOf("legacy-feature"), h.w.cycles.cycleOf("legacy-milestone")
	if feature == "" || milestone == "" || feature == milestone {
		t.Fatalf("legacy cycles = feature %q milestone %q, want separate cycles", feature, milestone)
	}

	next := h.begin(featureArchiveRun(4, "alpha"))
	h.finish(next, StatusFailed, StageFailed, "feature archive failed")
	checkCycle(t, h.read(next.RunID), feature, 2)
	again := h.begin(archiveRun(4))
	h.finish(again, StatusFailed, StageFailed, "archive failed")
	checkCycle(t, h.read(again.RunID), milestone, 2)
}

func TestCycleFeatureArchivePRStaysWithItsTarget(t *testing.T) {
	h := newCycleHarness(t)
	feature := h.begin(featureArchiveRun(5, "alpha"))
	feature.PRURL = cyclePR3
	h.finish(feature, StatusSucceeded, StageCompleted, SummaryReady)
	cycle := h.read(feature.RunID).CycleID

	prOnly := h.begin(RunSummary{Kind: KindArchive, BlueprintID: BlueprintArchive, PRURL: cyclePR3})
	h.finish(prOnly, StatusFailed, StageFailed, "archive failed")
	checkCycle(t, h.read(prOnly.RunID), cycle, 2)

	milestone := h.begin(archiveRun(5))
	milestone.PRURL = cyclePR3
	h.finish(milestone, StatusFailed, StageFailed, "archive failed")
	if got := h.read(milestone.RunID).CycleID; got == cycle {
		t.Errorf("milestone archive run joined the Feature archive cycle %q through its PR", got)
	}
}

func TestFeatureNumberKeepsSchemaVersionOne(t *testing.T) {
	s, _ := openTest(t)
	written, err := s.StartRun(featureArchiveRun(11, "alpha"), t0)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.ReadSummary(written.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if got.FeatureNumber != 11 || got.MilestoneNumber != 0 || got.SchemaVersion != 1 {
		t.Errorf("round trip = feature %d milestone %d schema %d", got.FeatureNumber, got.MilestoneNumber, got.SchemaVersion)
	}
	data, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	previous, err := readWithPreviousReader(data)
	if err != nil || previous.Kind != KindArchive {
		t.Errorf("previous reader = %+v, %v", previous, err)
	}
	var legacy RunSummary
	if err := json.Unmarshal([]byte(identitySummaryJSON), &legacy); err != nil || legacy.FeatureNumber != 0 {
		t.Errorf("legacy summary feature = %d, %v", legacy.FeatureNumber, err)
	}
}

func TestNormalizeArchiveComparisonFeatureIdentity(t *testing.T) {
	feature := sampleArchiveComparison()
	feature.MilestoneNumber, feature.FeatureNumber = 0, 7
	if got, ok := NormalizeArchiveComparison(feature); !ok || got.FeatureNumber != 7 || got.MilestoneNumber != 0 {
		t.Errorf("feature comparison = %+v, %v", got, ok)
	}
	both := sampleArchiveComparison()
	both.FeatureNumber = 7
	if _, ok := NormalizeArchiveComparison(both); ok {
		t.Error("a comparison with both milestone and Feature identity was accepted")
	}
	negative := sampleArchiveComparison()
	negative.MilestoneNumber, negative.FeatureNumber = 0, -1
	if _, ok := NormalizeArchiveComparison(negative); ok {
		t.Error("a negative Feature number was accepted")
	}
}
