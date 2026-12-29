package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/gitobject"
	"dumb-factory/internal/openspec"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
)

const comparisonDate = "2026-12-29"

type comparisonCalls struct {
	collects, plans, compares atomic.Int32
}

func (c *comparisonCalls) reads() int {
	return int(c.collects.Load() + c.compares.Load())
}

func comparedAttempt() archiveAttempt {
	return archiveAttempt{
		assignment:   archiveAssignment{date: comparisonDate, changes: []string{"demo"}},
		resumed:      true,
		baseSHA:      publishedSHA(1),
		committedSHA: publishedSHA(2),
	}
}

func plannedResult(edits ...openspec.Edit) openspec.Result {
	return openspec.Planned(openspec.NewPlan(publishedSHA(1), comparisonDate, edits, nil))
}

func fakeComparer(calls *comparisonCalls, result openspec.Result, comparison gitobject.ArchiveComparison, compareErr error) *archivePlanComparer {
	return &archivePlanComparer{
		collect: func(_ context.Context, _ string, request gitobject.ArchiveSnapshotRequest) (openspec.Snapshot, error) {
			calls.collects.Add(1)
			return openspec.NewSnapshot(openspec.SnapshotInput{Revision: request.Commit, Date: request.Date, Changes: request.Changes}), nil
		},
		plan: func(openspec.Snapshot) openspec.Result {
			calls.plans.Add(1)
			return result
		},
		compare: func(context.Context, string, gitobject.ArchiveComparisonRequest) (gitobject.ArchiveComparison, error) {
			calls.compares.Add(1)
			return comparison, compareErr
		},
	}
}

func comparisonInput(attempt archiveAttempt) archiveComparisonInput {
	return archiveComparisonInput{repository: "repo", target: comparisonTarget{milestone: 5}, attempt: attempt, checkoutHead: strings.ToUpper(attempt.committedSHA)}
}

func wantComparison(outcome string, reasons ...string) store.ArchiveComparison {
	attempt := comparedAttempt()
	c := store.ArchiveComparison{Outcome: outcome, MilestoneNumber: 5, BaseSHA: attempt.baseSHA, ArchiveSHA: attempt.committedSHA, Resumed: true}
	if len(reasons) > 0 {
		c.Reasons = reasons
	}
	return c
}

func TestArchiveComparisonOutcomes(t *testing.T) {
	mismatch := gitobject.ArchiveComparison{Differences: 3, Missing: 1, Unexpected: 1, Content: 1, Mode: 1}
	wantMismatch := wantComparison(store.ArchiveComparisonMismatch)
	wantMismatch.Differences, wantMismatch.Missing, wantMismatch.Unexpected, wantMismatch.Content, wantMismatch.Mode = 3, 1, 1, 1, 1
	edit := openspec.Edit{Path: "openspec/changes/demo/tasks.md", Before: &openspec.Content{Mode: openspec.ModeRegular, Bytes: []byte("x")}}
	for _, tc := range []struct {
		name       string
		result     openspec.Result
		comparison gitobject.ArchiveComparison
		err        error
		want       store.ArchiveComparison
		compares   int32
	}{
		{name: "exact match", result: plannedResult(edit), want: wantComparison(store.ArchiveComparisonMatch), compares: 1},
		{name: "no work", result: plannedResult(), want: wantComparison(store.ArchiveComparisonMatch), compares: 1},
		{name: "mismatch", result: plannedResult(edit), comparison: mismatch, want: wantMismatch, compares: 1},
		{name: "parent mismatch", result: plannedResult(edit),
			err:  fmt.Errorf("%w: %w: 2 parents", gitobject.ErrReadFailed, gitobject.ErrParentMismatch),
			want: wantComparison(store.ArchiveComparisonSkipped, comparisonParentMismatch), compares: 1},
		{name: "plan identity", result: plannedResult(edit), err: gitobject.ErrPlanIdentity,
			want: wantComparison(store.ArchiveComparisonSkipped, comparisonPlanIdentity), compares: 1},
		{name: "work limit", result: plannedResult(edit), err: fmt.Errorf("%w: openspec/changes/secret", gitobject.ErrLimit),
			want: wantComparison(store.ArchiveComparisonUnavailable, comparisonWorkLimit), compares: 1},
		{name: "unavailable object", result: plannedResult(edit), err: gitobject.ErrUnavailable,
			want: wantComparison(store.ArchiveComparisonUnavailable, comparisonObjectMissing), compares: 1},
		{name: "read failure", result: plannedResult(edit), err: fmt.Errorf("%w: fatal: secret", gitobject.ErrReadFailed),
			want: wantComparison(store.ArchiveComparisonUnavailable, comparisonReadFailed), compares: 1},
		{name: "unknown failure", result: plannedResult(edit), err: errors.New("raw detail openspec/changes/secret"),
			want: wantComparison(store.ArchiveComparisonUnavailable, comparisonFailed), compares: 1},
		{name: "unsupported", result: openspec.Rejected([]openspec.Diagnostic{
			{Class: openspec.ClassUnsupported, Code: openspec.CodeUncheckedTask, Path: "openspec/changes/secret/tasks.md", Line: 4, Detail: "token=abc"},
			{Class: openspec.ClassUnsupported, Code: openspec.CodeUncheckedTask, Path: "openspec/changes/other/tasks.md"},
			{Class: openspec.ClassUnsupported, Code: "Raw Path openspec/changes/secret"},
			{Class: openspec.ClassNotice, Code: openspec.CodeIdenticalSpec},
		}), want: wantComparison(store.ArchiveComparisonUnsupported, string(openspec.CodeUncheckedTask))},
		{name: "invalid", result: openspec.Rejected([]openspec.Diagnostic{
			{Class: openspec.ClassInvalid, Code: openspec.CodeEncoding, Detail: "secret bytes"},
			{Class: openspec.ClassUnsupported, Code: openspec.CodeWorkLimit},
		}), want: wantComparison(store.ArchiveComparisonInvalid, string(openspec.CodeEncoding), string(openspec.CodeWorkLimit))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls comparisonCalls
			got := fakeComparer(&calls, tc.result, tc.comparison, tc.err).observe(context.Background(), comparisonInput(comparedAttempt()))
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("comparison = %+v, want %+v", got, tc.want)
			}
			if calls.collects.Load() != 1 || calls.plans.Load() != 1 || calls.compares.Load() != tc.compares {
				t.Fatalf("calls collect=%d plan=%d compare=%d", calls.collects.Load(), calls.plans.Load(), calls.compares.Load())
			}
			if _, ok := store.NormalizeArchiveComparison(got); !ok {
				t.Fatalf("outcome %+v is not a valid stored comparison", got)
			}
		})
	}
}

func TestArchiveComparisonSkipsUnboundAttempts(t *testing.T) {
	noCommit := comparedAttempt()
	noCommit.committedSHA = ""
	sameHead := comparedAttempt()
	sameHead.committedSHA = sameHead.baseSHA
	for _, tc := range []struct {
		name  string
		input archiveComparisonInput
		want  string
	}{
		{"missing commit", comparisonInput(noCommit), comparisonMissingCommit},
		{"no new commit", comparisonInput(sameHead), comparisonMissingCommit},
		{"checkout mismatch", archiveComparisonInput{target: comparisonTarget{milestone: 5}, attempt: comparedAttempt(), checkoutHead: publishedSHA(3)}, comparisonCheckoutMismatch},
		{"unknown checkout head", archiveComparisonInput{target: comparisonTarget{milestone: 5}, attempt: comparedAttempt()}, comparisonCheckoutMismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls comparisonCalls
			got := fakeComparer(&calls, plannedResult(), gitobject.ArchiveComparison{}, nil).observe(context.Background(), tc.input)
			if got.Outcome != store.ArchiveComparisonSkipped || !reflect.DeepEqual(got.Reasons, []string{tc.want}) {
				t.Fatalf("comparison = %+v, want skipped with %s", got, tc.want)
			}
			if calls.reads() != 0 || calls.plans.Load() != 0 {
				t.Fatalf("unbound attempt read %d objects and planned %d times", calls.reads(), calls.plans.Load())
			}
		})
	}
}

func TestArchiveComparisonStopsOnCancellationAndDrain(t *testing.T) {
	t.Run("canceled before reads", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		var calls comparisonCalls
		got := fakeComparer(&calls, plannedResult(), gitobject.ArchiveComparison{}, nil).observe(ctx, comparisonInput(comparedAttempt()))
		if !reflect.DeepEqual(got, wantComparison(store.ArchiveComparisonUnavailable, comparisonCanceled)) || calls.reads() != 0 {
			t.Fatalf("comparison = %+v after %d reads", got, calls.reads())
		}
	})
	t.Run("drained before reads", func(t *testing.T) {
		c := shutdown.New(context.Background())
		defer c.Force()
		c.Stop()
		var calls comparisonCalls
		got := fakeComparer(&calls, plannedResult(), gitobject.ArchiveComparison{}, nil).observe(c.Execution(), comparisonInput(comparedAttempt()))
		if !reflect.DeepEqual(got, wantComparison(store.ArchiveComparisonUnavailable, comparisonDrain)) || calls.reads() != 0 {
			t.Fatalf("comparison = %+v after %d reads", got, calls.reads())
		}
	})
	t.Run("canceled during collection", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var calls comparisonCalls
		comparer := fakeComparer(&calls, plannedResult(), gitobject.ArchiveComparison{}, nil)
		comparer.collect = func(ctx context.Context, _ string, _ gitobject.ArchiveSnapshotRequest) (openspec.Snapshot, error) {
			cancel()
			<-ctx.Done()
			return openspec.Snapshot{}, fmt.Errorf("%w: %w", gitobject.ErrReadFailed, ctx.Err())
		}
		got := comparer.observe(ctx, comparisonInput(comparedAttempt()))
		if !reflect.DeepEqual(got, wantComparison(store.ArchiveComparisonUnavailable, comparisonCanceled)) || calls.plans.Load() != 0 {
			t.Fatalf("comparison = %+v after %d plans", got, calls.plans.Load())
		}
	})
	t.Run("drained during comparison", func(t *testing.T) {
		c := shutdown.New(context.Background())
		defer c.Force()
		var calls comparisonCalls
		comparer := fakeComparer(&calls, plannedResult(), gitobject.ArchiveComparison{}, nil)
		comparer.compare = func(ctx context.Context, _ string, _ gitobject.ArchiveComparisonRequest) (gitobject.ArchiveComparison, error) {
			c.Stop()
			<-ctx.Done()
			return gitobject.ArchiveComparison{}, ctx.Err()
		}
		got := comparer.observe(c.Execution(), comparisonInput(comparedAttempt()))
		if !reflect.DeepEqual(got, wantComparison(store.ArchiveComparisonUnavailable, comparisonDrain)) {
			t.Fatalf("comparison = %+v", got)
		}
	})
	t.Run("deadline while planning", func(t *testing.T) {
		var calls comparisonCalls
		var collected context.Context
		comparer := fakeComparer(&calls, plannedResult(), gitobject.ArchiveComparison{}, nil)
		comparer.budget = time.Millisecond
		comparer.collect = func(ctx context.Context, _ string, _ gitobject.ArchiveSnapshotRequest) (openspec.Snapshot, error) {
			collected = ctx
			return openspec.Snapshot{}, nil
		}
		comparer.plan = func(openspec.Snapshot) openspec.Result {
			<-collected.Done()
			return plannedResult()
		}
		got := comparer.observe(context.Background(), comparisonInput(comparedAttempt()))
		if !reflect.DeepEqual(got, wantComparison(store.ArchiveComparisonUnavailable, comparisonDeadline)) || calls.compares.Load() != 0 {
			t.Fatalf("comparison = %+v after %d comparisons", got, calls.compares.Load())
		}
	})
}

func TestArchiveComparisonContainsPanics(t *testing.T) {
	for _, stage := range []string{"collect", "plan", "compare"} {
		t.Run(stage, func(t *testing.T) {
			var calls comparisonCalls
			comparer := fakeComparer(&calls, plannedResult(), gitobject.ArchiveComparison{}, nil)
			switch stage {
			case "collect":
				comparer.collect = func(context.Context, string, gitobject.ArchiveSnapshotRequest) (openspec.Snapshot, error) {
					panic("openspec/changes/secret")
				}
			case "plan":
				comparer.plan = func(openspec.Snapshot) openspec.Result { panic("openspec/changes/secret") }
			case "compare":
				comparer.compare = func(context.Context, string, gitobject.ArchiveComparisonRequest) (gitobject.ArchiveComparison, error) {
					panic("openspec/changes/secret")
				}
			}
			got := comparer.observe(context.Background(), comparisonInput(comparedAttempt()))
			if !reflect.DeepEqual(got, wantComparison(store.ArchiveComparisonUnavailable, comparisonPanic)) {
				t.Fatalf("comparison = %+v", got)
			}
		})
	}
}

func TestArchiveComparisonDisabledReadsNothing(t *testing.T) {
	env := startTeleEnv(t, 1, nil)
	tr := env.tele.BeginArchive(completeMilestone(), []string{"demo"})
	var calls comparisonCalls
	a := &archiveRunner{cfg: &config.Config{Repo: "o/r", AutoArchiveOpenSpec: true}, repoRoot: "repo",
		comparer: fakeComparer(&calls, plannedResult(), gitobject.ArchiveComparison{}, nil)}
	attempt := comparedAttempt()
	a.observeArchivePlan(tr.Context(context.Background()), discardLogger(), comparisonTarget{milestone: 5}, attempt, attempt.committedSHA)
	tr.Finish(PRMerged, nil)
	if calls.reads() != 0 || calls.plans.Load() != 0 {
		t.Fatalf("disabled comparison read %d objects and planned %d times", calls.reads(), calls.plans.Load())
	}
	runs := env.runs()
	if len(runs) != 1 || runs[0].ArchiveComparison != nil {
		t.Fatalf("runs = %+v, want one archive run without a comparison", runs)
	}
}

func TestArchiveComparisonPersistsOneRedactedOutcome(t *testing.T) {
	env := startTeleEnv(t, 1, nil)
	tr := env.tele.BeginArchive(completeMilestone(), []string{"demo"})
	var calls comparisonCalls
	rejected := openspec.Rejected([]openspec.Diagnostic{
		{Class: openspec.ClassUnsupported, Code: openspec.CodeUncheckedTask, Path: "openspec/changes/secret-change/tasks.md", Detail: "private detail"},
	})
	a := &archiveRunner{cfg: &config.Config{Repo: "o/r", AutoArchiveOpenSpec: true, CompareArchivePlans: true}, repoRoot: "repo",
		comparer: fakeComparer(&calls, rejected, gitobject.ArchiveComparison{}, nil)}
	attempt := comparedAttempt()
	logs := &syncBuffer{}
	logger := slog.New(slog.NewTextHandler(logs, nil))
	ctx := tr.Context(context.Background())
	a.observeArchivePlan(ctx, logger, comparisonTarget{milestone: 5}, attempt, attempt.committedSHA)
	a.comparer = fakeComparer(&calls, plannedResult(), gitobject.ArchiveComparison{}, nil)
	a.observeArchivePlan(ctx, logger, comparisonTarget{milestone: 5}, attempt, attempt.committedSHA)
	tr.Finish(PRMerged, nil)

	runs := env.runs()
	if len(runs) != 1 || runs[0].ArchiveComparison == nil {
		t.Fatalf("runs = %+v, want one archive run with a comparison", runs)
	}
	want := wantComparison(store.ArchiveComparisonUnsupported, string(openspec.CodeUncheckedTask))
	if got := *runs[0].ArchiveComparison; !reflect.DeepEqual(got, want) {
		t.Fatalf("persisted comparison = %+v, want the first outcome %+v", got, want)
	}
	data, err := json.Marshal(runs[0])
	if err != nil {
		t.Fatal(err)
	}
	text := logText(logs)
	for _, private := range []string{"secret-change", "private detail", "tasks.md"} {
		if strings.Contains(string(data), private) || strings.Contains(text, private) {
			t.Fatalf("comparison leaked %q", private)
		}
	}
	if !strings.Contains(text, "archive plan comparison") || !strings.Contains(text, "outcome=unsupported") {
		t.Fatalf("summary line missing: %s", text)
	}
}
