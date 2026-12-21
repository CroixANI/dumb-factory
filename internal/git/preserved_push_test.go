package git

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/git/gittest"
	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/store"
)

func TestPreservedFixGuardDeadlineWhileRefreshHoldsLock(t *testing.T) {
	f := newVerifiedFixture(t)
	runGit(t, f.clone, "fetch", "origin")
	runGit(t, f.clone, "switch", "-c", repairBranch, "origin/"+repairBranch)
	fix := commitIn(t, f.clone, "fix.txt", "fix\n")
	runGit(t, f.clone, "switch", "main")
	ref := "refs/dumb-factory/preserved/resume-fix-" + fix
	runGit(t, f.clone, "update-ref", ref, fix)
	runGit(t, f.clone, "remote", "set-url", "origin", "https://github.com/o/r.git")
	ctx := context.Background()
	plan, err := f.m.PreparePreservedFixPush(ctx, NewChecker(nil), "o/r", repairBranch, f.head, fix, ref)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := store.AcquireRepoLock(t.TempDir(), "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := owner.Release(); err != nil {
			t.Error(err)
		}
	})
	records, err := owner.ReviewRecords()
	if err != nil {
		t.Fatal(err)
	}
	rec, err := records.Save(store.ReviewRecord{
		Repository: "o/r", Issue: 7, PR: 9, Branch: repairBranch, HeadSHA: f.head,
		Round: 1, MaxRounds: 3, Phase: store.ReviewPhaseFix,
		Verdict: &store.ReviewVerdict{Verdict: store.ReviewVerdictRequestChanges, Summary: "needs a fix"},
	})
	if err != nil {
		t.Fatal(err)
	}
	rec.Phase, rec.FixSHA, rec.PreservedFixRef = store.ReviewPhasePush, fix, ref
	absent := store.ReviewEffect{
		Key: "push:" + f.head + ":" + fix, Kind: store.ReviewEffectPush, State: store.ReviewEffectAbsent,
		Round: rec.Round, HeadSHA: f.head, Target: fix,
	}
	rec.Effects = []store.ReviewEffect{absent}
	rec, err = records.Save(rec)
	if err != nil {
		t.Fatal(err)
	}
	holdRefreshLock(t, f.m)

	done := make(chan error, 1)
	go func() {
		_, err := records.DispatchPreservedFix(ctx, rec, func() error {
			readCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
			defer cancel()
			return plan.VerifyLocal(readCtx)
		}, func() { t.Error("push ran after the guard exceeded its deadline") })
		done <- err
	}()
	if err := receiveRefreshTest(t, done); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("dispatch guard = %v, want context.DeadlineExceeded while refresh is blocked", err)
	}
	if got, err := records.Load(rec.PR); err != nil || got.Revision != rec.Revision || !slices.Equal(got.Effects, rec.Effects) {
		t.Fatalf("guard changed absent intent or held its lock: %+v, %v", got, err)
	}
}

func newOfflinePreservedPush(t *testing.T) *PreservedFixPush {
	t.Helper()
	gittest.Isolate(t)
	t.Setenv("GIT_ALLOW_PROTOCOL", "")
	dir := t.TempDir()
	gittest.Git(t, dir, false, "init", "-q")
	const fetch = "https://github.com/o/r"
	const push = "https://github.com/o/r.git"
	gittest.Git(t, dir, false, "remote", "add", "origin", fetch)
	gittest.Git(t, dir, false, "remote", "set-url", "--push", "origin", push)
	head, fix := strings.Repeat("a", 40), strings.Repeat("b", 40)
	return &PreservedFixPush{
		dir: dir, repo: "o/r", fetchURL: fetch, pushURL: push, branch: "feat/fix",
		before: head, fix: fix, ref: "refs/dumb-factory/preserved/resume-fix-" + fix,
	}
}

func TestPreservedPushDisablesURLScopedRedirects(t *testing.T) {
	for _, scope := range []string{"host", "repository"} {
		for _, setting := range []string{"true", "initial"} {
			t.Run(scope+"/"+setting, func(t *testing.T) {
				p := newOfflinePreservedPush(t)
				urls := []string{"https://github.com"}
				if scope == "repository" {
					urls = []string{p.fetchURL, p.pushURL + "/"}
				}
				for _, url := range urls {
					gittest.Git(t, p.dir, false, "config", "http."+url+".followRedirects", setting)
				}
				reads, pushes := 0, 0
				p.checker = NewChecker(func(ctx context.Context, dir string, args ...string) (string, error) {
					if i := slices.Index(args, "--refs"); i > 0 && args[i-1] == "ls-remote" {
						reads++
						checkRedirectSettings(t, dir, args[:i-1], p.fetchURL, setting)
						return p.before + "\t" + BranchRef(p.branch), nil
					}
					if i := slices.Index(args, "push"); i >= 0 {
						pushes++
						checkRedirectSettings(t, dir, args[:i], p.pushURL, setting)
						if got := hostcmd.GitTimeout(args...); got != hostcmd.NetworkTimeout {
							t.Errorf("guarded push timeout = %s, want %s", got, hostcmd.NetworkTimeout)
						}
						return "", nil
					}
					return hostcmd.Git(ctx, dir, args...)
				})
				ctx := context.Background()
				if err := p.VerifyRemote(ctx, p.before); err != nil {
					t.Fatal(err)
				}
				dispatch, cleanup, err := p.PrepareDispatch(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer cleanup()
				if err := dispatch(ctx); err != nil {
					t.Fatal(err)
				}
				if reads != 1 || pushes != 1 {
					t.Errorf("observed %d reads and %d pushes, want one each", reads, pushes)
				}
			})
		}
	}
}

func checkRedirectSettings(t *testing.T, dir string, options []string, url, configured string) {
	t.Helper()
	for _, url := range []string{url, url + "/"} {
		query := []string{"config", "--get-urlmatch", "http.followRedirects", url}
		if got := gittest.Git(t, dir, false, query...); got != configured {
			t.Fatalf("fixture setting for %s = %s, want %s", url, got, configured)
		}
		args := append(slices.Clone(options), query...)
		if got := gittest.Git(t, dir, false, args...); got != "false" {
			t.Errorf("effective setting for %s = %s, want false", url, got)
		}
	}
}

func TestPreservedPushKeepsSanitizedStopCauses(t *testing.T) {
	cases := map[string]string{
		"hook path":      "hooks/pre-push",
		"hook events":    "--get-regexp",
		"hook enabled":   "hook.pre-push.enabled",
		"remote address": "--get-url",
		"hook probe":     "--probe",
		"remote head":    "--refs",
		"ancestry":       "--is-ancestor",
	}
	for name, arg := range cases {
		for _, cause := range []error{context.Canceled, context.DeadlineExceeded, hostcmd.ErrTimeout} {
			t.Run(name+"/"+cause.Error(), func(t *testing.T) {
				p := newOfflinePreservedPush(t)
				const diagnostic = "raw Git diagnostic"
				p.checker = NewChecker(func(ctx context.Context, dir string, args ...string) (string, error) {
					if slices.Contains(args, arg) {
						return "", fmt.Errorf("%s: %w", diagnostic, cause)
					}
					return hostcmd.Git(ctx, dir, args...)
				})
				ctx := context.Background()
				var err error
				switch name {
				case "remote head":
					err = p.VerifyRemote(ctx, p.before)
				case "ancestry":
					// The ancestry guard is reached only after the local refs
					// and object types are proven. Use a fix with real commits.
					gittest.Git(t, p.dir, false, "commit", "--allow-empty", "-m", "reviewed")
					p.before = gittest.Git(t, p.dir, false, "rev-parse", "HEAD")
					gittest.Git(t, p.dir, false, "commit", "--allow-empty", "-m", "fix")
					p.fix = gittest.Git(t, p.dir, false, "rev-parse", "HEAD")
					p.ref = "refs/dumb-factory/preserved/resume-fix-" + p.fix
					gittest.Git(t, p.dir, false, "update-ref", p.ref, p.fix)
					gittest.Git(t, p.dir, false, "update-ref", BranchRef(p.branch), p.fix)
					err = p.checkLocal(ctx)
				default:
					dispatch, cleanup, dispatchErr := p.PrepareDispatch(ctx)
					if cleanup != nil {
						t.Cleanup(cleanup)
					}
					if dispatch != nil {
						t.Fatal("canceled preparation returned a dispatch")
					}
					err = dispatchErr
				}
				if !errors.Is(err, cause) || strings.Contains(err.Error(), diagnostic) {
					t.Errorf("error = %v, want only a sanitized %v", err, cause)
				}
				if errors.Is(cause, hostcmd.ErrTimeout) && !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("host timeout = %v, want deadline exceeded as well", err)
				}
			})
		}
	}
}
