package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/skills"
)

func TestCleanStartupTwiceUsesBundledProcedures(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux XDG paths")
	}
	dir := bundledFixtures(t)
	configBefore, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	implement := bundledProcedure(t, skills.ImplementIssue)

	ghOffset := 0
	for launch := 1; launch <= 2; launch++ {
		out, code := runBundledOnce(t, dir, "bundled")
		if code != exitOK || !strings.Contains(out, "dispatched=1 succeeded=1 failed=0") {
			t.Fatalf("launch %d exit %d\n%s", launch, code, out)
		}
		for _, want := range []string{
			`msg="skill resolved"`,
			"skill=implement-issue source=embedded",
			"skill=resolve-conflict source=embedded",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("launch %d log lacks %q\n%s", launch, want, out)
			}
		}
		for _, absent := range []string{"skill=fix-review", "skill=review-pr", "skill=archive-milestone"} {
			if strings.Contains(out, absent) {
				t.Errorf("launch %d resolved a disabled procedure %q\n%s", launch, absent, out)
			}
		}
		prompts := strings.Split(strings.TrimSuffix(readEvents(t, dir, ".prompts"), "\x00"), "\x00")
		if len(prompts) != launch {
			t.Fatalf("launch %d: %d coder prompts, want %d", launch, len(prompts), launch)
		}
		if got := prompts[launch-1]; !strings.Contains(got, implement) || !strings.Contains(got, "## GitHub Issue #1") {
			t.Errorf("launch %d prompt lacks the bundled implement-issue procedure:\n%s", launch, got)
		}
		calls := readEvents(t, dir, ".gh")
		if len(calls) <= ghOffset {
			t.Fatalf("launch %d made no gh calls", launch)
		}
		assertNoStartupLabels(t, calls[ghOffset:])
		ghOffset = len(calls)
		assertNoRepositoryAssets(t, dir)
	}
	configAfter, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(configBefore, configAfter) {
		t.Errorf("startup rewrote the configuration:\n%s", configAfter)
	}
	if _, err := os.Stat(filepath.Join(dir, "openspec")); !os.IsNotExist(err) {
		t.Errorf("PATH holds an openspec program: %v", err)
	}
}

func TestBundledProceduresKeepResponseValidation(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux XDG paths")
	}
	dir := bundledFixtures(t)
	out, code := runBundledOnce(t, dir, "bundled-invalid")
	if code != exitFailure || !strings.Contains(out, "dispatched=1 succeeded=0 failed=1") {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if !strings.Contains(out, `field \"summary\" must not be empty`) {
		t.Errorf("invalid coder response was not rejected by validation:\n%s", out)
	}
	if strings.Contains(readEvents(t, dir, ".gh"), "pr create") {
		t.Error("an invalid coder response was published")
	}
}

func bundledFixtures(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeOnceFixtures(t, dir, 1)
	if err := os.Remove(filepath.Join(dir, "skill.md")); err != nil {
		t.Fatal(err)
	}
	editCLIConfig(t, dir, func(cfg *config.Config) { cfg.WorkflowSkill = "" })
	return dir
}

func runBundledOnce(t *testing.T, dir, batch string) (string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := onceCLICommand(ctx, dir, batch, "--once")
	out, _ := cmd.CombinedOutput()
	if cmd.ProcessState == nil {
		t.Fatalf("factory did not run\n%s", out)
	}
	return string(out), cmd.ProcessState.ExitCode()
}

func bundledProcedure(t *testing.T, name skills.Name) string {
	t.Helper()
	skill, err := skills.Resolve(slog.New(slog.NewTextHandler(io.Discard, nil)), t.TempDir(), name, "")
	if err != nil || skill.Origin != skills.Embedded {
		t.Fatalf("bundled %s: %+v, %v", name, skill, err)
	}
	return skill.Content
}

func readEvents(t *testing.T, dir, suffix string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "events"+suffix))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func assertNoStartupLabels(t *testing.T, calls string) {
	t.Helper()
	before, _, found := strings.Cut(calls, "api repos/o/r/issues?")
	if !found {
		t.Fatalf("no issue discovery in gh calls:\n%s", calls)
	}
	if strings.Contains(strings.ReplaceAll(before, "labels(first: 100) { nodes { name } }", ""), "label") {
		t.Errorf("startup provisioned labels before issue discovery:\n%s", before)
	}
}

func assertNoRepositoryAssets(t *testing.T, dir string) {
	t.Helper()
	for _, name := range []string{".dumb-factory", ".agents", ".github", "openspec", "AGENTS.md", "CLAUDE.md", "skill.md"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("startup created %s in the repository: %v", name, err)
		}
	}
}
