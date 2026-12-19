package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"dumb-factory/internal/git/gittest"
)

const (
	reconcileOldSHA   = "fedcba9876543210fedcba9876543210fedcba98"
	reconcileOtherSHA = "1111111111111111111111111111111111111111"
	lsRemoteCommand   = "ls-remote --refs origin refs/heads/feat/x"
	reconcileSecret   = "ghp_topsecrettoken"
)

// pushPath runs one of the two publishing paths on a Checker and reports the
// error and the SHA the path says it pushed.
type pushPath struct {
	name string
	run  func(ctx context.Context, c Checker, logger *bytes.Buffer) (string, error)
}

func pushPaths() []pushPath {
	return []pushPath{
		{"PushNewBranch", func(ctx context.Context, c Checker, logs *bytes.Buffer) (string, error) {
			logger, buf := discardLogger()
			co, err := c.PushNewBranch(ctx, "o/r", "/w", "feat/x", "", logger)
			logs.Write(buf.Bytes())
			return co.HeadSHA, err
		}},
		{"PushBranch", func(ctx context.Context, c Checker, logs *bytes.Buffer) (string, error) {
			logger, buf := discardLogger()
			head, err := c.PushBranch(ctx, "o/r", "/w", "feat/x", "", logger)
			logs.Write(buf.Bytes())
			return head, err
		}},
	}
}

// gitAfterPush wraps the scripted git so a test can change the answers to
// commands issued after the push ran. hook sees every command together with
// whether the push has executed and returns handled=true to answer itself.
func (p pushScript) gitAfterPush(hook func(command string, pushed bool) (out string, err error, handled bool)) *scriptedGit {
	g := p.git()
	inner := g.respond
	pushed := false
	g.respond = func(command string) (string, error) {
		if out, err, handled := hook(command, pushed); handled {
			if strings.HasPrefix(command, "push ") {
				pushed = true
			}
			return out, err
		}
		if strings.HasPrefix(command, "push ") {
			pushed = true
		}
		return inner(command)
	}
	return g
}

func lsRemoteLine(sha, ref string) string { return sha + "\t" + ref }

func commandsAfterPush(g *scriptedGit) []string {
	calls := g.recorded()
	for i, c := range calls {
		if strings.HasPrefix(c, "push ") {
			return calls[i+1:]
		}
	}
	return nil
}

func countPrefix(calls []string, prefix string) int {
	n := 0
	for _, c := range calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

// A push that git reports as failed but that reached origin is confirmed by
// exactly one bounded read of the exact branch ref; nothing is pushed twice.
func TestPushLostResponseConfirmedByOneRemoteRead(t *testing.T) {
	for _, path := range pushPaths() {
		t.Run(path.name, func(t *testing.T) {
			p := cleanPush("1")
			p.pushErr = errors.New("connection reset by peer")
			p.lsRemote = lsRemoteLine(checkoutSHA, "refs/heads/feat/x")
			g := p.git()
			var logs bytes.Buffer
			head, err := path.run(context.Background(), NewChecker(g.run), &logs)
			if err != nil || head != checkoutSHA {
				t.Fatalf("push = %q, %v; want confirmed %s", head, err, checkoutSHA)
			}
			if n := len(pushed(g)); n != 1 {
				t.Errorf("pushes = %d, want exactly 1", n)
			}
			want := append(append([]string(nil), originCommands...), lsRemoteCommand)
			if path.name == "PushNewBranch" {
				want = append(want, "branch --set-upstream-to=refs/remotes/origin/feat/x feat/x")
			}
			if got := commandsAfterPush(g); !reflect.DeepEqual(got, want) {
				t.Errorf("commands after push = %q, want %q", got, want)
			}
			if !strings.Contains(logs.String(), "origin confirms the branch is at the pushed commit") {
				t.Errorf("confirmation not logged: %s", logs.String())
			}
			if strings.Contains(logs.String(), "connection reset") {
				t.Errorf("push error text logged: %s", logs.String())
			}
		})
	}
}

// Anything short of one exact, valid, pinned match keeps the original push
// error and never pushes again.
func TestPushLostResponseUnconfirmedKeepsOriginalError(t *testing.T) {
	wrongRef := lsRemoteLine(checkoutSHA, "refs/heads/feat/x2")
	tailDecoy := lsRemoteLine(checkoutSHA, "refs/heads/other/refs/heads/feat/x")
	exact := lsRemoteLine(checkoutSHA, "refs/heads/feat/x")
	tests := []struct {
		name   string
		output string
		err    error
	}{
		{"branch absent", "", nil},
		{"unchanged old commit", lsRemoteLine(reconcileOldSHA, "refs/heads/feat/x"), nil},
		{"moved by another actor", lsRemoteLine(reconcileOtherSHA, "refs/heads/feat/x"), nil},
		{"wrong ref name", wrongRef, nil},
		{"tail-matching decoy ref", tailDecoy, nil},
		{"different namespace", lsRemoteLine(checkoutSHA, "refs/tags/feat/x"), nil},
		{"abbreviated sha", lsRemoteLine(checkoutSHA[:12], "refs/heads/feat/x"), nil},
		{"upper-case sha", lsRemoteLine(strings.ToUpper(checkoutSHA), "refs/heads/feat/x"), nil},
		{"non-hex sha", lsRemoteLine(strings.Repeat("z", 40), "refs/heads/feat/x"), nil},
		{"wrong length sha", lsRemoteLine(checkoutSHA+"0", "refs/heads/feat/x"), nil},
		{"missing tab", checkoutSHA + " refs/heads/feat/x", nil},
		{"extra field", exact + "\textra", nil},
		{"no sha", "\trefs/heads/feat/x", nil},
		{"prose", "everything is fine", nil},
		{"duplicate exact lines", exact + "\n" + exact, nil},
		{"conflicting exact lines", exact + "\n" + lsRemoteLine(reconcileOtherSHA, "refs/heads/feat/x"), nil},
		{"exact line next to malformed line", exact + "\ngarbage", nil},
		{"exact line next to blank-sha line", exact + "\n\trefs/heads/zzz", nil},
		{"read failure", "", errors.New("fatal: could not read from remote repository")},
		{"read failure with output", exact, errors.New("exit status 128")},
	}
	for _, path := range pushPaths() {
		for _, tc := range tests {
			t.Run(path.name+"/"+tc.name, func(t *testing.T) {
				pushErr := errors.New("rejected")
				p := cleanPush("1")
				p.pushErr = pushErr
				p.lsRemote, p.lsRemoteErr = tc.output, tc.err
				g := p.git()
				var logs bytes.Buffer
				head, err := path.run(context.Background(), NewChecker(g.run), &logs)
				if err == nil || head != "" {
					t.Fatalf("push = %q, %v; want the push error", head, err)
				}
				if !errors.Is(err, pushErr) || err.Error() != "git push origin feat/x: rejected" {
					t.Errorf("err = %v, want the original wrapped push error", err)
				}
				if n := len(pushed(g)); n != 1 {
					t.Errorf("pushes = %d, want exactly 1", n)
				}
				if n := countPrefix(g.recorded(), "ls-remote "); n != 1 {
					t.Errorf("ls-remote calls = %d, want exactly 1", n)
				}
				if n := countPrefix(g.recorded(), "branch --set-upstream-to"); n != 0 {
					t.Errorf("tracking set for an unconfirmed push")
				}
			})
		}
	}
}

// A successful push never reads the remote.
func TestPushSuccessMakesNoRemoteRead(t *testing.T) {
	for _, path := range pushPaths() {
		t.Run(path.name, func(t *testing.T) {
			p := cleanPush("1")
			p.lsRemote = lsRemoteLine(checkoutSHA, "refs/heads/feat/x")
			g := p.git()
			var logs bytes.Buffer
			if _, err := path.run(context.Background(), NewChecker(g.run), &logs); err != nil {
				t.Fatal(err)
			}
			if n := countPrefix(g.recorded(), "ls-remote"); n != 0 {
				t.Errorf("ls-remote ran after a successful push: %v", g.recorded())
			}
			for _, after := range commandsAfterPush(g) {
				if strings.HasPrefix(after, "remote get-url") {
					t.Errorf("origin re-read after a successful push: %v", g.recorded())
				}
			}
		})
	}
}

// A pre-push refusal never reaches the reconciliation.
func TestPushRefusalsDoNotReconcile(t *testing.T) {
	for _, path := range pushPaths() {
		t.Run(path.name, func(t *testing.T) {
			p := cleanPush("0")
			p.pushErr = errors.New("rejected")
			p.lsRemote = lsRemoteLine(checkoutSHA, "refs/heads/feat/x")
			g := p.git()
			var logs bytes.Buffer
			if _, err := path.run(context.Background(), NewChecker(g.run), &logs); err == nil {
				t.Fatal("zero-ahead push accepted")
			}
			if n := countPrefix(g.recorded(), "ls-remote"); n != 0 {
				t.Errorf("ls-remote after a refusal: %v", g.recorded())
			}
		})
	}
}

// The origin identity is verified again after the failed push, and any
// change or unreadable origin stops the reconciliation before ls-remote.
func TestPushLostResponseRequiresOriginIdentity(t *testing.T) {
	foreign := "https://github.com/evil/r.git"
	tests := []struct {
		name string
		hook func(command string, pushed bool) (string, error, bool)
	}{
		{"fetch URL changed", func(command string, pushed bool) (string, error, bool) {
			if pushed && command == "remote get-url --all origin" {
				return foreign, nil, true
			}
			return "", nil, false
		}},
		{"push URL changed", func(command string, pushed bool) (string, error, bool) {
			if pushed && command == "remote get-url --push --all origin" {
				return foreign, nil, true
			}
			return "", nil, false
		}},
		{"second push URL foreign", func(command string, pushed bool) (string, error, bool) {
			if pushed && command == "remote get-url --push --all origin" {
				return "https://github.com/o/r.git\n" + foreign, nil, true
			}
			return "", nil, false
		}},
		{"non-github URL", func(command string, pushed bool) (string, error, bool) {
			if pushed && command == "remote get-url --all origin" {
				return "/srv/mirror.git", nil, true
			}
			return "", nil, false
		}},
		{"origin removed", func(command string, pushed bool) (string, error, bool) {
			if pushed && command == "remote get-url --all origin" {
				return "", nil, true
			}
			return "", nil, false
		}},
		{"origin unreadable", func(command string, pushed bool) (string, error, bool) {
			if pushed && strings.HasPrefix(command, "remote get-url") {
				return "", fmt.Errorf("fatal: %s", "https://user:"+reconcileSecret+"@github.com/o/r.git"), true
			}
			return "", nil, false
		}},
	}
	for _, path := range pushPaths() {
		for _, tc := range tests {
			t.Run(path.name+"/"+tc.name, func(t *testing.T) {
				pushErr := errors.New("rejected")
				p := cleanPush("1")
				p.pushErr = pushErr
				p.lsRemote = lsRemoteLine(checkoutSHA, "refs/heads/feat/x")
				g := p.gitAfterPush(tc.hook)
				var logs bytes.Buffer
				head, err := path.run(context.Background(), NewChecker(g.run), &logs)
				if head != "" || err == nil || !errors.Is(err, pushErr) || err.Error() != "git push origin feat/x: rejected" {
					t.Fatalf("push = %q, %v; want the original push error", head, err)
				}
				if n := countPrefix(g.recorded(), "ls-remote"); n != 0 {
					t.Errorf("remote read although origin identity failed: %v", g.recorded())
				}
				if n := len(pushed(g)); n != 1 {
					t.Errorf("pushes = %d", n)
				}
				for _, secret := range []string{reconcileSecret, "evil/r", "/srv/mirror"} {
					if strings.Contains(logs.String(), secret) {
						t.Errorf("log leaks %q: %s", secret, logs.String())
					}
				}
			})
		}
	}
}

// Fetch and push URLs may differ in form and the remote may have several push
// URLs; the reconciliation accepts them only when every one identifies the
// repository, the same rule that gates the push.
func TestPushLostResponseMultipleOriginURLs(t *testing.T) {
	for _, path := range pushPaths() {
		t.Run(path.name, func(t *testing.T) {
			p := cleanPush("1")
			p.pushErr = errors.New("rejected")
			p.lsRemote = lsRemoteLine(checkoutSHA, "refs/heads/feat/x")
			p.checkout.origin = "https://github.com/o/r.git"
			p.checkout.pushOrigin = "git@github.com:o/r.git\nssh://git@github.com/o/r\nhttps://github.com/O/R"
			g := p.git()
			var logs bytes.Buffer
			head, err := path.run(context.Background(), NewChecker(g.run), &logs)
			if err != nil || head != checkoutSHA {
				t.Fatalf("push = %q, %v; want confirmed", head, err)
			}
			if n := countPrefix(g.recorded(), "ls-remote"); n != 1 {
				t.Errorf("ls-remote calls = %d", n)
			}
		})
	}
}

// Cancellation is honored at every boundary: a canceled caller never starts a
// read, a read it cancels is not trusted, and the original error survives.
func TestPushLostResponseCancellation(t *testing.T) {
	type scenario struct {
		name     string
		wantRead string
		hook     func(cancel func()) func(command string, pushed bool) (string, error, bool)
	}
	scenarios := []scenario{
		{"canceled by the failing push", "", func(cancel func()) func(string, bool) (string, error, bool) {
			return func(command string, _ bool) (string, error, bool) {
				if strings.HasPrefix(command, "push ") {
					cancel()
					return "", errors.New("rejected"), true
				}
				return "", nil, false
			}
		}},
		{"canceled during origin reverification", "remote get-url", func(cancel func()) func(string, bool) (string, error, bool) {
			return func(command string, pushed bool) (string, error, bool) {
				if pushed && command == "remote get-url --all origin" {
					cancel()
					return "https://github.com/o/r.git", nil, true
				}
				return "", nil, false
			}
		}},
		{"canceled after origin reverification", "remote get-url --push --all origin", func(cancel func()) func(string, bool) (string, error, bool) {
			return func(command string, pushed bool) (string, error, bool) {
				if pushed && command == "remote get-url --push --all origin" {
					cancel()
					return "https://github.com/o/r.git", nil, true
				}
				return "", nil, false
			}
		}},
		{"canceled during the remote read", "ls-remote", func(cancel func()) func(string, bool) (string, error, bool) {
			return func(command string, _ bool) (string, error, bool) {
				if strings.HasPrefix(command, "ls-remote ") {
					cancel()
					return lsRemoteLine(checkoutSHA, "refs/heads/feat/x"), nil, true
				}
				return "", nil, false
			}
		}},
	}
	for _, path := range pushPaths() {
		for _, sc := range scenarios {
			t.Run(path.name+"/"+sc.name, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				p := cleanPush("1")
				p.pushErr = errors.New("rejected")
				p.lsRemote = lsRemoteLine(checkoutSHA, "refs/heads/feat/x")
				g := p.gitAfterPush(sc.hook(cancel))
				var logs bytes.Buffer
				head, err := path.run(ctx, NewChecker(g.run), &logs)
				if head != "" || err == nil || err.Error() != "git push origin feat/x: rejected" {
					t.Fatalf("push = %q, %v; want the original push error", head, err)
				}
				after := commandsAfterPush(g)
				switch sc.wantRead {
				case "":
					if len(after) != 0 {
						t.Errorf("commands after a canceled push: %q", after)
					}
				case "ls-remote":
					if countPrefix(after, "ls-remote") != 1 {
						t.Errorf("commands after push = %q", after)
					}
				default:
					if countPrefix(after, "ls-remote") != 0 || len(after) == 0 || !strings.HasPrefix(after[len(after)-1], sc.wantRead) {
						t.Errorf("commands after push = %q, want to stop at %q", after, sc.wantRead)
					}
				}
				if n := countPrefix(g.recorded(), "branch --set-upstream-to"); n != 0 {
					t.Errorf("tracking set after cancellation")
				}
			})
		}
	}
}

// Git errors and ls-remote output may carry URLs or credentials; neither is
// logged, and the caller still gets the original push error.
func TestPushLostResponseLogsNoUntrustedOutput(t *testing.T) {
	leak := "https://user:" + reconcileSecret + "@github.com/o/r.git"
	for _, path := range pushPaths() {
		t.Run(path.name, func(t *testing.T) {
			p := cleanPush("1")
			p.pushErr = errors.New("fatal: " + leak)
			p.lsRemote = "fatal: " + leak
			p.lsRemoteErr = errors.New("fatal: " + leak)
			g := p.git()
			var logs bytes.Buffer
			if _, err := path.run(context.Background(), NewChecker(g.run), &logs); err == nil {
				t.Fatal("unconfirmed push succeeded")
			}
			if strings.Contains(logs.String(), reconcileSecret) || strings.Contains(logs.String(), "github.com/o/r") {
				t.Errorf("log leaks untrusted output: %s", logs.String())
			}
		})
	}
}

// applyThenFail runs the real push and then reports a transport failure, like
// a connection that dies after GitHub accepted the update.
func (f publishFixture) applyThenFail() Runner {
	return func(ctx context.Context, workDir string, args ...string) (string, error) {
		out, err := f.run(ctx, workDir, args...)
		if len(args) > 0 && args[0] == "push" && err == nil {
			return out, errors.New("send-pack: unexpected disconnect while reading sideband packet")
		}
		return out, err
	}
}

func TestPushNewBranchLostResponseRealGit(t *testing.T) {
	f := newPublishFixture(t, nil)
	head := f.commit(t, "a.txt")
	co, err := NewChecker(f.applyThenFail()).PushNewBranch(context.Background(), "o/r", f.dir, "feat/x", head, nil)
	if err != nil || co != (VerifiedCheckout{Branch: "feat/x", HeadSHA: head}) {
		t.Fatalf("PushNewBranch = %+v, %v", co, err)
	}
	if *f.pushes != 1 {
		t.Errorf("pushes = %d, want 1", *f.pushes)
	}
	if got := gittest.Git(t, f.remote, false, "rev-parse", "refs/heads/feat/x"); got != head {
		t.Errorf("remote head %s, want %s", got, head)
	}
}

func TestPushBranchLostResponseRealGit(t *testing.T) {
	f := newPublishFixture(t, nil)
	ctx := context.Background()
	head := f.commit(t, "a.txt")
	if _, err := NewChecker(f.run).PushNewBranch(ctx, "o/r", f.dir, "feat/x", head, nil); err != nil {
		t.Fatal(err)
	}
	pushesBefore := *f.pushes
	fix := f.commit(t, "fix.txt")
	got, err := NewChecker(f.applyThenFail()).PushBranch(ctx, "o/r", f.dir, "feat/x", fix, nil)
	if err != nil || got != fix {
		t.Fatalf("PushBranch = %q, %v; want %s", got, err, fix)
	}
	if *f.pushes != pushesBefore+1 {
		t.Errorf("pushes = %d, want %d", *f.pushes, pushesBefore+1)
	}
	if remote := gittest.Git(t, f.remote, false, "rev-parse", "refs/heads/feat/x"); remote != fix {
		t.Errorf("remote head %s, want %s", remote, fix)
	}
}

// failBeforeApplying fails the push without reaching the remote.
func (f publishFixture) failBeforeApplying() Runner {
	return func(ctx context.Context, workDir string, args ...string) (string, error) {
		if len(args) > 0 && args[0] == "push" {
			*f.pushes++
			return "", errors.New("could not resolve host")
		}
		return f.run(ctx, workDir, args...)
	}
}

func TestPushLostResponseNotAppliedRealGit(t *testing.T) {
	f := newPublishFixture(t, nil)
	ctx := context.Background()
	head := f.commit(t, "a.txt")
	_, err := NewChecker(f.failBeforeApplying()).PushNewBranch(ctx, "o/r", f.dir, "feat/x", head, nil)
	if err == nil || err.Error() != "git push origin feat/x: could not resolve host" {
		t.Fatalf("PushNewBranch err = %v", err)
	}
	if got := gittest.Git(t, f.remote, true, "rev-parse", "--verify", "-q", "refs/heads/feat/x"); got != "" {
		t.Fatalf("remote received %s", got)
	}

	// Publish for real, then fail an update before it reaches the remote:
	// the remote still has the old commit, which is not confirmation.
	if _, err := NewChecker(f.run).PushNewBranch(ctx, "o/r", f.dir, "feat/x", head, nil); err != nil {
		t.Fatal(err)
	}
	fix := f.commit(t, "fix.txt")
	got, err := NewChecker(f.failBeforeApplying()).PushBranch(ctx, "o/r", f.dir, "feat/x", fix, nil)
	if err == nil || got != "" || err.Error() != "git push origin feat/x: could not resolve host" {
		t.Fatalf("PushBranch = %q, %v", got, err)
	}
	if remote := gittest.Git(t, f.remote, false, "rev-parse", "refs/heads/feat/x"); remote != head {
		t.Errorf("remote head %s, want old %s", remote, head)
	}
}

// ls-remote patterns match the tail of a ref name, so a decoy ref ending in
// the branch's full name is listed too. It is not the branch and must not
// confirm a push that never arrived.
func TestPushLostResponseIgnoresTailMatchingRefRealGit(t *testing.T) {
	f := newPublishFixture(t, nil)
	head := f.commit(t, "a.txt")
	gittest.Git(t, f.dir, false, "push", "-q", "origin", head+":refs/heads/decoy/refs/heads/feat/x")
	if listed := gittest.Git(t, f.dir, false, "ls-remote", "--refs", "origin", "refs/heads/feat/x"); !strings.Contains(listed, "decoy/refs/heads/feat/x") {
		t.Fatalf("decoy not listed by ls-remote: %q", listed)
	}
	_, err := NewChecker(f.failBeforeApplying()).PushNewBranch(context.Background(), "o/r", f.dir, "feat/x", head, nil)
	if err == nil || err.Error() != "git push origin feat/x: could not resolve host" {
		t.Fatalf("PushNewBranch err = %v", err)
	}
}
