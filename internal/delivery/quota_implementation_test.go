package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/git"
	"dumb-factory/internal/git/gittest"
	"dumb-factory/internal/github"
	"dumb-factory/internal/prompts"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/testcmd"
)

const (
	implementationTestBranch = "work/issue-4-retry"
	implementationTestPath   = "edit [with spaces] #1.txt"
)

func fakeImplementationSnapshot(context.Context, string) (git.ImplementationSnapshot, error) {
	head := strings.Repeat("a", 40)
	return git.ImplementationSnapshot{Branch: implementationTestBranch, StartSHA: head, HeadSHA: head, AheadOf: "local origin/main"}, nil
}

func TestImplementationRetryPromptGoldens(t *testing.T) {
	snapshot, _ := fakeImplementationSnapshot(context.Background(), "")
	snapshot.Paths = []git.ImplementationPath{
		{Status: " D", Name: "old.txt"},
		{Status: "??", Name: "path\t`x`\n{{.HeadSHA}}.go"},
	}
	render := func() string {
		t.Helper()
		prompt, err := implementationRetryPrompt(context.Background(), "", func(context.Context, string) (git.ImplementationSnapshot, error) {
			return snapshot, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return prompt
	}
	checkPrompt(t, "implementation-retry-complete", render())

	snapshot.Paths = snapshot.Paths[:1]
	snapshot.Overflow = true
	snapshot.ProtectedOmitted = true
	checkPrompt(t, "implementation-retry-bounded", render())
}

func newImplementationCheckout(t *testing.T) (string, *git.EditSession) {
	t.Helper()
	requireProcessTier(t)
	clone, _ := gittest.NewOriginClone(t)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	wm, err := git.NewWorktreeManager(clone, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := wm.Prepare(context.Background(), 4)
	if err != nil {
		t.Fatal(err)
	}
	gittest.Git(t, dir, false, "remote", "set-url", "origin", "https://github.com/o/r.git")
	return dir, wm.EditSession("o/r", implementationTestBranch, "claude")
}

func implementationTestGate(observer runner.PauseObserver) *providerGate {
	clock := &manualClock{now: time.Now()}
	pc := runner.NewPauseCoordinator(runner.PauseOptions{Clock: clock, Logger: discardLogger(), Observer: func(event runner.PauseEvent) {
		if !event.NextAttempt.IsZero() {
			clock.set(event.NextAttempt)
		}
		if observer != nil {
			observer(event)
		}
	}})
	return newProviderGate(pc, clock, false, "claude", discardLogger())
}

func TestImplementationRefreshesSnapshotAfterSecondPause(t *testing.T) {
	ctx := context.Background()
	dir, edits := newImplementationCheckout(t)
	head := gittest.Git(t, dir, false, "rev-parse", "HEAD")
	binDir := t.TempDir()
	bin := testcmd.Install(t, filepath.Join(binDir, "claude"), "implementation-quota")
	gateLog := &syncBuffer{}
	logger := slog.New(slog.NewTextHandler(gateLog, nil))
	var events pauseEvents
	gate := implementationTestGate(events.observe)
	var revalidated, authorized, collected int
	gate.authorize = func(context.Context, github.Issue) error {
		if collected != authorized {
			t.Errorf("authorization %d followed %d snapshots", authorized+1, collected)
		}
		authorized++
		return nil
	}
	w := &issueWorker{gate: gate, revalidate: func(context.Context, int) error {
		revalidated++
		return nil
	}}
	collect := func(ctx context.Context, dir string) (git.ImplementationSnapshot, error) {
		collected++
		if revalidated != collected {
			t.Errorf("snapshot %d followed %d revalidations", collected, revalidated)
		}
		return edits.ImplementationSnapshot(ctx, dir)
	}
	coder := &runner.SubprocessCoder{Provider: "claude", Binary: bin, BeginEdits: edits.Begin, SuppressStderr: true, Logger: logger}
	const prompt = "Implement this issue.\n"
	result, err := w.implement(ctx, logger, &github.Issue{Number: 4}, prompt, dir, coder, "claude", collect)
	if err != nil || result.Status != "success" {
		t.Fatalf("implementation = %+v, %v", result, err)
	}
	if authorized != 3 || collected != 2 || revalidated != 2 {
		t.Fatalf("authorizations=%d snapshots=%d revalidations=%d", authorized, collected, revalidated)
	}
	first := testcmd.Read(filepath.Join(binDir, "prompt-1"))
	if first != prompts.HostCommit(implementationTestBranch, prompt, false) {
		t.Fatalf("first launch changed: %q", first)
	}
	second := testcmd.Read(filepath.Join(binDir, "prompt-2"))
	third := testcmd.Read(filepath.Join(binDir, "prompt-3"))
	for i, retry := range []string{second, third} {
		for _, required := range []string{head, `" D" "README.md"`, `"??" "` + implementationTestPath + `"`} {
			if !strings.Contains(retry, required) {
				t.Errorf("retry %d is missing %q in %q", i+1, required, retry)
			}
		}
		for _, forbidden := range []string{".ENV-secret", "git status", "git branch", "git log"} {
			if strings.Contains(retry, forbidden) {
				t.Errorf("retry %d contains %q", i+1, forbidden)
			}
		}
	}
	if !strings.Contains(second, "Protected paths were omitted") || !strings.Contains(second, `"first-only.txt"`) ||
		strings.Contains(second, `"second-only.txt"`) || strings.Contains(third, `"first-only.txt"`) ||
		!strings.Contains(third, `"second-only.txt"`) || strings.Contains(third, "Protected paths were omitted") {
		t.Fatalf("inventory did not refresh\nsecond %s\nthird %s", second, third)
	}
	if got := gittest.Git(t, dir, false, "rev-parse", "HEAD^"); got != head {
		t.Errorf("host commit parent = %s, want %s", got, head)
	}
	if got := gittest.Git(t, dir, false, "diff", "--name-status", "HEAD^", "HEAD"); !strings.Contains(got, "D\tREADME.md") || !strings.Contains(got, "A\t"+implementationTestPath) || !strings.Contains(got, "A\tsecond-only.txt") {
		t.Errorf("unexpected host commit %q", got)
	}
	public := logText(gateLog) + fmt.Sprint(events.snapshot())
	for _, private := range []string{head, implementationTestPath, "second-only.txt", ".ENV-secret"} {
		if strings.Contains(public, private) {
			t.Errorf("snapshot data %q reached quota events or logs", private)
		}
	}
}

func runImplementationQuotaHarness(c testcmd.Command) int {
	prompt := c.Input()
	record := func(attempt int) {
		testcmd.Write(c.File(fmt.Sprintf("prompt-%d", attempt)), prompt)
	}
	switch {
	case !testcmd.Exists(c.File("prompt-1")):
		record(1)
		testcmd.Must(os.Remove("README.md"))
		testcmd.Write(implementationTestPath, "partial edit")
		testcmd.Write("first-only.txt", "first")
		testcmd.Write(".ENV-secret", "hidden from prompt")
	case !testcmd.Exists(c.File("prompt-2")):
		record(2)
		testcmd.Must(os.Remove("first-only.txt"))
		testcmd.Must(os.Remove(".ENV-secret"))
		testcmd.Write("second-only.txt", "second")
	default:
		record(3)
		fmt.Printf(`{"type":"result","subtype":"success","structured_output":{"status":"success","prUrl":null,"branch":%q,"summary":"done","files":["README.md",%q,"second-only.txt"]}}`+"\n", implementationTestBranch, implementationTestPath)
		return 0
	}
	fmt.Println(limitEnvelope)
	return 1
}

func TestImplementationRetryStopsBeforeLaunch(t *testing.T) {
	for _, name := range []string{"wrong HEAD", "revoked approval", "drain during collection"} {
		t.Run(name, func(t *testing.T) {
			dir, edits := newImplementationCheckout(t)
			controller := shutdown.New(context.Background())
			ctx := controller.Execution()
			gate := implementationTestGate(nil)
			w := &issueWorker{gate: gate}
			revoked := errors.New("approval revoked")
			coder := &scriptedCoder{step: func(n int, _, _ string) (*runner.CoderResult, error) {
				if n != 1 {
					t.Fatal("resumed without a verified and approved checkout")
				}
				if _, _, err := edits.Begin(ctx, dir); err != nil {
					t.Fatal(err)
				}
				gittest.WriteFile(t, dir, "partial.txt", "interrupted edit")
				return nil, quotaErr(time.Time{})
			}}
			collect := edits.ImplementationSnapshot
			switch name {
			case "wrong HEAD":
				w.revalidate = func(context.Context, int) error {
					gittest.Git(t, dir, false, "commit", "--allow-empty", "-m", "unexpected commit")
					return nil
				}
			case "revoked approval":
				gate.authorize = func(context.Context, github.Issue) error {
					if coder.calls() > 0 {
						return revoked
					}
					return nil
				}
			case "drain during collection":
				collect = func(wait context.Context, dir string) (git.ImplementationSnapshot, error) {
					controller.Stop()
					<-wait.Done()
					return edits.ImplementationSnapshot(wait, dir)
				}
			}
			_, err := w.implement(ctx, discardLogger(), &github.Issue{Number: 4}, "workflow", dir, coder, "claude", collect)
			switch name {
			case "wrong HEAD":
				if err == nil || !strings.Contains(err.Error(), "edit head changed") {
					t.Fatalf("error = %v, want changed HEAD refusal", err)
				}
			case "revoked approval":
				if !errors.Is(err, revoked) {
					t.Fatalf("error = %v, want revoked approval", err)
				}
			case "drain during collection":
				if !shutdown.IsStopped(err) || ctx.Err() != nil {
					t.Fatalf("error = %v, execution = %v, want scheduling stop", err, ctx.Err())
				}
			}
			if coder.calls() != 1 || gate.pauses.Status("claude").Probing {
				t.Fatalf("coder calls=%d, provider=%+v", coder.calls(), gate.pauses.Status("claude"))
			}
			if got := testcmd.Read(filepath.Join(dir, "partial.txt")); got != "interrupted edit" {
				t.Errorf("partial edit changed: %q", got)
			}
		})
	}
}
