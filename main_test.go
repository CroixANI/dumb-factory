package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/factory"
	"dumb-factory/internal/github"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func writeSkill(t *testing.T) (string, *config.Config) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("SKILL"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, &config.Config{WorkflowSkill: "SKILL.md"}
}

func TestBuildPromptWithMilestone(t *testing.T) {
	dir, cfg := writeSkill(t)
	issue := &github.Issue{
		Number:    14,
		Title:     "Wire pool",
		Body:      "do it",
		Milestone: &github.Milestone{Title: "release/0.0.2"},
	}
	got, err := buildPrompt(cfg, dir, issue)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"SKILL", "## GitHub Issue #14", "**Title:** Wire pool", "**Milestone:** release/0.0.2", "**Body:**\n\ndo it"} {
		if !strings.Contains(got, want) {
			t.Errorf("prompt missing %q:\n%s", want, got)
		}
	}
	if strings.Index(got, "**Milestone:**") > strings.Index(got, "**Body:**") {
		t.Errorf("milestone should precede body:\n%s", got)
	}
}

func TestBuildPromptWithoutMilestone(t *testing.T) {
	dir, cfg := writeSkill(t)
	for name, ms := range map[string]*github.Milestone{"nil": nil, "empty": {Title: "  "}} {
		t.Run(name, func(t *testing.T) {
			got, err := buildPrompt(cfg, dir, &github.Issue{Number: 1, Title: "t", Body: "b", Milestone: ms})
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(got, "Milestone") {
				t.Errorf("prompt should omit milestone:\n%s", got)
			}
		})
	}
}

func TestBuildPromptMissingSkill(t *testing.T) {
	_, err := buildPrompt(&config.Config{WorkflowSkill: "nope.md"}, t.TempDir(), &github.Issue{Number: 1})
	if err == nil {
		t.Fatal("expected error for missing skill file")
	}
}

func TestResolveSlots(t *testing.T) {
	cfg3 := &config.Config{Slots: 3}
	tests := []struct {
		name    string
		flag    int
		set     bool
		cfg     *config.Config
		want    int
		wantErr bool
	}{
		{"default from empty config", 0, false, &config.Config{}, 1, false},
		{"config value", 0, false, cfg3, 3, false},
		{"flag overrides config", 5, true, cfg3, 5, false},
		{"flag zero", 0, true, cfg3, 0, true},
		{"flag negative", -2, true, cfg3, 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolveSlots(tt.flag, tt.set, tt.cfg)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("got %d, want %d", got, tt.want)
			}
		})
	}
}

// fakeGitHub serves a fixed list of open issues honoring exclude and limit,
// and records every exclude set passed to fetchIssues.
type fakeGitHub struct {
	mu        sync.Mutex
	issues    []int
	claims    map[int]string
	claimErr  error
	issuesErr error
	excludes  []map[int]bool
	fetches   int
	claimCall int
}

func (f *fakeGitHub) fetchClaims(context.Context) (map[int]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.claimCall++
	if f.claimErr != nil {
		return nil, f.claimErr
	}
	return f.claims, nil
}

func (f *fakeGitHub) fetchIssues(_ context.Context, exclude map[int]bool, limit int) ([]github.Issue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fetches++
	if f.issuesErr != nil {
		return nil, f.issuesErr
	}
	cp := make(map[int]bool, len(exclude))
	for k, v := range exclude {
		cp[k] = v
	}
	f.excludes = append(f.excludes, cp)
	var out []github.Issue
	for _, n := range f.issues {
		if len(out) >= limit {
			break
		}
		if !exclude[n] {
			out = append(out, github.Issue{Number: n})
		}
	}
	return out, nil
}

// closeIssue removes n from the open issues (as a merged PR would).
func (f *fakeGitHub) closeIssue(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, v := range f.issues {
		if v == n {
			f.issues = append(f.issues[:i], f.issues[i+1:]...)
			return
		}
	}
}

func (f *fakeGitHub) snapshot() (fetches, claimCalls int, excludes []map[int]bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fetches, f.claimCall, append([]map[int]bool(nil), f.excludes...)
}

func newTestPool(gh *fakeGitHub, slots int, once bool, work factory.WorkFunc) *factory.Pool {
	return &factory.Pool{
		Slots:       slots,
		Poll:        10 * time.Millisecond,
		Once:        once,
		Logger:      discardLogger(),
		FetchClaims: gh.fetchClaims,
		FetchIssues: gh.fetchIssues,
		Work:        work,
	}
}

func runPool(ctx context.Context, t *testing.T, p *factory.Pool) <-chan struct{} {
	t.Helper()
	done := make(chan struct{})
	go func() {
		p.Run(ctx)
		close(done)
	}()
	return done
}

func waitDone(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("pool did not return in time")
	}
}
