package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/factory"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

// These tests cross the two publication scenarios (Issue and archive) with a
// PR supplied by the coder or created by the host, and with a base that is
// clean or conflicts with the branch. They run the real checkout, merge-check
// and resolution verification against local git repositories. Only GitHub
// (gh), the origin URL check and the coder are stubbed.

const (
	matrixIssue     = 7
	matrixMilestone = 5
)

type matrixCell struct {
	archive  bool
	supplied bool
	conflict bool
}

func (c matrixCell) name() string {
	scenario, source, base := "issue", "created", "clean"
	if c.archive {
		scenario = "archive"
	}
	if c.supplied {
		source = "supplied"
	}
	if c.conflict {
		base = "conflict"
	}
	return scenario + "/" + source + "/" + base
}

func (c matrixCell) branch() string {
	if c.archive {
		return github.ArchiveBranchName(matrixMilestone)
	}
	return "feat/issue-7-x"
}

// matrixEnv is one publication fixture.
type matrixEnv struct {
	t        *testing.T
	cell     matrixCell
	repo     string // primary checkout
	remote   string // bare origin
	dir      string // worktree holding the branch
	wm       *git.WorktreeManager
	cfg      *config.Config
	registry *prRegistry
	logDir   string
	gh       string // recorded gh invocations
	pushes   string // recorded pushes
	events   string // recorded repair prompts and comments
}

// newMatrixEnv builds the repositories, stubs and worktree for cell. coder
// selects the repair stub: "resolve" merges main and fixes the conflict,
// "fail" exits with an error.
func newMatrixEnv(t *testing.T, cell matrixCell, coder string, reviewer bool) *matrixEnv {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses shell stubs")
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git binary not available")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@example.com")

	repo, remote := t.TempDir(), t.TempDir()
	gitFixture(t, remote, "init", "--bare", "-q")
	gitFixture(t, repo, "init", "-q", "-b", "main")
	gitFixture(t, repo, "remote", "add", "origin", remote)
	writeFixture(t, repo, "skill.md", "Workflow skill")
	writeFixture(t, repo, "shared.txt", "base\n")
	gitFixture(t, repo, "add", "-A")
	gitFixture(t, repo, "commit", "-q", "-m", "base")

	// The branch work happens first so main can move past it.
	gitFixture(t, repo, "checkout", "-q", "-b", "fixture/feature")
	if cell.conflict {
		writeFixture(t, repo, "shared.txt", "feature\n")
	} else {
		writeFixture(t, repo, "feature.txt", "feature\n")
	}
	gitFixture(t, repo, "add", "-A")
	gitFixture(t, repo, "commit", "-q", "-m", "feature")
	gitFixture(t, repo, "checkout", "-q", "main")
	if cell.conflict {
		writeFixture(t, repo, "shared.txt", "main\n")
	} else {
		writeFixture(t, repo, "other.txt", "main\n")
	}
	gitFixture(t, repo, "add", "-A")
	gitFixture(t, repo, "commit", "-q", "-m", "main moves")
	gitFixture(t, repo, "push", "-q", "origin", "main")

	bin, state := t.TempDir(), t.TempDir()
	e := &matrixEnv{
		t: t, cell: cell, repo: repo, remote: remote, registry: newPRRegistry(), logDir: t.TempDir(),
		gh:     filepath.Join(state, "gh"),
		pushes: filepath.Join(state, "pushes"),
		events: filepath.Join(state, "events"),
		cfg:    &config.Config{Repo: "o/r", WorkflowSkill: "skill.md", ArchiveSkill: "skill.md"},
	}
	if reviewer {
		e.cfg.Reviewer = &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: "claude"}}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("REAL_GIT", realGit)
	t.Setenv("FIXTURE_BRANCH", cell.branch())
	t.Setenv("FIXTURE_REMOTE", remote)
	t.Setenv("FIXTURE_GH", e.gh)
	t.Setenv("FIXTURE_PUSHES", e.pushes)
	t.Setenv("FIXTURE_EVENTS", e.events)
	t.Setenv("FIXTURE_CODER", coder)
	t.Setenv("FIXTURE_DRAFT", fmt.Sprint(reviewer))
	milestone := "null"
	if cell.archive {
		milestone = fmt.Sprintf(`{"number":%d}`, matrixMilestone)
	}
	t.Setenv("FIXTURE_MILESTONE", milestone)
	t.Setenv("FIXTURE_CREATE_URL", testPRURL)
	t.Setenv("FIXTURE_LABELS", `[{"name":"agent:claude"}]`)
	writeStub := func(name, script string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nset -eu\n"+script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// The production identity check sees a GitHub origin; every other git
	// command runs against the local repositories.
	writeStub("git", `
case "${3:-} ${4:-}" in
  "remote get-url") echo https://github.com/o/r.git ;;
  "push origin") echo "$5" >> "$FIXTURE_PUSHES"; "$REAL_GIT" "$@" ;;
  *) exec "$REAL_GIT" "$@" ;;
esac
`)
	writeStub("gh", `
printf '%s\n' "$*" | tr '\n' ' ' >> "$FIXTURE_GH"; echo >> "$FIXTURE_GH"
case "$1 $2" in
  "pr create") echo "$FIXTURE_CREATE_URL" ;;
  "pr view")
    head=$("$REAL_GIT" --git-dir "$FIXTURE_REMOTE" rev-parse "refs/heads/$FIXTURE_BRANCH")
    draft=$FIXTURE_DRAFT
    if [ "${FIXTURE_DRAFT_ONCE:-}" = 1 ] && [ ! -e "$FIXTURE_GH.drafted" ]; then touch "$FIXTURE_GH.drafted"; draft=true; fi
    printf '{"number":9,"url":"https://github.com/o/r/pull/9","state":"OPEN","isDraft":%s,"labels":%s,"milestone":%s,"isCrossRepository":false,"baseRefName":"main","headRefName":"%s","headRefOid":"%s","headRepository":{"name":"r"},"headRepositoryOwner":{"login":"o"},"mergeable":"CONFLICTING"}\n' "$draft" "$FIXTURE_LABELS" "$FIXTURE_MILESTONE" "$FIXTURE_BRANCH" "$head" ;;
  "pr comment") printf 'comment\n' >> "$FIXTURE_EVENTS" ;;
  "pr edit"|"label create") exit 0 ;;
  *) exit 1 ;;
esac
`)
	writeStub("claude", `
sed -n '/^## Merge conflict repair /p' >> "$FIXTURE_EVENTS"
[ "$FIXTURE_CODER" = resolve ] || exit 1
if "$REAL_GIT" merge --no-ff --no-edit origin/main >/dev/null 2>&1; then exit 1; fi
printf 'resolved\n' > shared.txt
"$REAL_GIT" add shared.txt
"$REAL_GIT" commit -q --no-edit
printf '{"type":"result","subtype":"success","structured_output":{"status":"success","prUrl":null,"branch":"%s","summary":"ok"}}\n' "$FIXTURE_BRANCH"
`)

	e.wm, err = git.NewWorktreeManager(repo, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if cell.archive {
		e.dir, err = e.wm.PrepareNamed(ctx, archiveWorktreeName(matrixMilestone))
	} else {
		e.dir, err = e.wm.Prepare(ctx, matrixIssue)
	}
	if err != nil {
		t.Fatal(err)
	}
	gitFixture(t, e.dir, "checkout", "-q", "-b", cell.branch(), "fixture/feature")
	if cell.supplied {
		// The coder pushed the branch and opened PR #9 itself.
		gitFixture(t, e.dir, "push", "-q", "origin", "HEAD:refs/heads/"+cell.branch())
	}
	return e
}

func (e *matrixEnv) headLocal() string { return gitFixture(e.t, e.dir, "rev-parse", "HEAD") }

func (e *matrixEnv) headRemote() string {
	e.t.Helper()
	out, err := gitFixtureErr(e.remote, "rev-parse", "refs/heads/"+e.cell.branch())
	if err != nil {
		return ""
	}
	return out
}

func (e *matrixEnv) read(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}

// created returns the recorded `gh pr create` invocation, or "".
func (e *matrixEnv) created() string {
	for _, line := range strings.Split(e.read(e.gh), "\n") {
		if strings.HasPrefix(line, "pr create ") {
			return line
		}
	}
	return ""
}

func (e *matrixEnv) response() *runner.CoderResult {
	resp := &runner.CoderResult{
		Status: "success", Branch: strPtr(e.cell.branch()), Summary: "did the work",
		PRTitle: strPtr("Coder title"), PRBody: strPtr("Coder body"),
	}
	if e.cell.supplied {
		resp.PRUrl = strPtr(testPRURL)
	}
	return resp
}

// wantRepairState checks the repair budget and expected head carried to the
// PR's next owner.
func (e *matrixEnv) wantRepairState(pr string, repairs int, head string) {
	e.t.Helper()
	if !e.registry.watched(pr) {
		e.t.Fatalf("PR %s is not tracked by the publishing worker", pr)
	}
	e.registry.release(pr)
	state := e.registry.acquire(pr)
	if state == nil {
		e.t.Fatalf("PR %s cannot be reacquired", pr)
	}
	defer e.registry.release(pr)
	if state.repairs != repairs || !strings.EqualFold(state.expectedHead, head) {
		e.t.Fatalf("repair state = repairs %d head %s, want %d at %s", state.repairs, state.expectedHead, repairs, head)
	}
}

func (e *matrixEnv) issue() *github.Issue {
	return &github.Issue{Number: matrixIssue, Title: "[Task]: Do X", Milestone: &github.Milestone{Title: "release/1.0.0"}}
}

// publishIssue runs the Issue publication step.
func (e *matrixEnv) publishIssue() (issuePublication, factory.WorkResult, bool) {
	logger := discardLogger()
	w := &issueWorker{cfg: e.cfg, repoRoot: e.repo, logDir: e.logDir, wm: e.wm, registry: e.registry, logger: logger}
	coder := w.newCoder("issue-7", logger)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return w.publishIssue(ctx, logger, e.issue(), "Workflow prompt", e.dir, coder, e.response())
}

// publishArchive runs the archive publication step.
func (e *matrixEnv) publishArchive() (github.ArchivePR, string, error) {
	logger := discardLogger()
	a := &archiveRunner{cfg: e.cfg, repoRoot: e.repo, logDir: e.logDir, wm: e.wm, logger: logger, registry: e.registry}
	coder := a.newCoder("archive-milestone-5", logger)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return a.publishArchive(ctx, logger, github.MilestoneInfo{Number: matrixMilestone, Title: "release/1.0.0"}, e.dir, "Archive prompt", e.response(), coder, nil)
}

func matrixCells() []matrixCell {
	var cells []matrixCell
	for _, archive := range []bool{false, true} {
		for _, supplied := range []bool{false, true} {
			for _, conflict := range []bool{false, true} {
				cells = append(cells, matrixCell{archive: archive, supplied: supplied, conflict: conflict})
			}
		}
	}
	return cells
}

// TestPublicationMatrix publishes every combination with a coder that
// resolves conflicts, and checks the PR handed to monitoring, the host writes
// and the repair state carried with it.
func TestPublicationMatrix(t *testing.T) {
	for _, cell := range matrixCells() {
		t.Run(cell.name(), func(t *testing.T) {
			e := newMatrixEnv(t, cell, "resolve", false)
			original := e.headLocal()

			var prURL, head, watched string
			if cell.archive {
				pr, w, err := e.publishArchive()
				if err != nil {
					t.Fatalf("publishArchive: %v", err)
				}
				if pr.URL != testPRURL || pr.Number != 9 || pr.Branch != cell.branch() || pr.MilestoneNumber != matrixMilestone ||
					pr.PublishedByHost != !cell.supplied {
					t.Fatalf("archive PR = %+v", pr)
				}
				prURL, head, watched = pr.URL, pr.HeadSHA, w
			} else {
				pub, res, stop := e.publishIssue()
				if stop {
					t.Fatalf("publishIssue stopped with %v", res)
				}
				if pub.branch != cell.branch() || pub.repairer == nil {
					t.Fatalf("issue publication = %+v", pub)
				}
				if pub.repairer.draft {
					t.Fatal("PR without review was tracked as Draft")
				}
				prURL, head, watched = pub.prURL, pub.repairer.head, pub.watched
			}
			if prURL != testPRURL || watched != testPRURL {
				t.Fatalf("PR %q watched %q, want %s", prURL, watched, testPRURL)
			}

			// A conflict is repaired once and the resolution is the head that
			// is published; a clean branch is published as it is.
			repairs := 0
			if cell.conflict {
				repairs = 1
			}
			if got := strings.Count(e.read(e.events), "## Merge conflict repair"); got != repairs {
				t.Fatalf("repair prompts = %d, want %d", got, repairs)
			}
			if cell.conflict == (e.headLocal() == original) {
				t.Fatalf("head %s after a conflict=%v run, original %s", e.headLocal(), cell.conflict, original)
			}
			if head != e.headLocal() {
				t.Fatalf("published head %s, local head %s", head, e.headLocal())
			}
			if got := e.headRemote(); got != head {
				t.Fatalf("remote head %s, want the published head %s", got, head)
			}
			e.wantRepairState(testPRURL, repairs, head)

			// Pushes: a supplied PR is only advanced by a repair; a created PR
			// is pushed once by the host after the gate.
			wantPushes := 0
			switch {
			case !cell.supplied:
				wantPushes = 1
			case cell.conflict:
				wantPushes = 1
			}
			if got := len(strings.Fields(e.read(e.pushes))); got != wantPushes {
				t.Fatalf("pushes = %q, want %d", e.read(e.pushes), wantPushes)
			}

			create := e.created()
			if cell.supplied {
				if create != "" || strings.Contains(e.read(e.gh), "--add-label") {
					t.Fatalf("host wrote to a PR the coder supplied: %s", e.read(e.gh))
				}
				return
			}
			if !strings.Contains(e.read(e.gh), "--add-label agent:claude") {
				t.Fatalf("host-created PR was not attributed: %s", e.read(e.gh))
			}
			for _, want := range []string{"--base main", "--head " + cell.branch(), "--title Coder title"} {
				if !strings.Contains(create, want) {
					t.Fatalf("pr create = %q, missing %q", create, want)
				}
			}
			if strings.Contains(create, "--draft") {
				t.Fatalf("PR created as Draft without review: %s", create)
			}
			closes := strings.Contains(create, fmt.Sprintf("Closes #%d", matrixIssue))
			if closes == cell.archive {
				t.Fatalf("closing keyword = %v for archive=%v: %s", closes, cell.archive, create)
			}
			milestone := "--milestone release/1.0.0"
			if !strings.Contains(create, milestone) {
				t.Fatalf("pr create = %q, missing %q", create, milestone)
			}
		})
	}
}

// TestPublicationDraftFollowsReview checks the explicit Draft parameter of an
// Issue: with review configured a created PR is a Draft and is tracked as
// one, and a supplied PR must itself be a Draft.
func TestPublicationDraftFollowsReview(t *testing.T) {
	t.Run("created", func(t *testing.T) {
		e := newMatrixEnv(t, matrixCell{}, "resolve", true)
		pub, res, stop := e.publishIssue()
		if stop {
			t.Fatalf("publishIssue stopped with %v", res)
		}
		if !pub.repairer.draft || !strings.Contains(e.created(), "--draft") {
			t.Fatalf("draft = %v, pr create = %q", pub.repairer.draft, e.created())
		}
		// The attribution guard expects the same Draft stage the PR was created in.
		if !strings.Contains(e.read(e.gh), "--add-label agent:claude") {
			t.Fatalf("Draft PR was not attributed: %s", e.read(e.gh))
		}
	})
	t.Run("supplied Draft", func(t *testing.T) {
		e := newMatrixEnv(t, matrixCell{supplied: true}, "resolve", true)
		pub, res, stop := e.publishIssue()
		if stop || !pub.repairer.draft || e.created() != "" {
			t.Fatalf("result %v stop %v draft %v create %q", res, stop, pub.repairer.draft, e.created())
		}
	})
	t.Run("supplied Ready", func(t *testing.T) {
		e := newMatrixEnv(t, matrixCell{supplied: true}, "resolve", true)
		t.Setenv("FIXTURE_DRAFT", "false")
		pub, res, stop := e.publishIssue()
		if !stop || res != factory.WorkFailed || pub.watched != "" || e.created() != "" {
			t.Fatalf("supplied Ready PR with review configured: result %v stop %v watched %q", res, stop, pub.watched)
		}
	})
}

// TestPublicationConflictRepairFailure covers a coder that cannot resolve the
// conflict. A supplied PR is reported to humans; a PR that was never created
// is withheld without any GitHub write.
func TestPublicationConflictRepairFailure(t *testing.T) {
	for _, supplied := range []bool{false, true} {
		for _, archive := range []bool{false, true} {
			cell := matrixCell{archive: archive, supplied: supplied, conflict: true}
			t.Run(cell.name(), func(t *testing.T) {
				e := newMatrixEnv(t, cell, "fail", false)
				var failed bool
				var detail, watched string
				if archive {
					_, w, err := e.publishArchive()
					failed, detail, watched = err != nil, fmt.Sprint(err), w
				} else {
					pub, res, stop := e.publishIssue()
					failed, detail, watched = stop, fmt.Sprint(res), pub.watched
					wantResult := factory.WorkFailed
					if supplied {
						wantResult = factory.WorkEscalated
					}
					if res != wantResult {
						t.Fatalf("result = %v, want %v", res, wantResult)
					}
				}
				if !failed {
					t.Fatalf("publication succeeded although the conflict could not be repaired (%s)", detail)
				}
				// A supplied PR stays tracked for its owner to release; a PR that
				// was never created leaves nothing in the registry.
				wantWatched := ""
				if supplied {
					wantWatched = testPRURL
				}
				if watched != wantWatched || e.registry.watched(testPRURL) != supplied {
					t.Fatalf("watched = %q (registry %v), want %q", watched, e.registry.watched(testPRURL), wantWatched)
				}
				// The coder fails once: the repair is abandoned, not retried.
				if got := strings.Count(e.read(e.events), "## Merge conflict repair"); got != 1 {
					t.Fatalf("repair attempts = %d, want 1", got)
				}
				if e.created() != "" {
					t.Fatalf("PR created for an unresolved conflict: %s", e.created())
				}
				comments := strings.Count(e.read(e.events), "comment")
				if supplied != (comments == 1) {
					t.Fatalf("escalation comments = %d for supplied=%v", comments, supplied)
				}
			})
		}
	}
}

// TestPublicationAttributionIsBestEffort checks that the host-created PR is
// still published and tracked when its state no longer permits the
// attribution labels, for both scenarios.
func TestPublicationAttributionIsBestEffort(t *testing.T) {
	for _, archive := range []bool{false, true} {
		for _, tc := range []struct{ name, key, value string }{
			{"hold label", "FIXTURE_LABELS", `[{"name":"needs-human-review"}]`},
			{"stage changed", "FIXTURE_DRAFT", "true"},
		} {
			cell := matrixCell{archive: archive}
			t.Run(cell.name()+"/"+tc.name, func(t *testing.T) {
				e := newMatrixEnv(t, cell, "resolve", false)
				t.Setenv(tc.key, tc.value)
				var prURL, watched string
				if archive {
					pr, w, err := e.publishArchive()
					if err != nil {
						t.Fatal(err)
					}
					prURL, watched = pr.URL, w
				} else {
					pub, res, stop := e.publishIssue()
					if stop {
						t.Fatalf("publishIssue stopped with %v", res)
					}
					prURL, watched = pub.prURL, pub.watched
				}
				if prURL != testPRURL || watched != testPRURL || e.created() == "" {
					t.Fatalf("PR %q watched %q created %q", prURL, watched, e.created())
				}
				if strings.Contains(e.read(e.gh), "--add-label") {
					t.Fatalf("labels written to a PR that failed revalidation: %s", e.read(e.gh))
				}
			})
		}
	}
}

// TestPublicationRejectsUnusableCreatedPR checks the URL gh printed for a
// host-created PR before it is tracked: a malformed or foreign URL is an
// error that is never mistaken for a PR another owner watches, while a PR
// that is genuinely watched elsewhere is reported as such.
func TestPublicationRejectsUnusableCreatedPR(t *testing.T) {
	for _, archive := range []bool{false, true} {
		for _, tc := range []struct {
			name, url string
			watched   bool
			want      string
		}{
			{"malformed", "https://example.com/not-a-pull-request", false, "verify created PR URL"},
			{"wrong repository", "https://github.com/other/repo/pull/9", false, "not configured repository"},
			{"contention", testPRURL, true, ""},
		} {
			cell := matrixCell{archive: archive}
			t.Run(cell.name()+"/"+tc.name, func(t *testing.T) {
				e := newMatrixEnv(t, cell, "resolve", false)
				t.Setenv("FIXTURE_CREATE_URL", tc.url)
				if tc.watched {
					e.registry.acquire(testPRURL)
				}
				// Issue maps every failure to factory.WorkFailed; archive keeps the cause.
				var watched string
				if archive {
					_, w, err := e.publishArchive()
					watched = w
					if err == nil {
						t.Fatal("archive publication succeeded with an unusable PR")
					}
					if strings.Contains(err.Error(), "cannot acquire") != tc.watched || !strings.Contains(err.Error(), tc.want) {
						t.Fatalf("err = %v, want watched-elsewhere=%v and %q", err, tc.watched, tc.want)
					}
				} else {
					pub, res, stop := e.publishIssue()
					watched = pub.watched
					if !stop || res != factory.WorkFailed {
						t.Fatalf("result = %v stop %v, want failure", res, stop)
					}
				}
				if watched != "" {
					t.Fatalf("watched = %q, want no tracked PR", watched)
				}
				if !tc.watched && e.registry.watched(tc.url) {
					t.Fatalf("unusable URL %q was registered", tc.url)
				}
			})
		}
	}
}

// TestPublicationSuppliedArchiveStageFollowsFreshSnapshot covers a supplied
// archive PR that was a Draft when verified and is Ready when admitted: the
// conflict repair must expect Ready, not the stale Draft stage. A PR that is
// still a Draft is only observed.
func TestPublicationSuppliedArchiveStageFollowsFreshSnapshot(t *testing.T) {
	cell := matrixCell{archive: true, supplied: true, conflict: true}
	t.Run("ready after verification", func(t *testing.T) {
		e := newMatrixEnv(t, cell, "resolve", false)
		t.Setenv("FIXTURE_DRAFT_ONCE", "1")
		pr, watched, err := e.publishArchive()
		if err != nil || watched != testPRURL || pr.URL != testPRURL {
			t.Fatalf("pr %+v watched %q err %v; want a repaired, tracked PR", pr, watched, err)
		}
		if got := strings.Count(e.read(e.events), "## Merge conflict repair"); got != 1 || e.headRemote() != pr.HeadSHA {
			t.Fatalf("repairs = %d, remote head %s, published head %s", got, e.headRemote(), pr.HeadSHA)
		}
	})
	t.Run("still Draft", func(t *testing.T) {
		e := newMatrixEnv(t, cell, "resolve", false)
		t.Setenv("FIXTURE_DRAFT", "true")
		original := e.headRemote()
		pr, watched, err := e.publishArchive()
		if err != nil || watched != "" || pr.URL != testPRURL {
			t.Fatalf("pr %+v watched %q err %v; want the Draft returned untracked", pr, watched, err)
		}
		if e.read(e.events) != "" || e.headRemote() != original || strings.Contains(e.read(e.gh), "pr comment") {
			t.Fatalf("a Draft archive PR was repaired or written to: events %q", e.read(e.events))
		}
	})
}
