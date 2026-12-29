package delivery

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path"
	"strconv"
	"strings"
	"time"

	"dumb-factory/internal/git"
	"dumb-factory/internal/store"
)

const (
	changeSizeTimeout  = 5 * time.Second
	maxChangeSizeBytes = 1 << 20
)

type changeSizeOutput struct {
	data     strings.Builder
	overflow bool
}

var errChangeSizeOutput = errors.New("change size output exceeds 1 MiB")

func (b *changeSizeOutput) Write(p []byte) (int, error) {
	if len(p) > maxChangeSizeBytes-b.data.Len() {
		b.overflow = true
		return 0, errChangeSizeOutput
	}
	return b.data.Write(p)
}

func (b *changeSizeOutput) read(ctx context.Context, repoDir string, env []string, args ...string) error {
	err := readLocalGitWithEnv(ctx, repoDir, b, env, args...)
	if b.overflow {
		return errChangeSizeOutput
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func measureChangeSize(ctx context.Context, repoDir, head string) (store.ChangeSize, error) {
	if repoDir == "" || !git.IsFullCommitSHA(head) {
		return store.ChangeSize{}, errors.New("missing repository directory or published commit")
	}
	ctx, cancel := context.WithTimeout(ctx, changeSizeTimeout)
	defer cancel()
	head = strings.ToLower(head)
	var baseOutput, numstat changeSizeOutput
	if err := baseOutput.read(ctx, repoDir, nil, "merge-base", "refs/remotes/origin/main", head+"^{commit}"); err != nil {
		return store.ChangeSize{}, fmt.Errorf("find merge base: %w", err)
	}
	base := strings.TrimSpace(baseOutput.data.String())
	if !git.IsCommitID(base) {
		return store.ChangeSize{}, errors.New("invalid merge base")
	}
	if err := numstat.read(ctx, repoDir, []string{"GIT_ATTR_SOURCE=" + head}, "diff", "--numstat", "-z",
		"--no-color", "--no-ext-diff", "--no-textconv", "--no-relative", "--ignore-submodules=all",
		"--find-renames=50%", "--rename-empty", "-l0", base, head, "--"); err != nil {
		return store.ChangeSize{}, fmt.Errorf("count changed lines: %w", err)
	}
	size := store.ChangeSize{BaseSHA: base, HeadSHA: head, TestData: &store.LineCounts{}}
	if err := accumulateNumstat(numstat.data.String(), &size); err != nil {
		return store.ChangeSize{}, err
	}
	return size, ctx.Err()
}

func accumulateNumstat(raw string, size *store.ChangeSize) error {
	invalid := errors.New("invalid Git numstat output")
	for raw != "" {
		row, rest, terminated := strings.Cut(raw, "\x00")
		added, tail, firstTab := strings.Cut(row, "\t")
		deleted, name, secondTab := strings.Cut(tail, "\t")
		if !terminated || !firstTab || !secondTab {
			return invalid
		}
		if name == "" {
			oldName, next, oldEnd := strings.Cut(rest, "\x00")
			name, rest, terminated = strings.Cut(next, "\x00")
			if !oldEnd || !terminated || oldName == "" || name == "" {
				return invalid
			}
		}
		raw = rest
		if added == "-" && deleted == "-" {
			continue
		}
		lines := changeSizeGroup(size, name)
		a, aErr := strconv.ParseUint(added, 10, 64)
		d, dErr := strconv.ParseUint(deleted, 10, 64)
		if aErr != nil || dErr != nil || a > math.MaxUint64-lines.Added || d > math.MaxUint64-lines.Deleted {
			return invalid
		}
		lines.Added += a
		lines.Deleted += d
	}
	return nil
}

func changeSizeGroup(size *store.ChangeSize, name string) *store.LineCounts {
	lower := strings.ToLower(name)
	testDir := false
	documentation := strings.HasPrefix(lower, "openspec/")
	for _, dir := range strings.Split(path.Dir(lower), "/") {
		switch dir {
		case "testdata", "fixtures", "__fixtures__", "__snapshots__":
			return size.TestData
		case "test", "tests", "__tests__", "__mocks__",
			"spec", "e2e", "cypress", "integrationtest", "androidtest":
			testDir = true
		case "doc", "docs", "documentation":
			documentation = true
		}
		if strings.HasSuffix(dir, ".tests") || strings.HasSuffix(dir, ".test") {
			testDir = true
		}
	}
	file := path.Base(lower)
	ext := path.Ext(file)
	stem := strings.TrimSuffix(file, ext)
	code := sourceExtension(ext)
	if testDir {
		if code || ext == ".csproj" || ext == ".fsproj" || ext == ".vbproj" {
			return &size.Tests
		}
		return size.TestData
	}
	if code && testSource(stem, strings.TrimSuffix(path.Base(name), path.Ext(name))) {
		return &size.Tests
	}
	if documentation || documentationFile(stem, ext) {
		return &size.Documentation
	}
	if code {
		return &size.Code
	}
	return &size.Other
}

func testSource(stem, originalStem string) bool {
	switch stem {
	case "test", "tests", "conftest":
		return true
	}
	return strings.HasPrefix(stem, "test_") || strings.HasSuffix(stem, "_test") ||
		strings.HasSuffix(stem, ".test") || strings.HasSuffix(stem, ".spec") ||
		strings.HasSuffix(stem, "_spec") || strings.HasSuffix(originalStem, "Test") ||
		strings.HasSuffix(originalStem, "Tests") || strings.HasSuffix(originalStem, "Spec")
}

func sourceExtension(ext string) bool {
	switch ext {
	case ".go", ".rs", ".py", ".pyi", ".rb", ".php", ".java", ".kt", ".kts", ".scala", ".groovy",
		".cs", ".fs", ".fsx", ".vb", ".swift", ".m", ".mm", ".c", ".h", ".cc", ".cpp", ".cxx", ".hpp",
		".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx", ".mts", ".cts", ".vue", ".svelte", ".astro",
		".css", ".scss", ".sass", ".less", ".html", ".htm", ".sql", ".sh", ".bash", ".zsh", ".fish",
		".ps1", ".psm1", ".lua", ".r", ".ex", ".exs", ".erl", ".hs", ".clj", ".cljs", ".dart":
		return true
	}
	return false
}

func documentationFile(stem, ext string) bool {
	switch ext {
	case ".md", ".markdown", ".mdx", ".rst", ".adoc", ".asciidoc":
		return true
	case "", ".txt":
		switch stem {
		case "readme", "license", "copying", "notice", "changelog", "contributing", "authors":
			return true
		}
	}
	return false
}

func (tr *runTrace) recordChangeSize(ctx context.Context, repoDir, head string) {
	if tr == nil || tr.blueprint != store.BlueprintIssue {
		return
	}
	size, err := measureChangeSize(ctx, repoDir, head)
	if err != nil {
		tr.t.logger.Warn("telemetry: change size unavailable", "head_sha", head, "err", err)
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.finished {
		return
	}
	tr.sum.ChangeSizes = append(tr.sum.ChangeSizes, size)
	tr.send(&store.Event{Type: store.EventChangeSize, Stage: tr.sum.Stage, Status: tr.sum.Status, BlueprintID: tr.blueprint, ChangeSize: &size})
}
