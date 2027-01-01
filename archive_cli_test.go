package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/delivery"
	"dumb-factory/internal/release"
	"dumb-factory/internal/store"
)

func TestArchiveCLIInvalidArguments(t *testing.T) {
	t.Parallel()
	tests := map[string][]string{
		"missing feature":  {"archive"},
		"changes only":     {"archive", "--change", "add-thing"},
		"missing value":    {"archive", "--feature"},
		"zero":             {"archive", "--feature", "0"},
		"negative":         {"archive", "--feature=-1"},
		"suffix":           {"archive", "--feature", "7abc"},
		"plus":             {"archive", "--feature", "+7"},
		"whitespace":       {"archive", "--feature", " 7"},
		"hex":              {"archive", "--feature", "0x7"},
		"overflow":         {"archive", "--feature", "2147483648"},
		"repeated feature": {"archive", "--feature=7", "--feature", "7"},
		"empty change":     {"archive", "--feature=7", "--change="},
		"invalid change":   {"archive", "--feature=7", "--change", "../escape"},
		"archive change":   {"archive", "--feature=7", "--change", "archive"},
		"repeated change":  {"archive", "--feature=7", "--change", "add-thing", "--change=add-thing"},
		"positional":       {"archive", "7"},
		"trailing":         {"archive", "--feature", "7", "extra"},
		"unknown":          {"archive", "--feature=7", "--extra"},
		"pr flag":          {"archive", "--feature=7", "--pr=42"},
		"once before":      {"--once=false", "archive", "--feature=7"},
		"once after":       {"archive", "--feature=7", "--once=false"},
		"slots before":     {"--slots=3", "archive", "--feature=7"},
		"dashboard before": {"--ui=127.0.0.1:8080", "archive", "--feature=7"},
	}
	for name, args := range tests {
		args := args
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cmd := onceCLICommand(ctx, dir, "", args...)
			out, err := cmd.CombinedOutput()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != exitUsage ||
				!strings.Contains(string(out), "Usage: dumb-factory "+archiveUsage) {
				t.Fatalf("exit = %v, output = %s", err, out)
			}
			assertResumeCLIAbsent(t, filepath.Join(dir, "dumb-factory"))
			assertResumeCLIAbsent(t, filepath.Join(dir, "events"))
		})
	}
}

func TestArchiveCLIParsesRequest(t *testing.T) {
	var out bytes.Buffer
	parsed, code, ok := parseArchiveArgs(
		[]string{"--feature", "614", "--change=zeta-change", "--config", "other.json", "--change", "alpha-change", "--debug"},
		archiveArgs{cfgPath: "config.json"}, "", &out)
	want := archiveRequest{feature: 614, changes: []string{"alpha-change", "zeta-change"}}
	if !ok || code != exitOK || parsed.request.feature != want.feature || !slices.Equal(parsed.request.changes, want.changes) ||
		parsed.cfgPath != "other.json" || !parsed.debug || out.Len() != 0 {
		t.Fatalf("parse = %+v, %d, %t, output = %s", parsed, code, ok, &out)
	}
	parsed, code, ok = parseArchiveArgs([]string{"--help"}, archiveArgs{}, "", &out)
	if ok || code != exitOK || !strings.Contains(out.String(), archiveUsage) {
		t.Fatalf("help = %+v, %d, %t, output = %s", parsed, code, ok, &out)
	}
}

func TestArchiveCLIActiveFactoryStopsBeforeGitHub(t *testing.T) {
	t.Parallel()
	dir := writeResumeCLIFixtures(t)
	holdResumeCLILock(t, dir)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := onceCLICommand(ctx, dir, "", "archive", "--feature", "7", "--change", "add-thing")
	out, err := cmd.CombinedOutput()
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != exitFailure ||
		!strings.Contains(string(out), "another dumb-factory process already owns this repository") {
		t.Fatalf("exit = %v, output = %s", err, out)
	}
	assertResumeCLIAbsent(t, filepath.Join(dir, "events"))
	assertResumeCLINoRuntime(t, dir)
}

func TestArchiveCommandActiveFactory(t *testing.T) {
	h := newArchiveHarness(t)
	lock, err := store.AcquireRepoLock(h.root, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Release() }()
	h.env.open = func(context.Context, *slog.Logger, string, *config.Config, *store.RepoLock) (featureArchiveSession, error) {
		t.Fatal("the archive session opened while another factory owns the repository")
		return featureArchiveSession{}, nil
	}
	if code := h.run(archiveRequest{feature: 7, changes: []string{"add-thing"}}); code != exitFailure {
		t.Fatalf("exit = %d, output = %s", code, &h.out)
	}
	if !strings.Contains(h.out.String(), "another dumb-factory process already owns this repository") || h.stderr.Len() == 0 {
		t.Fatalf("output = %s, stderr = %s", &h.out, &h.stderr)
	}
}

func TestArchiveCommandRequiresConfiguration(t *testing.T) {
	h := newArchiveHarness(t)
	h.cfgPath = filepath.Join(t.TempDir(), "missing.json")
	if code := h.run(archiveRequest{feature: 7}); code != exitFailure || h.opened {
		t.Fatalf("exit = %d, opened = %t, output = %s", code, h.opened, &h.out)
	}
	assertResumeCLIAbsent(t, filepath.Join(h.root, "dumb-factory"))
}

func TestArchiveCommandOpenFailureReleasesLock(t *testing.T) {
	h := newArchiveHarness(t)
	h.openErr = errors.New("verify local checkout: wrong remote")
	if code := h.run(archiveRequest{feature: 7}); code != exitFailure || !strings.Contains(h.out.String(), "wrong remote") {
		t.Fatalf("exit = %d, output = %s", code, &h.out)
	}
	h.assertLockReleased()
}

func TestArchiveCommandResults(t *testing.T) {
	const url = "https://github.com/o/r/pull/90"
	published := delivery.FeatureArchivePublication{URL: url, Number: 90, Head: strings.Repeat("a", 40)}
	changesErr := fmt.Errorf("%w: resolved active changes for feature #7: add-thing, fix-thing", release.ErrFeatureArchiveChanges)
	for _, tc := range []struct {
		name     string
		explicit []string
		launch   bool
		result   release.FeatureArchiveResult
		err      error
		code     int
		want     []string
		absent   []string
	}{
		{name: "published", explicit: []string{"add-thing", "fix-thing"}, launch: true,
			result: release.FeatureArchiveResult{Kind: release.FeatureArchivePublish, PRURL: url, Changes: []string{"add-thing", "fix-thing"}},
			code:   exitOK, want: []string{"launching the Feature archive coder", "changes=add-thing,fix-thing", "PR published", "result=publish", "pr_url=" + url}},
		{name: "verified reuse", explicit: []string{"add-thing"},
			result: release.FeatureArchiveResult{Kind: release.FeatureArchiveReuse, PRURL: url, Changes: []string{"add-thing"}},
			code:   exitOK, want: []string{"verified Feature archive PR already open", "result=reuse", "pr_url=" + url},
			absent: []string{"launching"}},
		{name: "no work",
			result: release.FeatureArchiveResult{Kind: release.FeatureArchiveNoWork, Reason: "all referenced changes are absent from main"},
			code:   exitOK, want: []string{"has no work", `result="no work"`, "absent from main"}, absent: []string{"launching", "pr_url"}},
		{name: "merged archive is no work",
			result: release.FeatureArchiveResult{Kind: release.FeatureArchiveNoWork, PRURL: url, Reason: "the verified archive PR merged"},
			code:   exitOK, want: []string{"has no work", "pr_url=" + url}},
		{name: "handoff",
			result: release.FeatureArchiveResult{Kind: release.FeatureArchiveHandoff, PRURL: url, Reason: "the archive PR head changed"},
			err:    fmt.Errorf("%w: the archive PR head changed", release.ErrFeatureArchiveHandoff),
			code:   exitFailure, want: []string{"needs a maintainer", "pr_url=" + url, "result=handoff"}, absent: []string{"launching"}},
		{name: "missing change confirmation", err: changesErr, code: exitFailure,
			want: []string{featureArchiveChangesHint, "add-thing, fix-thing"}, absent: []string{"launching"}},
		{name: "mismatched change confirmation", explicit: []string{"other-thing"}, err: changesErr, code: exitFailure,
			want: []string{featureArchiveChangesHint, "add-thing, fix-thing"}, absent: []string{"launching"}},
		{name: "ineligible Feature", err: fmt.Errorf("%w: feature #7 has milestone \"v1\"", release.ErrFeatureIneligible),
			code: exitFailure, want: []string{"Feature archive failed", "has milestone"}},
		{name: "launch failure", launch: true, err: delivery.ErrFeatureArchiveQuota, code: exitFailure,
			want: []string{"launching the Feature archive coder", "provider quota"}},
		{name: "canceled", err: context.Canceled, code: exitFailure, want: []string{"Feature archive stopped"}},
		{name: "result without kind", code: exitFailure, want: []string{"without a verified result"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newArchiveHarness(t)
			var launched []string
			h.deliver = func(ctx context.Context, number int, explicit []string, run release.FeatureArchiveRunner) (release.FeatureArchiveResult, error) {
				if number != 7 || !slices.Equal(explicit, tc.explicit) {
					t.Errorf("deliver(%d, %q), want (7, %q)", number, explicit, tc.explicit)
				}
				if !tc.launch {
					return tc.result, tc.err
				}
				if _, err := run(ctx, delivery.FeatureArchiveAssignment{Feature: 7, Changes: []string{"add-thing", "fix-thing"}}); err != nil {
					return tc.result, err
				}
				return tc.result, tc.err
			}
			h.runner = func(_ context.Context, assignment delivery.FeatureArchiveAssignment) (delivery.FeatureArchivePublication, error) {
				if !strings.Contains(h.out.String(), "launching the Feature archive coder") {
					t.Error("the selected changes were not presented before launch")
				}
				launched = assignment.Changes
				if tc.err != nil {
					return delivery.FeatureArchivePublication{}, tc.err
				}
				return published, nil
			}
			if code := h.run(archiveRequest{feature: 7, changes: tc.explicit}); code != tc.code {
				t.Fatalf("exit = %d, want %d, output = %s", code, tc.code, &h.out)
			}
			for _, want := range tc.want {
				if !strings.Contains(h.out.String(), want) {
					t.Errorf("output lacks %q:\n%s", want, &h.out)
				}
			}
			for _, absent := range tc.absent {
				if strings.Contains(h.out.String(), absent) {
					t.Errorf("output contains %q:\n%s", absent, &h.out)
				}
			}
			if tc.launch != (launched != nil) || !h.closed {
				t.Fatalf("launched = %q, closed = %t", launched, h.closed)
			}
			h.assertLockReleased()
		})
	}
}

type archiveHarness struct {
	t       *testing.T
	root    string
	cfgPath string
	out     bytes.Buffer
	stderr  bytes.Buffer
	env     archiveEnv
	opened  bool
	closed  bool
	openErr error
	deliver func(ctx context.Context, number int, explicit []string, run release.FeatureArchiveRunner) (release.FeatureArchiveResult, error)
	runner  release.FeatureArchiveRunner
}

func newArchiveHarness(t *testing.T) *archiveHarness {
	t.Helper()
	dir := t.TempDir()
	writeCLIFile(t, dir, "config.json", `{"repo":"o/r","coder":"claude"}`, 0600)
	h := &archiveHarness{t: t, root: t.TempDir(), cfgPath: filepath.Join(dir, "config.json")}
	h.env = archiveEnv{
		stateRoot: func() (string, error) { return h.root, nil },
		stderr:    &h.stderr,
		now:       time.Now,
		open: func(_ context.Context, _ *slog.Logger, cfgPath string, cfg *config.Config, lock *store.RepoLock) (featureArchiveSession, error) {
			h.opened = true
			if cfg.Repo != "o/r" || lock.Repository() != "o/r" || cfgPath != h.cfgPath {
				t.Errorf("session opened for %q from %s with lock %q", cfg.Repo, cfgPath, lock.Repository())
			}
			if h.openErr != nil {
				return featureArchiveSession{}, h.openErr
			}
			return featureArchiveSession{authority: h, run: h.runner, close: func() *store.Writer {
				h.closed = true
				if _, err := store.AcquireRepoLock(h.root, "o", "r"); !errors.Is(err, store.ErrRepoLocked) {
					t.Errorf("the session closed after the repository lock was released: %v", err)
				}
				return nil
			}}, nil
		},
	}
	return h
}

func (h *archiveHarness) Deliver(ctx context.Context, number int, explicit []string, run release.FeatureArchiveRunner) (release.FeatureArchiveResult, error) {
	if h.deliver == nil {
		h.t.Fatal("unexpected Feature archive delivery")
	}
	return h.deliver(ctx, number, explicit, run)
}

func (h *archiveHarness) run(request archiveRequest) int {
	logger := slog.New(slog.NewTextHandler(&h.out, nil))
	return runArchiveCommand(context.Background(), logger, h.cfgPath, request, h.env)
}

func (h *archiveHarness) assertLockReleased() {
	h.t.Helper()
	lock, err := store.AcquireRepoLock(h.root, "o", "r")
	if err != nil {
		h.t.Fatalf("repository lock after the command: %v", err)
	}
	_ = lock.Release()
}
