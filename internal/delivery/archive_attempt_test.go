package delivery

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/runner"
)

type fakeArchiveEvidence struct {
	base, committed string
}

func (e fakeArchiveEvidence) BaseHead() string      { return e.base }
func (e fakeArchiveEvidence) CommittedHead() string { return e.committed }

func TestArchiveCoderLoopBindsCompletedAttempt(t *testing.T) {
	gate := newProviderGate(nil, nil, false, "claude", discardLogger())
	coder := &scriptedCoder{step: func(int, string, string) (*runner.CoderResult, error) { return success() }}
	loop := archiveLoop(gate, coder, t.TempDir(), nil)
	loop.evidence = fakeArchiveEvidence{base: strings.ToUpper(publishedSHA(1)), committed: publishedSHA(2)}
	res, err := loop.run(context.Background(), []string{"a"})
	if err != nil || res.resp == nil || res.resp.Status != "success" {
		t.Fatalf("run = %+v, %v", res, err)
	}
	want := archiveAttempt{
		assignment: archiveAssignment{date: "test-date", changes: []string{"a"}},
		baseSHA:    publishedSHA(1), committedSHA: publishedSHA(2),
	}
	if !reflect.DeepEqual(res.attempt, want) || !res.attempt.hasCommit() {
		t.Errorf("attempt = %+v, want %+v with commit evidence", res.attempt, want)
	}
	if coder.calls() != 1 {
		t.Errorf("coder calls = %d, want 1", coder.calls())
	}
}

func TestArchiveCoderLoopBindsRefreshedAssignmentAcrossMidnight(t *testing.T) {
	repoRoot := t.TempDir()
	skill := filepath.Join(repoRoot, ".agents", "skills", "archive-milestone")
	if err := os.MkdirAll(skill, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("ARCHIVE SKILL"), 0o600); err != nil {
		t.Fatal(err)
	}
	clock := []time.Time{
		time.Date(2026, time.December, 29, 23, 59, 59, 0, time.Local),
		time.Date(2026, time.December, 30, 0, 0, 1, 0, time.Local),
	}
	renders := 0
	pc := runner.NewPauseCoordinator(runner.PauseOptions{Logger: discardLogger()})
	gate := newProviderGate(pc, nil, false, "claude", discardLogger())
	coder := &scriptedCoder{step: func(n int, _, _ string) (*runner.CoderResult, error) {
		if n == 1 {
			return nil, quotaErr(time.Now().Add(20 * time.Millisecond))
		}
		return success()
	}}
	loop := archiveLoop(gate, coder, t.TempDir(), func(context.Context) (ArchiveResumePlan, error) {
		return ArchiveResumePlan{Changes: []string{"zeta", "alpha"}}, nil
	})
	loop.build = func(changes []string) (archiveRender, error) {
		now := clock[min(renders, len(clock)-1)]
		renders++
		return buildArchivePrompt(discardLogger(), &config.Config{}, repoRoot, completeMilestone(), changes, now)
	}
	loop.evidence = fakeArchiveEvidence{base: publishedSHA(1), committed: publishedSHA(3)}
	res, err := loop.run(context.Background(), []string{"alpha"})
	if err != nil || res.resp == nil || res.resp.Status != "success" {
		t.Fatalf("run = %+v, %v", res, err)
	}
	if coder.calls() != 2 || renders != 2 {
		t.Fatalf("coder calls = %d, renders = %d; want 2 and 2", coder.calls(), renders)
	}
	if !strings.Contains(coder.prompts[0], "**Date:** 2026-12-29") || strings.Contains(coder.prompts[0], "openspec/changes/zeta/") {
		t.Errorf("first prompt = %q", coder.prompts[0])
	}
	final := coder.prompts[1]
	if !strings.Contains(final, "**Date:** 2026-12-30") || !strings.Contains(final, "openspec/changes/zeta/") ||
		!strings.HasPrefix(final, res.prompt) {
		t.Errorf("final prompt = %q, result prompt = %q", final, res.prompt)
	}
	want := archiveAttempt{
		assignment: archiveAssignment{date: "2026-12-30", changes: []string{"alpha", "zeta"}},
		resumed:    true, baseSHA: publishedSHA(1), committedSHA: publishedSHA(3),
	}
	if !reflect.DeepEqual(res.attempt, want) {
		t.Errorf("attempt = %+v, want %+v", res.attempt, want)
	}
}

func TestArchiveCoderLoopBindsNoAttemptWithoutCoderCompletion(t *testing.T) {
	for name, tc := range map[string]struct {
		plan    ArchiveResumePlan
		wantErr error
	}{
		"PR reuse":             {plan: ArchiveResumePlan{OpenPR: testArchivePR("https://github.com/o/r/pull/60", 2)}},
		"no remaining changes": {wantErr: ErrArchiveNotNeeded},
	} {
		t.Run(name, func(t *testing.T) {
			pc := runner.NewPauseCoordinator(runner.PauseOptions{Logger: discardLogger()})
			gate := newProviderGate(pc, nil, false, "claude", discardLogger())
			coder := &scriptedCoder{step: func(int, string, string) (*runner.CoderResult, error) {
				return nil, quotaErr(time.Now().Add(10 * time.Millisecond))
			}}
			loop := archiveLoop(gate, coder, t.TempDir(), func(context.Context) (ArchiveResumePlan, error) { return tc.plan, nil })
			loop.evidence = fakeArchiveEvidence{base: publishedSHA(1), committed: publishedSHA(2)}
			res, err := loop.run(context.Background(), []string{"a"})
			if tc.wantErr == nil && err != nil || tc.wantErr != nil && !errors.Is(err, tc.wantErr) || res.openPR != tc.plan.OpenPR {
				t.Fatalf("run = %+v, %v; want PR %+v, err %v", res, err, tc.plan.OpenPR, tc.wantErr)
			}
			if !reflect.DeepEqual(res.attempt, archiveAttempt{}) || res.resp != nil {
				t.Errorf("attempt = %+v, response = %+v; want neither", res.attempt, res.resp)
			}
			if coder.calls() != 1 {
				t.Errorf("coder calls = %d, want 1", coder.calls())
			}
		})
	}
}

func TestArchiveCoderLoopKeepsMissingCommitEvidenceExplicit(t *testing.T) {
	for name, tc := range map[string]struct {
		evidence                archiveCommitEvidence
		wantBase, wantCommitted string
	}{
		"no edit session":   {},
		"no host commit":    {evidence: fakeArchiveEvidence{base: strings.ToUpper(publishedSHA(1))}, wantBase: publishedSHA(1)},
		"no verified base":  {evidence: fakeArchiveEvidence{committed: publishedSHA(2)}, wantCommitted: publishedSHA(2)},
		"abbreviated base":  {evidence: fakeArchiveEvidence{base: publishedSHA(1)[:12], committed: publishedSHA(2)}, wantCommitted: publishedSHA(2)},
		"abbreviated heads": {evidence: fakeArchiveEvidence{base: publishedSHA(1)[:12], committed: publishedSHA(2)[:12]}},
		"unchanged head": {
			evidence: fakeArchiveEvidence{base: publishedSHA(1), committed: publishedSHA(1)},
			wantBase: publishedSHA(1), wantCommitted: publishedSHA(1),
		},
	} {
		t.Run(name, func(t *testing.T) {
			gate := newProviderGate(nil, nil, false, "claude", discardLogger())
			coder := &scriptedCoder{step: func(int, string, string) (*runner.CoderResult, error) { return success() }}
			loop := archiveLoop(gate, coder, t.TempDir(), nil)
			loop.evidence = tc.evidence
			res, err := loop.run(context.Background(), []string{"a"})
			if err != nil || res.resp == nil {
				t.Fatalf("run = %+v, %v", res, err)
			}
			if res.attempt.hasCommit() {
				t.Errorf("attempt %+v claims commit evidence", res.attempt)
			}
			if res.attempt.baseSHA != tc.wantBase || res.attempt.committedSHA != tc.wantCommitted {
				t.Errorf("heads = %q, %q; want %q, %q", res.attempt.baseSHA, res.attempt.committedSHA, tc.wantBase, tc.wantCommitted)
			}
			if res.attempt.assignment.date != "test-date" || len(res.attempt.assignment.changes) != 1 {
				t.Errorf("assignment = %+v, want the rendered assignment", res.attempt.assignment)
			}
		})
	}
}
