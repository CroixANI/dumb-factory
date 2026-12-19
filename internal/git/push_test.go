package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"

	"dumb-factory/internal/git/gittest"
	"dumb-factory/internal/hostcmd"
)

// pushScript scripts the repository state and the answers to the commands
// push.go adds on top of the checkout verification.
type pushScript struct {
	checkout checkoutState
	// ahead is the output of rev-list --count; aheadErr makes it fail.
	ahead    string
	aheadErr error
	// pushErr and upstreamErr make the push and the tracking setup fail.
	pushErr     error
	upstreamErr error
	// lsRemote and lsRemoteErr answer the single read that confirms an
	// uncertain push; the default is an empty listing.
	lsRemote    string
	lsRemoteErr error
}

func cleanPush(ahead string) pushScript {
	return pushScript{checkout: cleanCheckout(), ahead: ahead}
}

func (p pushScript) git() *scriptedGit {
	inner := p.checkout.git()
	return &scriptedGit{respond: func(command string) (string, error) {
		switch {
		case strings.HasPrefix(command, "rev-list --count"):
			return p.ahead, p.aheadErr
		case strings.HasPrefix(command, "push "):
			return "", p.pushErr
		case strings.HasPrefix(command, "ls-remote "):
			return p.lsRemote, p.lsRemoteErr
		case strings.HasPrefix(command, "branch --set-upstream-to="):
			return "", p.upstreamErr
		}
		return inner.respond(command)
	}}
}

func pushed(g *scriptedGit) []string {
	var out []string
	for _, c := range g.recorded() {
		if strings.HasPrefix(c, "push ") {
			out = append(out, c)
		}
	}
	return out
}

func discardLogger() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})), &buf
}

func TestPushNewBranchRunsExactCommandsInOrder(t *testing.T) {
	g := cleanPush("2").git()
	logger, logs := discardLogger()
	co, err := NewChecker(g.run).PushNewBranch(context.Background(), "o/r", "/w", "", "", logger)
	if err != nil {
		t.Fatalf("PushNewBranch: %v", err)
	}
	if co != (VerifiedCheckout{Branch: "feat/x", HeadSHA: checkoutSHA}) {
		t.Errorf("checkout = %+v", co)
	}
	want := append(append([]string{
		"symbolic-ref --quiet HEAD",
		"status --porcelain",
		"rev-parse --verify --end-of-options refs/heads/feat/x^{commit}",
	}, originCommands...),
		"rev-list --count refs/remotes/origin/main.."+checkoutSHA,
		"push origin "+checkoutSHA+"^{commit}:refs/heads/feat/x",
		"branch --set-upstream-to=refs/remotes/origin/feat/x feat/x",
	)
	if got := g.recorded(); !reflect.DeepEqual(got, want) {
		t.Errorf("commands = %q, want %q", got, want)
	}
	for _, msg := range []string{"pushing branch from host", "commits_ahead=2", "head=" + checkoutSHA} {
		if !strings.Contains(logs.String(), msg) {
			t.Errorf("log missing %q: %s", msg, logs.String())
		}
	}
}

func TestPushNewBranchRefusals(t *testing.T) {
	with := func(mutate func(*pushScript)) pushScript {
		p := cleanPush("1")
		mutate(&p)
		return p
	}
	tests := []struct {
		name   string
		script pushScript
		want   string
		expect string
		branch string
	}{
		{"dirty tree", with(func(p *pushScript) { p.checkout.status = " M f.go" }), "refusing to publish: working tree has uncommitted changes", "", ""},
		{"detached HEAD", with(func(p *pushScript) { p.checkout.ref = "" }), "refusing to publish: refusing detached HEAD", "", ""},
		{"protected checkout", with(func(p *pushScript) { p.checkout.ref = "refs/heads/main" }), "refusing to publish: refusing checked-out branch", "", ""},
		{"foreign origin", with(func(p *pushScript) { p.checkout.origin = "git@github.com:evil/r.git" }), "origin fetch URL does not match configured repository o/r", "", ""},
		{"foreign push url", with(func(p *pushScript) { p.checkout.pushOrigin = "https://github.com/other/repo.git" }), "origin push URL does not match configured repository o/r", "", ""},
		{"reported branch mismatch", cleanPush("1"), `refusing to publish: reported branch "feat/y" does not match`, "", "feat/y"},
		{"unexpected head", cleanPush("1"), `refusing to publish "feat/x": expected head ` + strings.Repeat("a", 40) + ", found " + checkoutSHA, strings.Repeat("a", 40), ""},
		{"zero commits ahead", cleanPush("0"), `branch "feat/x" has no commits ahead of origin/main`, "", ""},
		{"unparsable count", cleanPush("many"), `branch "feat/x" has no commits ahead of origin/main`, "", ""},
		{"empty count", cleanPush(""), `branch "feat/x" has no commits ahead of origin/main`, "", ""},
		{"negative count", cleanPush("-1"), `branch "feat/x" has no commits ahead of origin/main`, "", ""},
		{"count command failure", with(func(p *pushScript) { p.aheadErr = errors.New("unknown revision") }), `check commits ahead of origin/main on "feat/x": unknown revision`, "", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			g := tc.script.git()
			co, err := NewChecker(g.run).PushNewBranch(context.Background(), "o/r", "/w", tc.branch, tc.expect, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want containing %q", err, tc.want)
			}
			if co != (VerifiedCheckout{}) {
				t.Errorf("checkout = %+v on refusal", co)
			}
			if p := pushed(g); len(p) != 0 {
				t.Errorf("push must not run: %v", p)
			}
			for _, c := range g.recorded() {
				if strings.HasPrefix(c, "branch --set-upstream-to") {
					t.Errorf("tracking set after refusal: %v", g.recorded())
				}
			}
		})
	}
}

func TestPushNewBranchExpectedHeadIgnoresCase(t *testing.T) {
	g := cleanPush("1").git()
	if _, err := NewChecker(g.run).PushNewBranch(context.Background(), "o/r", "/w", "feat/x", strings.ToUpper(checkoutSHA), nil); err != nil {
		t.Fatalf("PushNewBranch: %v", err)
	}
	if len(pushed(g)) != 1 {
		t.Errorf("expected one push, got %v", g.recorded())
	}
}

func TestPushNewBranchPushFailureWrapsAndSkipsTracking(t *testing.T) {
	pushErr := errors.New("rejected")
	p := cleanPush("1")
	p.pushErr = pushErr
	g := p.git()
	co, err := NewChecker(g.run).PushNewBranch(context.Background(), "o/r", "/w", "feat/x", "", nil)
	if !errors.Is(err, pushErr) || err.Error() != "git push origin feat/x: rejected" || co != (VerifiedCheckout{}) {
		t.Fatalf("PushNewBranch = %+v, %v", co, err)
	}
	for _, c := range g.recorded() {
		if strings.HasPrefix(c, "branch --set-upstream-to") {
			t.Errorf("tracking set after failed push: %v", g.recorded())
		}
	}
}

func TestPushNewBranchTrackingFailureIsBestEffort(t *testing.T) {
	p := cleanPush("1")
	p.upstreamErr = errors.New("cannot set upstream")
	logger, logs := discardLogger()
	co, err := NewChecker(p.git().run).PushNewBranch(context.Background(), "o/r", "/w", "feat/x", "", logger)
	if err != nil || co.HeadSHA != checkoutSHA {
		t.Fatalf("PushNewBranch = %+v, %v", co, err)
	}
	if !strings.Contains(logs.String(), "could not set upstream for published branch") {
		t.Errorf("warning missing: %s", logs.String())
	}
}

func TestPushNewBranchCancellationReachesPush(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	p := cleanPush("1")
	g := p.git()
	respond := g.respond
	g.respond = func(command string) (string, error) {
		if strings.HasPrefix(command, "push ") {
			cancel()
			return "", context.Canceled
		}
		return respond(command)
	}
	_, err := NewChecker(g.run).PushNewBranch(ctx, "o/r", "/w", "feat/x", "", nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestPushBranchRunsExactCommandsInOrder(t *testing.T) {
	g := cleanPush("2").git()
	logger, logs := discardLogger()
	head, err := NewChecker(g.run).PushBranch(context.Background(), "o/r", "/w", " feat/x ", checkoutSHA, logger)
	if err != nil || head != checkoutSHA {
		t.Fatalf("PushBranch = %q, %v", head, err)
	}
	want := append(append([]string{
		"symbolic-ref --quiet HEAD",
		"status --porcelain",
		"rev-parse --verify --end-of-options refs/heads/feat/x^{commit}",
	}, originCommands...),
		"rev-list --count refs/remotes/origin/feat/x.."+checkoutSHA,
		"push origin "+checkoutSHA+"^{commit}:refs/heads/feat/x",
	)
	if got := g.recorded(); !reflect.DeepEqual(got, want) {
		t.Errorf("commands = %q, want %q", got, want)
	}
	if !strings.Contains(logs.String(), "pushing branch updates from host") {
		t.Errorf("log missing: %s", logs.String())
	}
}

func TestPushBranchRefusals(t *testing.T) {
	for _, branch := range []string{"", "HEAD", "main", "master", "-f", "feat/x:main", "+feat/x", "refs/heads/main", "a..b"} {
		t.Run("invalid "+branch, func(t *testing.T) {
			g := cleanPush("1").git()
			_, err := NewChecker(g.run).PushBranch(context.Background(), "o/r", "/w", branch, "", nil)
			if err == nil || !strings.HasPrefix(err.Error(), "refusing to push: ") {
				t.Fatalf("err = %v", err)
			}
			if got := g.recorded(); len(got) != 0 {
				t.Errorf("unexpected git calls: %v", got)
			}
		})
	}

	with := func(mutate func(*pushScript)) pushScript {
		p := cleanPush("1")
		mutate(&p)
		return p
	}
	refusals := map[string]pushScript{
		"dirty tree":         with(func(p *pushScript) { p.checkout.status = " M file.go" }),
		"wrong checkout":     with(func(p *pushScript) { p.checkout.ref = "refs/heads/feat/other" }),
		"detached HEAD":      with(func(p *pushScript) { p.checkout.ref = "" }),
		"protected checkout": with(func(p *pushScript) { p.checkout.ref = "refs/heads/main" }),
		"foreign origin":     with(func(p *pushScript) { p.checkout.origin = "git@github.com:evil/r.git" }),
		"foreign push url":   with(func(p *pushScript) { p.checkout.pushOrigin = "https://github.com/evil/r" }),
		"no new commits":     cleanPush("0"),
		"unparsable count":   cleanPush("lots"),
		"empty count":        cleanPush(""),
		"negative count":     cleanPush("-3"),
	}
	for name, p := range refusals {
		t.Run(name, func(t *testing.T) {
			g := p.git()
			head, err := NewChecker(g.run).PushBranch(context.Background(), "o/r", "/w", "feat/x", "", nil)
			if err == nil || head != "" {
				t.Fatalf("PushBranch = %q, %v; want refusal", head, err)
			}
			if got := pushed(g); len(got) != 0 {
				t.Errorf("push must not run: %v", got)
			}
		})
	}

	t.Run("unexpected head", func(t *testing.T) {
		g := cleanPush("1").git()
		other := strings.Repeat("b", 40)
		_, err := NewChecker(g.run).PushBranch(context.Background(), "o/r", "/w", "feat/x", other, nil)
		want := `refusing to push "feat/x": expected head ` + other + ", found " + checkoutSHA
		if err == nil || err.Error() != want {
			t.Fatalf("err = %v, want %q", err, want)
		}
		if got := pushed(g); len(got) != 0 {
			t.Errorf("push must not run: %v", got)
		}
	})
	t.Run("no new commits message", func(t *testing.T) {
		_, err := NewChecker(cleanPush("0").git().run).PushBranch(context.Background(), "o/r", "/w", "feat/x", "", nil)
		if want := `branch "feat/x" has no new commits ahead of origin/feat/x`; err == nil || err.Error() != want {
			t.Fatalf("err = %v, want %q", err, want)
		}
	})
}

func TestPushBranchExpectedHeadIgnoresCase(t *testing.T) {
	g := cleanPush("1").git()
	head, err := NewChecker(g.run).PushBranch(context.Background(), "o/r", "/w", "feat/x", strings.ToUpper(checkoutSHA), nil)
	if err != nil || head != checkoutSHA {
		t.Fatalf("PushBranch = %q, %v", head, err)
	}
}

func TestPushBranchPushesWhenRemoteBranchIsUnknown(t *testing.T) {
	p := cleanPush("")
	p.aheadErr = errors.New("unknown revision")
	g := p.git()
	logger, logs := discardLogger()
	head, err := NewChecker(g.run).PushBranch(context.Background(), "o/r", "/w", "feat/x", "", logger)
	if err != nil || head != checkoutSHA {
		t.Fatalf("PushBranch = %q, %v", head, err)
	}
	if len(pushed(g)) != 1 {
		t.Errorf("expected one push, calls = %v", g.recorded())
	}
	if !strings.Contains(logs.String(), "could not count commits ahead of remote branch; pushing anyway") {
		t.Errorf("debug log missing: %s", logs.String())
	}
}

func TestPushBranchWrapsPushError(t *testing.T) {
	pushErr := errors.New("rejected")
	p := cleanPush("1")
	p.pushErr = pushErr
	head, err := NewChecker(p.git().run).PushBranch(context.Background(), "o/r", "/w", "feat/x", "", nil)
	if !errors.Is(err, pushErr) || head != "" || err.Error() != "git push origin feat/x: rejected" {
		t.Fatalf("PushBranch = %q, %v", head, err)
	}
}

func TestPushBranchCancellationDuringPush(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	g := cleanPush("1").git()
	respond := g.respond
	g.respond = func(command string) (string, error) {
		if strings.HasPrefix(command, "push ") {
			cancel()
			return "", ctx.Err()
		}
		return respond(command)
	}
	head, err := NewChecker(g.run).PushBranch(ctx, "o/r", "/w", "feat/x", "", nil)
	if !errors.Is(err, context.Canceled) || head != "" {
		t.Fatalf("PushBranch = %q, %v; want context.Canceled", head, err)
	}
}

func TestPushRefspecPinsCommit(t *testing.T) {
	if got, want := pushRefspec(checkoutSHA, "feat/x"), checkoutSHA+"^{commit}:refs/heads/feat/x"; got != want {
		t.Errorf("pushRefspec = %q, want %q", got, want)
	}
}

// TestPushPathsAreIndependent runs both push paths on Checkers with different
// fake runners at once under the race detector: scripts, calls and results
// are never shared.
func TestPushPathsAreIndependent(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		branch := fmt.Sprintf("feat/%d", i)
		sha := strings.Repeat(fmt.Sprintf("%x", i+1), 40)
		script := cleanPush("1")
		script.checkout.ref = BranchRef(branch)
		script.checkout.sha = sha
		g := script.git()
		checker := NewChecker(g.run)

		wg.Add(2)
		go func() {
			defer wg.Done()
			co, err := checker.PushNewBranch(context.Background(), "o/r", "/w", branch, "", nil)
			if err != nil || co.Branch != branch || co.HeadSHA != sha {
				t.Errorf("%s: PushNewBranch = %+v, %v", branch, co, err)
			}
		}()
		go func() {
			defer wg.Done()
			head, err := checker.PushBranch(context.Background(), "o/r", "/w", branch, sha, nil)
			if err != nil || head != sha {
				t.Errorf("%s: PushBranch = %q, %v", branch, head, err)
			}
		}()
	}
	refused := cleanPush("0")
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			if _, err := NewChecker(refused.git().run).PushNewBranch(context.Background(), "o/r", "/w", "", "", nil); err == nil {
				t.Error("zero-ahead publication accepted")
			}
		}()
		go func() {
			defer wg.Done()
			if _, err := NewChecker(refused.git().run).PushBranch(context.Background(), "o/r", "/w", "feat/x", "", nil); err == nil {
				t.Error("zero-ahead push accepted")
			}
		}()
	}
	wg.Wait()
}

// publishFixture is a real clone whose origin is a bare repository on disk.
// Checker runners built by runner report the GitHub URL for origin so that
// the identity checks pass while pushes still reach the bare repository.
type publishFixture struct {
	dir, remote string
	run         Runner
	pushes      *int
}

func newPublishFixture(t *testing.T, beforePush func(workDir string)) publishFixture {
	t.Helper()
	dir, remote := gittest.NewOriginClone(t)
	gittest.Git(t, dir, false, "checkout", "-q", "-b", "feat/x")
	pushes := new(int)
	run := func(ctx context.Context, workDir string, args ...string) (string, error) {
		if len(args) >= 2 && args[0] == "remote" && args[1] == "get-url" {
			return "https://github.com/o/r.git", nil
		}
		if args[0] == "push" {
			*pushes++
			if beforePush != nil {
				beforePush(workDir)
			}
		}
		return hostcmd.Git(ctx, workDir, args...)
	}
	return publishFixture{dir: dir, remote: remote, run: run, pushes: pushes}
}

func (f publishFixture) commit(t *testing.T, name string) string {
	t.Helper()
	gittest.WriteFile(t, f.dir, name, name+"\n")
	return gittest.CommitAll(t, f.dir, name)
}

func TestPushNewBranchRealGit(t *testing.T) {
	f := newPublishFixture(t, nil)
	ctx := context.Background()
	c := NewChecker(f.run)

	// No commit ahead of origin/main yet.
	if _, err := c.PushNewBranch(ctx, "o/r", f.dir, "feat/x", "", nil); err == nil ||
		!strings.Contains(err.Error(), `branch "feat/x" has no commits ahead of origin/main`) {
		t.Fatalf("no-commit publication: %v", err)
	}
	if *f.pushes != 0 {
		t.Fatalf("pushed without commits: %d", *f.pushes)
	}

	head := f.commit(t, "a.txt")
	if _, err := c.PushNewBranch(ctx, "o/r", f.dir, "feat/x", strings.Repeat("c", 40), nil); err == nil || *f.pushes != 0 {
		t.Fatalf("wrong expected head: err=%v pushes=%d", err, *f.pushes)
	}
	co, err := c.PushNewBranch(ctx, "o/r", f.dir, "", strings.ToUpper(head), nil)
	if err != nil {
		t.Fatal(err)
	}
	if co != (VerifiedCheckout{Branch: "feat/x", HeadSHA: head}) {
		t.Errorf("checkout = %+v", co)
	}
	if got := gittest.Git(t, f.remote, false, "rev-parse", "refs/heads/feat/x"); got != head {
		t.Errorf("published %s, want %s", got, head)
	}
	if got := gittest.Git(t, f.dir, false, "rev-parse", "--symbolic-full-name", "@{upstream}"); got != "refs/remotes/origin/feat/x" {
		t.Errorf("upstream = %q", got)
	}
}

// TestPushNewBranchPinsVerifiedCommitRealGit moves the branch and plants a ref
// named after the verified SHA between verification and push: the remote must
// still receive exactly the verified commit.
func TestPushNewBranchPinsVerifiedCommitRealGit(t *testing.T) {
	var f publishFixture
	moved := false
	f = newPublishFixture(t, func(workDir string) {
		if moved {
			return
		}
		moved = true
		verified := gittest.Git(t, workDir, false, "rev-parse", "HEAD")
		f.commit(t, "local-change-before-push.txt")
		gittest.Git(t, workDir, false, "update-ref", "refs/heads/"+verified, "HEAD")
	})
	verified := f.commit(t, "a.txt")

	co, err := NewChecker(f.run).PushNewBranch(context.Background(), "o/r", f.dir, "feat/x", verified, nil)
	if err != nil {
		t.Fatal(err)
	}
	if co.HeadSHA != verified {
		t.Fatalf("returned %s, want verified %s", co.HeadSHA, verified)
	}
	if got := gittest.Git(t, f.remote, false, "rev-parse", "refs/heads/feat/x"); got != verified {
		t.Fatalf("published %s, want verified head %s", got, verified)
	}
	if now := gittest.Git(t, f.dir, false, "rev-parse", "HEAD"); now == verified {
		t.Fatal("fixture did not move the branch during the push")
	}
}

func TestPushNewBranchRejectsForeignPushURLRealGit(t *testing.T) {
	f := newPublishFixture(t, nil)
	f.commit(t, "a.txt")
	foreign := func(ctx context.Context, workDir string, args ...string) (string, error) {
		if len(args) >= 3 && args[0] == "remote" && args[1] == "get-url" && args[2] == "--push" {
			return "https://github.com/other/repo.git", nil
		}
		return f.run(ctx, workDir, args...)
	}
	_, err := NewChecker(foreign).PushNewBranch(context.Background(), "o/r", f.dir, "feat/x", "", nil)
	if err == nil || !strings.Contains(err.Error(), "origin push URL does not match configured repository o/r") {
		t.Fatalf("err = %v", err)
	}
	if *f.pushes != 0 {
		t.Fatalf("pushed to a foreign destination")
	}
	if got := gittest.Git(t, f.remote, true, "rev-parse", "--verify", "-q", "refs/heads/feat/x"); got != "" {
		t.Fatalf("remote received %s", got)
	}
}

func TestPushBranchRealGit(t *testing.T) {
	var f publishFixture
	moved := false
	f = newPublishFixture(t, func(workDir string) {
		// The first update push finds the branch moved after verification.
		if !moved {
			return
		}
		moved = false
		verified := gittest.Git(t, workDir, false, "rev-parse", "HEAD")
		f.commit(t, "late.txt")
		gittest.Git(t, workDir, false, "update-ref", "refs/heads/"+verified, "HEAD")
	})
	ctx := context.Background()
	c := NewChecker(f.run)

	head := f.commit(t, "a.txt")
	if _, err := c.PushNewBranch(ctx, "o/r", f.dir, "feat/x", head, nil); err != nil {
		t.Fatal(err)
	}

	// Nothing new since the publication: refused, no push.
	pushesBefore := *f.pushes
	if got, err := c.PushBranch(ctx, "o/r", f.dir, "feat/x", "", nil); err == nil || got != "" || *f.pushes != pushesBefore {
		t.Fatalf("no-op push: %q, %v, pushes=%d", got, err, *f.pushes)
	}

	fix := f.commit(t, "fix.txt")
	if _, err := c.PushBranch(ctx, "o/r", f.dir, "feat/x", head, nil); err == nil || *f.pushes != pushesBefore {
		t.Fatalf("stale expected head accepted: err=%v pushes=%d", err, *f.pushes)
	}
	moved = true
	got, err := c.PushBranch(ctx, "o/r", f.dir, "feat/x", strings.ToUpper(fix), nil)
	if err != nil || got != fix {
		t.Fatalf("PushBranch = %q, %v; want %s", got, err, fix)
	}
	if remote := gittest.Git(t, f.remote, false, "rev-parse", "refs/heads/feat/x"); remote != fix {
		t.Fatalf("remote head %s, want verified %s", remote, fix)
	}

	// A diverged remote is never overwritten.
	gittest.Git(t, f.dir, false, "checkout", "-q", "-b", "external", fix+"^{commit}")
	external := f.commit(t, "external.txt")
	gittest.Git(t, f.dir, false, "push", "-q", "origin", "refs/heads/external:refs/heads/feat/x")
	gittest.Git(t, f.dir, false, "checkout", "-q", "feat/x")
	pushesBefore = *f.pushes
	if got, err := c.PushBranch(ctx, "o/r", f.dir, "feat/x", "", nil); err == nil || got != "" || *f.pushes != pushesBefore+1 {
		t.Fatalf("diverged push: %q, %v, pushes=%d", got, err, *f.pushes)
	}
	if remote := gittest.Git(t, f.remote, false, "rev-parse", "refs/heads/feat/x"); remote != external {
		t.Fatalf("non-fast-forward update changed remote head from %s to %s", external, remote)
	}
}

// TestPushBranchUnknownRemoteBranchRealGit covers the one tolerated failure:
// the ahead count cannot be computed because origin/<branch> is unknown
// locally, so git push decides.
func TestPushBranchUnknownRemoteBranchRealGit(t *testing.T) {
	f := newPublishFixture(t, nil)
	head := f.commit(t, "a.txt")
	got, err := NewChecker(f.run).PushBranch(context.Background(), "o/r", f.dir, "feat/x", "", nil)
	if err != nil || got != head {
		t.Fatalf("PushBranch = %q, %v", got, err)
	}
	if remote := gittest.Git(t, f.remote, false, "rev-parse", "refs/heads/feat/x"); remote != head {
		t.Fatalf("remote head %s, want %s", remote, head)
	}
}
