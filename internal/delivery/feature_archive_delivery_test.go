package delivery

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/gitobject"
	"dumb-factory/internal/runner"
)

const featureArchiveTestBranch = "spec/archive-feature-7"

type featureArchiveHarness struct {
	coder       *scriptedCoder
	authorized  int
	authorize   error
	recorded    []string
	beforeErr   error
	checkout    git.VerifiedCheckout
	scope       gitobject.ArchiveScope
	scopeErr    error
	scoped      []gitobject.ArchiveScopeRequest
	published   int
	publishHead string
	gate        gateResult
	failure     escalationReason
	ctx         context.Context
	observe     func(ctx context.Context, attempt archiveAttempt, checkoutHead string)
}

func newFeatureArchiveHarness() *featureArchiveHarness {
	return &featureArchiveHarness{
		coder:    &scriptedCoder{step: func(int, string, string) (*runner.CoderResult, error) { return success() }},
		checkout: git.VerifiedCheckout{Branch: featureArchiveTestBranch, HeadSHA: publishedSHA(2)},
	}
}

func (h *featureArchiveHarness) assignment() FeatureArchiveAssignment {
	return FeatureArchiveAssignment{
		Feature: 7,
		Changes: []string{"beta", "alpha"},
		Authorize: func(context.Context) error {
			h.authorized++
			return h.authorize
		},
		BeforePublish: func(_ context.Context, head string) error {
			h.recorded = append(h.recorded, head)
			return h.beforeErr
		},
	}
}

func (h *featureArchiveHarness) run(t *testing.T) (FeatureArchivePublication, error) {
	t.Helper()
	pc := runner.NewPauseCoordinator(runner.PauseOptions{Logger: discardLogger()})
	gate := newProviderGate(pc, nil, false, "claude", discardLogger())
	run := featureArchiveRun{
		coder:    gatedCoder{gate: gate, inner: h.coder, provider: "claude", role: roleFeatureArchive},
		dir:      t.TempDir(),
		branch:   featureArchiveTestBranch,
		logger:   discardLogger(),
		render:   archiveRender{prompt: "feature archive", assignment: archiveAssignment{date: "2026-12-29", changes: []string{"alpha", "beta"}}},
		evidence: fakeArchiveEvidence{base: publishedSHA(1), committed: publishedSHA(2)},
		verify:   func(context.Context) (git.VerifiedCheckout, error) { return h.checkout, nil },
		observe:  h.observe,
		scope: func(_ context.Context, request gitobject.ArchiveScopeRequest) (gitobject.ArchiveScope, error) {
			h.scoped = append(h.scoped, request)
			return h.scope, h.scopeErr
		},
		publish: func(ctx context.Context, checkout git.VerifiedCheckout, _ *runner.CoderResult, beforeCreate func(context.Context, string) error) (publication, escalationReason) {
			h.published++
			if h.gate != gateClean {
				return publication{gate: h.gate}, h.failure
			}
			head := checkout.HeadSHA
			if h.publishHead != "" {
				head = h.publishHead
			}
			if err := beforeCreate(ctx, strings.ToUpper(head)); err != nil {
				return publication{err: err}, ""
			}
			return publication{url: "https://github.com/o/r/pull/31", number: 31, head: head, watched: "https://github.com/o/r/pull/31"}, ""
		},
	}
	assignment := h.assignment()
	changes, err := assignment.validate()
	if err != nil {
		t.Fatal(err)
	}
	ctx := h.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	pub, _, err := run.run(ctx, assignment, changes)
	return pub, err
}

func TestFeatureArchivePublishesAfterScopeCheckAndRecordedIntent(t *testing.T) {
	h := newFeatureArchiveHarness()
	pub, err := h.run(t)
	if err != nil {
		t.Fatal(err)
	}
	if pub != (FeatureArchivePublication{URL: "https://github.com/o/r/pull/31", Number: 31, Head: publishedSHA(2)}) {
		t.Errorf("publication = %+v", pub)
	}
	if h.authorized != 1 || h.coder.calls() != 1 {
		t.Errorf("authorized %d times, coder ran %d times; want 1 and 1", h.authorized, h.coder.calls())
	}
	want := gitobject.ArchiveScopeRequest{Base: publishedSHA(1), Commit: publishedSHA(2), Date: "2026-12-29", Changes: []string{"alpha", "beta"}}
	if len(h.scoped) != 1 || h.scoped[0].Base != want.Base || h.scoped[0].Commit != want.Commit || h.scoped[0].Date != want.Date ||
		strings.Join(h.scoped[0].Changes, ",") != "alpha,beta" {
		t.Errorf("scope requests = %+v, want %+v", h.scoped, want)
	}
	if len(h.recorded) != 1 || h.recorded[0] != publishedSHA(2) {
		t.Errorf("recorded intents = %v, want the lower-case host commit", h.recorded)
	}
}

func TestFeatureArchiveStopsBeforePublication(t *testing.T) {
	for _, tc := range []struct {
		name          string
		change        func(*featureArchiveHarness)
		want          error
		wantCoder     int
		wantScope     int
		wantPublished int
	}{
		{name: "quota", want: ErrFeatureArchiveQuota, wantCoder: 1, change: func(h *featureArchiveHarness) {
			h.coder.step = func(int, string, string) (*runner.CoderResult, error) {
				return nil, quotaErr(time.Now().Add(time.Hour))
			}
		}},
		{name: "revoked authority", wantCoder: 0, change: func(h *featureArchiveHarness) { h.authorize = errors.New("revoked") }},
		{name: "failed coder", wantCoder: 1, change: func(h *featureArchiveHarness) {
			h.coder.step = func(int, string, string) (*runner.CoderResult, error) {
				return &runner.CoderResult{Status: "failed", Summary: "target exists"}, nil
			}
		}},
		{name: "coder reported a PR", wantCoder: 1, change: func(h *featureArchiveHarness) {
			h.coder.step = func(int, string, string) (*runner.CoderResult, error) {
				url := "https://github.com/o/r/pull/9"
				return &runner.CoderResult{Status: "success", PRUrl: &url}, nil
			}
		}},
		{name: "wrong branch", wantCoder: 1, change: func(h *featureArchiveHarness) {
			h.coder.step = func(int, string, string) (*runner.CoderResult, error) {
				branch := "spec/archive-milestone-7"
				return &runner.CoderResult{Status: "success", Branch: &branch}, nil
			}
		}},
		{name: "checkout moved", wantCoder: 1, change: func(h *featureArchiveHarness) { h.checkout.HeadSHA = publishedSHA(3) }},
		{name: "unrelated edit", want: ErrFeatureArchiveScope, wantCoder: 1, wantScope: 1, change: func(h *featureArchiveHarness) {
			h.scope = gitobject.ArchiveScope{Unexpected: []string{"README.md"}}
		}},
		{name: "unreadable scope", want: ErrFeatureArchiveScope, wantCoder: 1, wantScope: 1, change: func(h *featureArchiveHarness) {
			h.scopeErr = gitobject.ErrScopeInput
		}},
		{name: "conflict", want: ErrFeatureArchiveConflict, wantCoder: 1, wantScope: 1, wantPublished: 1, change: func(h *featureArchiveHarness) {
			h.gate, h.failure = gateFailed, featureArchiveNoRepair
		}},
		{name: "head moved", wantCoder: 1, wantScope: 1, wantPublished: 1, change: func(h *featureArchiveHarness) { h.publishHead = publishedSHA(4) }},
		{name: "stale request", wantCoder: 1, wantScope: 1, wantPublished: 1, change: func(h *featureArchiveHarness) { h.beforeErr = errors.New("feature changed") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newFeatureArchiveHarness()
			tc.change(h)
			pub, err := h.run(t)
			if err == nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if pub != (FeatureArchivePublication{}) {
				t.Errorf("publication = %+v, want none", pub)
			}
			if h.coder.calls() != tc.wantCoder || len(h.scoped) != tc.wantScope || h.published != tc.wantPublished {
				t.Errorf("coder %d, scope %d, publish %d; want %d, %d, %d",
					h.coder.calls(), len(h.scoped), h.published, tc.wantCoder, tc.wantScope, tc.wantPublished)
			}
			if tc.name != "head moved" && tc.name != "stale request" && len(h.recorded) != 0 {
				t.Errorf("recorded intents = %v, want none", h.recorded)
			}
		})
	}
}

func TestFeatureArchiveScopeErrorListsBoundedPaths(t *testing.T) {
	var paths []string
	for i := 0; i < maxReportedScopePaths+2; i++ {
		paths = append(paths, "file-"+string(rune('a'+i)))
	}
	got := describeArchiveScope(gitobject.ArchiveScope{Unexpected: paths, Unsafe: 1})
	if !strings.HasSuffix(got, "file-j, 2 more, 1 unsafe names") || strings.Contains(got, "file-k") {
		t.Errorf("description = %q", got)
	}
}

func TestFeatureArchiveAssignmentValidation(t *testing.T) {
	check := func(context.Context) error { return nil }
	record := func(context.Context, string) error { return nil }
	for name, a := range map[string]FeatureArchiveAssignment{
		"no feature":       {Changes: []string{"a"}, Authorize: check, BeforePublish: record},
		"no changes":       {Feature: 7, Authorize: check, BeforePublish: record},
		"invalid change":   {Feature: 7, Changes: []string{"../a"}, Authorize: check, BeforePublish: record},
		"archive change":   {Feature: 7, Changes: []string{"archive"}, Authorize: check, BeforePublish: record},
		"no authorization": {Feature: 7, Changes: []string{"a"}, BeforePublish: record},
		"no intent record": {Feature: 7, Changes: []string{"a"}, Authorize: check},
	} {
		if _, err := a.validate(); err == nil {
			t.Errorf("%s: validate accepted %+v", name, a)
		}
	}
	changes, err := FeatureArchiveAssignment{Feature: 7, Changes: []string{"b", "a", "b"}, Authorize: check, BeforePublish: record}.validate()
	if err != nil || strings.Join(changes, ",") != "a,b" {
		t.Fatalf("changes = %v, %v", changes, err)
	}
}

func TestFeatureArchiveAuthorizationIsLimitedToTheArchiveRole(t *testing.T) {
	gate := newProviderGate(nil, nil, true, "claude", discardLogger())
	calls := 0
	authorize := func(context.Context) error {
		calls++
		return nil
	}
	ctx := context.WithValue(context.Background(), launchFeatureArchiveKey{}, authorize)
	for _, role := range []string{roleConflict, roleImplementation, roleReview, roleFix, roleArchive} {
		if err := gate.authorizeLaunch(ctx, role); !errors.Is(err, errFeatureArchiveLaunch) {
			t.Errorf("%s: err = %v, want %v", role, err, errFeatureArchiveLaunch)
		}
	}
	if err := gate.authorizeLaunch(context.Background(), roleFeatureArchive); !errors.Is(err, errFeatureArchiveLaunch) {
		t.Errorf("archive without grant: err = %v", err)
	}
	if err := gate.authorizeLaunch(ctx, roleFeatureArchive); err != nil || calls != 1 {
		t.Errorf("archive role: err = %v, calls = %d", err, calls)
	}
}

func TestFeatureArchivePublicationRefusesAutomaticConflictRepair(t *testing.T) {
	e := newRepairEnv(publishedSHA(2), publishedSHA(2))
	r := e.repairer("")
	coderCalls := 0
	r.newCoder = func(int) runner.Coder {
		coderCalls++
		return &scriptedCoder{step: func(int, string, string) (*runner.CoderResult, error) { return success() }}
	}
	created := 0
	pub := publish(context.Background(), publishRequest{
		repo: "o/r", registry: newPRRegistry(), checkout: git.VerifiedCheckout{Branch: featureArchiveTestBranch, HeadSHA: publishedSHA(2)},
		beforeRepair: refuseFeatureArchiveRepair,
		beforeCreate: func(context.Context, string) error { created++; return nil },
	}, r)
	if !pub.gateStopped() || pub.gate != gateFailed || r.failure != featureArchiveNoRepair {
		t.Fatalf("publication = %+v, failure %q", pub, r.failure)
	}
	if coderCalls != 0 || created != 0 || len(e.pushes) != 0 {
		t.Errorf("coder %d, create %d, pushes %v; want no repair or publication", coderCalls, created, e.pushes)
	}
	if err := featureArchiveGateError(pub, r.failure); !errors.Is(err, ErrFeatureArchiveConflict) {
		t.Errorf("gate error = %v", err)
	}
}

func TestFeatureArchivePublicationStopsWhenIntentCannotBeRecorded(t *testing.T) {
	e := newRepairEnv(publishedSHA(2))
	stale := errors.New("feature changed")
	var heads []string
	pub := publish(context.Background(), publishRequest{
		repo: "o/r", registry: newPRRegistry(), checkout: git.VerifiedCheckout{Branch: featureArchiveTestBranch, HeadSHA: publishedSHA(2)},
		beforeRepair: refuseFeatureArchiveRepair,
		beforeCreate: func(_ context.Context, head string) error { heads = append(heads, head); return stale },
	}, e.repairer(""))
	if !errors.Is(pub.err, stale) || pub.url != "" || pub.watched != "" {
		t.Fatalf("publication = %+v", pub)
	}
	if len(heads) != 1 || heads[0] != publishedSHA(2) {
		t.Errorf("intent heads = %v", heads)
	}
}

func TestFeatureArchiveBranchesStayOutsideAutomatedWrites(t *testing.T) {
	for _, branch := range []string{featureArchiveTestBranch, "spec/archive-feature-", "spec/archive-feature-x"} {
		if automationAdmitsBranch(branch, 0) {
			t.Errorf("%s admitted for automated writes", branch)
		}
	}
	if !automationAdmitsBranch("feat/issue-7-x", 0) || !automationAdmitsBranch("spec/archive-milestone-2", 2) {
		t.Error("issue or milestone archive branch refused")
	}
	s := snap("CONFLICTING", "OPEN", publishedSHA(2))
	s.HeadRefName, s.Labels = featureArchiveTestBranch, []string{"agent:claude"}
	if _, eligible := readyRepairLabels(s); eligible {
		t.Error("Feature archive PR is eligible for Ready repair")
	}
	pr := publishedPR{repo: "o/r", url: s.URL, branch: featureArchiveTestBranch}
	if err := pr.admit(s, publishedSHA(2)); !errors.Is(err, errPRWriteBlocked) {
		t.Errorf("admit = %v, want %v", err, errPRWriteBlocked)
	}
	reconciler := &conflictReconciler{repo: "o/r"}
	listed := github.PullRequest{
		Number: s.Number, URL: s.URL, HeadRepo: "o/r", HeadRef: featureArchiveTestBranch, BaseRef: "main", HeadSHA: publishedSHA(2),
		DraftKnown: true, Labels: []string{"agent:claude"},
	}
	if reconciler.tracked(listed) {
		t.Error("idle reconciliation tracks the Feature archive PR")
	}
	listed.HeadRef = "feat/issue-7-x"
	if !reconciler.tracked(listed) {
		t.Error("idle reconciliation ignores an attributed issue PR")
	}
}

func TestFeatureArchivePROptionsHaveNoReleaseSideEffects(t *testing.T) {
	title, body := " spec: archive ", "body"
	opts := featureArchivePROptions(7, &runner.CoderResult{PRTitle: &title, PRBody: &body, Summary: "done"}, runner.NewSubprocessCoder(config.AgentConfig{}, runner.SubprocessOptions{}))
	if opts.Milestone != "" || opts.IssueNumber != 0 || opts.Draft {
		t.Errorf("options = %+v, want no milestone, issue or Draft", opts)
	}
	if got := ensurePRTitle(opts.Title, opts.IssueTitle, opts.IssueNumber); got != "spec: archive" {
		t.Errorf("title = %q", got)
	}
	opts = featureArchivePROptions(7, &runner.CoderResult{}, runner.NewSubprocessCoder(config.AgentConfig{}, runner.SubprocessOptions{}))
	if got := ensurePRTitle(opts.Title, opts.IssueTitle, opts.IssueNumber); got != "spec: archive OpenSpec changes for Feature #7" {
		t.Errorf("fallback title = %q", got)
	}
}

func TestFeatureArchivePromptBytes(t *testing.T) {
	dir := t.TempDir()
	skill := filepath.Join(dir, config.DefaultArchiveSkill)
	if err := os.MkdirAll(filepath.Dir(skill), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skill, []byte("ARCHIVE SKILL {{.Title}}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	render, err := buildFeatureArchivePrompt(discardLogger(), &config.Config{}, dir, 7, []string{"zeta", "alpha"}, time.Date(2026, time.December, 29, 23, 0, 0, 0, time.Local))
	if err != nil {
		t.Fatal(err)
	}
	if render.assignment.date != "2026-12-29" || strings.Join(render.assignment.changes, ",") != "alpha,zeta" {
		t.Errorf("assignment = %+v", render.assignment)
	}
	checkPrompt(t, "feature-archive", render.prompt)
	embedded, err := buildFeatureArchivePrompt(discardLogger(), &config.Config{}, t.TempDir(), 7, []string{"alpha"}, time.Now())
	if err != nil || !strings.HasPrefix(embedded.prompt, "# Archive OpenSpec changes\n") {
		t.Errorf("embedded archive procedure = %q, %v", embedded.prompt, err)
	}
	if _, err := buildFeatureArchivePrompt(discardLogger(), &config.Config{ArchiveSkill: "missing.md"}, t.TempDir(), 7, []string{"alpha"}, time.Now()); err == nil {
		t.Error("missing explicit skill accepted")
	}
}
