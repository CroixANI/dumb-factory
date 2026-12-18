package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"dumb-factory/internal/hostcmd"
)

func TestValidateBranchName(t *testing.T) {
	valid := []string{"feat/issue-62-x", "fix/a.b_c", "spec/archive-milestone-3", "x"}
	for _, b := range valid {
		if err := ValidateBranchName(b); err != nil {
			t.Errorf("ValidateBranchName(%q) = %v, want nil", b, err)
		}
	}
	invalid := []string{
		"", "HEAD", "main", "master", "-f", "--delete", "feat/x:main", "+feat/x",
		"refs/heads/feat/x", "feat/../main", "feat/x.lock", "feat/.hidden", "feat//x",
		"/feat", "feat/", "feat x", "feat@{1}", "feat~1", "feat^", "feat*", "feat\\x", "feat/x.",
	}
	for _, b := range invalid {
		if err := ValidateBranchName(b); err == nil {
			t.Errorf("ValidateBranchName(%q) = nil, want error", b)
		}
	}
}

func TestParseGitHubRemote(t *testing.T) {
	ok := map[string]string{
		"https://github.com/o/r.git":                "o/r",
		"https://github.com/o/r":                    "o/r",
		"https://x-access-token@github.com/O/R.git": "O/R",
		"git@github.com:o/r.git":                    "o/r",
		"github.com:o/r.git":                        "o/r",
		"ssh://git@github.com/o/r.git":              "o/r",
		"ssh://git@github.com:22/o/r":               "o/r",
	}
	for in, want := range ok {
		got, err := ParseGitHubRemote(in)
		if err != nil || got != want {
			t.Errorf("ParseGitHubRemote(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{
		"https://gitlab.com/o/r.git", "/srv/git/r.git", "file:///srv/o/r", "git@evil.com:o/r.git",
		"https://github.com/o", "https://github.com/o/r/extra", "",
		// Local paths and option-like or malformed scp-like prefixes.
		"/tmp/x@github.com:o/r.git", "./x@github.com:o/r.git", "../x@github.com:o/r.git",
		`C:\x@github.com:o/r.git`, `x\y@github.com:o/r.git`,
		"-oProxyCommand=evil@github.com:o/r.git", "-github.com:o/r.git",
		"a b@github.com:o/r.git", "a\tb@github.com:o/r.git",
		"@github.com:o/r.git", "a@b@github.com:o/r.git", ":o/r.git",
	} {
		if got, err := ParseGitHubRemote(in); err == nil {
			t.Errorf("ParseGitHubRemote(%q) = %q, want error", in, got)
		}
	}
}

func TestVerifyRepositoryDiagnostics(t *testing.T) {
	const stderrMarker = "fixture git diagnostic"
	const relativeRoot = "relative-fixture-checkout"
	gitErr := errors.New(stderrMarker)
	timeoutErr := fmt.Errorf("%w: %w: %s", hostcmd.ErrTimeout, context.DeadlineExceeded, stderrMarker)
	root := t.TempDir()
	for _, tc := range []struct {
		name, command, output, want string
		gitErr, cause               error
	}{
		{name: "relative worktree root", command: "rev-parse --show-toplevel", output: relativeRoot, want: "missing absolute worktree root"},
		{name: "root error", command: "rev-parse --show-toplevel", gitErr: gitErr, want: "resolve Git worktree root"},
		{name: "fetch URL timeout", command: "remote get-url --all origin", gitErr: timeoutErr, want: "read origin fetch URLs", cause: context.DeadlineExceeded},
		{name: "push URL error", command: "remote get-url --push --all origin", gitErr: gitErr, want: "read origin push URLs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installFakes(t, nil, &fakeRunner{respond: func(args []string) (string, error) {
				command := strings.Join(args[2:], " ")
				switch command {
				case tc.command:
					return tc.output, tc.gitErr
				case "rev-parse --show-toplevel":
					return root, nil
				default:
					return "https://github.com/o/r.git", nil
				}
			}})
			got, err := VerifyRepository(context.Background(), root, "o/r")
			if got != "" || err == nil || !strings.Contains(err.Error(), tc.want) ||
				strings.Contains(err.Error(), stderrMarker) || strings.Contains(err.Error(), relativeRoot) {
				t.Fatalf("VerifyRepository = %q, %v; want a redacted %q error", got, err, tc.want)
			}
			if tc.cause != nil && !errors.Is(err, tc.cause) {
				t.Errorf("error = %v; want cause %v", err, tc.cause)
			}
		})
	}
}

func TestParsePRURL(t *testing.T) {
	repo, n, err := ParsePRURL("https://github.com/o/r/pull/12")
	if err != nil || repo != "o/r" || n != 12 {
		t.Fatalf("ParsePRURL = %q, %d, %v", repo, n, err)
	}
	for _, in := range []string{
		"http://github.com/o/r/pull/12", "https://evil.com/o/r/pull/12", "https://github.com/o/r/issues/12",
		"https://github.com/o/r/pull/0", "https://github.com/o/r/pull/012", "https://github.com/o/r/pull/12/files",
		"https://github.com/o/r/pull/12?x=1", "o/r#12", "",
	} {
		if _, _, err := ParsePRURL(in); err == nil {
			t.Errorf("ParsePRURL(%q) succeeded, want error", in)
		}
	}
}

// prJSON describes a gh pr view response.
type prJSON struct {
	Number            int    `json:"number"`
	URL               string `json:"url"`
	State             string `json:"state"`
	IsDraft           bool   `json:"isDraft"`
	IsCrossRepository bool   `json:"isCrossRepository"`
	BaseRefName       string `json:"baseRefName"`
	HeadRefName       string `json:"headRefName"`
	HeadRefOid        string `json:"headRefOid"`
	HeadRepository    struct {
		Name string `json:"name"`
	} `json:"headRepository"`
	HeadRepositoryOwner struct {
		Login string `json:"login"`
	} `json:"headRepositoryOwner"`
}

func goodPR() prJSON {
	p := prJSON{
		Number: 7, URL: "https://github.com/o/r/pull/7", State: "OPEN", IsDraft: true,
		BaseRefName: "main", HeadRefName: "feat/x", HeadRefOid: testSHA,
	}
	p.HeadRepository.Name = "r"
	p.HeadRepositoryOwner.Login = "o"
	return p
}

// prGH returns a fake gh that answers pr view with pr and fails on any
// other command, so unexpected writes are visible.
func prGH(t *testing.T, pr prJSON) *fakeRunner {
	t.Helper()
	raw, err := json.Marshal(pr)
	if err != nil {
		t.Fatal(err)
	}
	return &fakeRunner{respond: func(args []string) (string, error) {
		if hasArgs(args, "pr", "view") {
			return string(raw), nil
		}
		return "", errors.New("unexpected gh call")
	}}
}

// assertNoWrites fails when git pushed or gh ran anything but pr view.
func assertNoWrites(t *testing.T, gh, git *fakeRunner) {
	t.Helper()
	if p := pushCalls(git); len(p) != 0 {
		t.Errorf("unexpected git push: %v", p)
	}
	if gh == nil {
		return
	}
	for _, c := range gh.calls {
		if !hasArgs(c, "pr", "view") {
			t.Errorf("unexpected gh call: %v", c)
		}
	}
}

func TestVerifyPublicationCheckout(t *testing.T) {
	t.Run("omitted branch resolves to checked-out branch", func(t *testing.T) {
		git := cleanGit("1")
		installFakes(t, &fakeRunner{}, git)
		co, pr, err := VerifyPublication(context.Background(), PublicationRequest{Repo: "o/r", WorkDir: "/w"})
		if err != nil {
			t.Fatalf("VerifyPublication: %v", err)
		}
		if co.Branch != "feat/x" || co.HeadSHA != testSHA || pr != nil {
			t.Errorf("checkout = %+v, pr = %+v", co, pr)
		}
	})

	cases := map[string]struct {
		branch string
		state  gitState
	}{
		"wrong checkout":     {"feat/x", func() gitState { s := cleanState("1"); s.ref = "refs/heads/feat/y"; return s }()},
		"refspec branch":     {"feat/x:refs/heads/main", cleanState("1")},
		"forced refspec":     {"+feat/x", cleanState("1")},
		"option branch":      {"--mirror", cleanState("1")},
		"protected reported": {"main", cleanState("1")},
		"protected checkout": {"", func() gitState { s := cleanState("1"); s.ref = "refs/heads/master"; return s }()},
		"detached":           {"", func() gitState { s := cleanState("1"); s.ref = ""; return s }()},
		"non-branch ref":     {"", func() gitState { s := cleanState("1"); s.ref = "refs/remotes/origin/x"; return s }()},
		"dirty":              {"", func() gitState { s := cleanState("1"); s.status = "?? new.go"; return s }()},
		"foreign origin":     {"", func() gitState { s := cleanState("1"); s.origin = "https://github.com/evil/r.git"; return s }()},
		"non-github origin":  {"", func() gitState { s := cleanState("1"); s.origin = "/tmp/mirror.git"; return s }()},
		"second foreign url": {"", func() gitState {
			s := cleanState("1")
			s.pushOrigin = "https://github.com/o/r\nhttps://github.com/evil/r"
			return s
		}()},
		"malformed head sha": {"", func() gitState { s := cleanState("1"); s.sha = "deadbeef"; return s }()},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			git := fakeGit(c.state)
			gh := &fakeRunner{}
			installFakes(t, gh, git)
			if _, _, err := VerifyPublication(context.Background(), PublicationRequest{
				Repo: "o/r", WorkDir: "/w", Branch: c.branch, PRURL: "https://github.com/o/r/pull/7",
			}); err == nil {
				t.Fatal("expected error")
			}
			if len(gh.calls) != 0 {
				t.Errorf("gh must not be called before checkout is verified: %v", gh.calls)
			}
			assertNoWrites(t, gh, git)
		})
	}

	t.Run("invalid configured repo", func(t *testing.T) {
		git := cleanGit("1")
		installFakes(t, nil, git)
		if _, _, err := VerifyPublication(context.Background(), PublicationRequest{Repo: "o", WorkDir: "/w"}); err == nil {
			t.Fatal("expected error")
		}
	})
}

func TestVerifyPublicationSuppliedPR(t *testing.T) {
	t.Run("matching draft PR is accepted", func(t *testing.T) {
		gh := prGH(t, goodPR())
		git := cleanGit("1")
		installFakes(t, gh, git)
		_, pr, err := VerifyPublication(context.Background(), PublicationRequest{
			Repo: "o/r", WorkDir: "/w", PRURL: "https://github.com/O/R/pull/7", RequireDraft: true,
		})
		if err != nil {
			t.Fatalf("VerifyPublication: %v", err)
		}
		if pr == nil || pr.URL != "https://github.com/o/r/pull/7" || pr.Number != 7 {
			t.Errorf("pr = %+v", pr)
		}
		if len(gh.calls) != 1 || !hasArgs(gh.calls[0], "pr", "view", "7", "--repo", "o/r") {
			t.Errorf("gh calls = %v", gh.calls)
		}
		assertNoWrites(t, gh, git)
	})

	t.Run("ready PR accepted when review is disabled", func(t *testing.T) {
		p := goodPR()
		p.IsDraft = false
		gh := prGH(t, p)
		installFakes(t, gh, cleanGit("1"))
		if _, _, err := VerifyPublication(context.Background(), PublicationRequest{
			Repo: "o/r", WorkDir: "/w", PRURL: p.URL,
		}); err != nil {
			t.Fatalf("VerifyPublication: %v", err)
		}
	})

	mutate := map[string]func(*prJSON){
		"non-draft review target": func(p *prJSON) { p.IsDraft = false },
		"closed":                  func(p *prJSON) { p.State = "CLOSED" },
		"merged":                  func(p *prJSON) { p.State = "MERGED" },
		"base not main":           func(p *prJSON) { p.BaseRefName = "release" },
		"other head branch":       func(p *prJSON) { p.HeadRefName = "feat/other" },
		"other head sha":          func(p *prJSON) { p.HeadRefOid = strings.Repeat("f", 40) },
		"fork head":               func(p *prJSON) { p.IsCrossRepository = true; p.HeadRepositoryOwner.Login = "evil" },
		"cross repo flag":         func(p *prJSON) { p.IsCrossRepository = true },
		"other head repo":         func(p *prJSON) { p.HeadRepository.Name = "other" },
		"other number":            func(p *prJSON) { p.Number = 8 },
	}
	for name, m := range mutate {
		t.Run("refuses "+name, func(t *testing.T) {
			p := goodPR()
			m(&p)
			gh := prGH(t, p)
			git := cleanGit("1")
			installFakes(t, gh, git)
			if _, _, err := VerifyPublication(context.Background(), PublicationRequest{
				Repo: "o/r", WorkDir: "/w", PRURL: "https://github.com/o/r/pull/7", RequireDraft: true,
			}); err == nil {
				t.Fatal("expected error")
			}
			assertNoWrites(t, gh, git)
		})
	}

	for _, u := range []string{"https://github.com/evil/r/pull/7", "https://evil.com/o/r/pull/7", "not a url"} {
		t.Run("refuses foreign URL "+u, func(t *testing.T) {
			gh := prGH(t, goodPR())
			git := cleanGit("1")
			installFakes(t, gh, git)
			if _, _, err := VerifyPublication(context.Background(), PublicationRequest{Repo: "o/r", WorkDir: "/w", PRURL: u}); err == nil {
				t.Fatal("expected error")
			}
			if len(gh.calls) != 0 {
				t.Errorf("foreign PR must not be queried: %v", gh.calls)
			}
			assertNoWrites(t, gh, git)
		})
	}

	t.Run("gh failure refuses", func(t *testing.T) {
		gh := &fakeRunner{respond: func([]string) (string, error) { return "", errors.New("boom") }}
		git := cleanGit("1")
		installFakes(t, gh, git)
		if _, _, err := VerifyPublication(context.Background(), PublicationRequest{Repo: "o/r", WorkDir: "/w", PRURL: "https://github.com/o/r/pull/7"}); err == nil {
			t.Fatal("expected error")
		}
		assertNoWrites(t, gh, git)
	})

	t.Run("missing identity fields refuse", func(t *testing.T) {
		gh := &fakeRunner{respond: func([]string) (string, error) {
			return `{"number":7,"state":"OPEN","isDraft":true,"baseRefName":"main","headRefName":"feat/x","headRefOid":"` + testSHA + `"}`, nil
		}}
		installFakes(t, gh, cleanGit("1"))
		if _, _, err := VerifyPublication(context.Background(), PublicationRequest{Repo: "o/r", WorkDir: "/w", PRURL: "https://github.com/o/r/pull/7"}); err == nil {
			t.Fatal("expected error")
		}
	})
}

func TestPublishPRVerifiesCheckout(t *testing.T) {
	t.Run("omitted branch publishes verified branch with refspec", func(t *testing.T) {
		gh := &fakeRunner{respond: func([]string) (string, error) { return "https://github.com/o/r/pull/7", nil }}
		git := cleanGit("1")
		installFakes(t, gh, git)
		if _, err := PublishPR(context.Background(), PublishOptions{Repo: "o/r", WorkDir: "/w", IssueNumber: 5, Milestone: "m"}); err != nil {
			t.Fatalf("PublishPR: %v", err)
		}
		p := pushCalls(git)
		if len(p) != 1 || !hasArgs(p[0], "push", "-u", "origin", "refs/heads/feat/x:refs/heads/feat/x") {
			t.Errorf("push calls = %v", p)
		}
		if len(gh.calls) != 1 || !hasArgs(gh.calls[0], "--head", "feat/x") {
			t.Errorf("gh calls = %v", gh.calls)
		}
	})

	refusals := map[string]struct {
		branch string
		state  gitState
	}{
		"wrong checkout":     {"feat/x", func() gitState { s := cleanState("1"); s.ref = "refs/heads/feat/y"; return s }()},
		"refspec branch":     {"feat/x:main", cleanState("1")},
		"protected checkout": {"", func() gitState { s := cleanState("1"); s.ref = "refs/heads/main"; return s }()},
		"foreign origin":     {"feat/x", func() gitState { s := cleanState("1"); s.origin = "git@github.com:evil/r.git"; return s }()},
	}
	for name, c := range refusals {
		t.Run("refuses "+name, func(t *testing.T) {
			gh := &fakeRunner{}
			git := fakeGit(c.state)
			installFakes(t, gh, git)
			if _, err := PublishPR(context.Background(), PublishOptions{Repo: "o/r", WorkDir: "/w", Branch: c.branch, IssueNumber: 5, Milestone: "m"}); err == nil {
				t.Fatal("expected error")
			}
			if len(gh.calls) != 0 {
				t.Errorf("unexpected gh calls: %v", gh.calls)
			}
			assertNoWrites(t, gh, git)
		})
	}
}

// gitFixture creates a real repository with one commit on feat/x and an
// origin pointing at github.com/o/r (never contacted).
func gitFixture(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	empty := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", empty)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run("init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("add", "f.txt")
	run("commit", "-q", "-m", "init")
	run("checkout", "-q", "-b", "feat/x")
	run("remote", "add", "origin", "https://github.com/o/r.git")
	return dir
}

func TestVerifyCheckoutRealGit(t *testing.T) {
	dir := gitFixture(t)
	head, err := hostcmd.Git(context.Background(), dir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}

	co, err := VerifyCheckout(context.Background(), dir, "o/r", "")
	if err != nil {
		t.Fatalf("VerifyCheckout: %v", err)
	}
	if co.Branch != "feat/x" || co.HeadSHA != head {
		t.Errorf("checkout = %+v, want feat/x at %s", co, head)
	}
	if _, err := VerifyCheckout(context.Background(), dir, "o/r", "feat/y"); err == nil {
		t.Error("expected mismatch error")
	}
	if _, err := VerifyCheckout(context.Background(), dir, "evil/r", "feat/x"); err == nil {
		t.Error("expected origin mismatch error")
	}

	if _, err := hostcmd.Git(context.Background(), dir, "remote", "set-url", "--push", "origin", "https://github.com/evil/r.git"); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyCheckout(context.Background(), dir, "o/r", "feat/x"); err == nil {
		t.Error("expected push URL mismatch error")
	}
	if _, err := hostcmd.Git(context.Background(), dir, "remote", "set-url", "--push", "origin", "git@github.com:o/r.git"); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyCheckout(context.Background(), dir, "o/r", "feat/x"); err != nil {
		t.Errorf("ssh push URL for same repo: %v", err)
	}

	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("dirty"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyCheckout(context.Background(), dir, "o/r", "feat/x"); err == nil {
		t.Error("expected dirty error")
	}
	if _, err := hostcmd.Git(context.Background(), dir, "checkout", "-q", "--", "f.txt"); err != nil {
		t.Fatal(err)
	}

	if _, err := hostcmd.Git(context.Background(), dir, "checkout", "-q", "--detach"); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyCheckout(context.Background(), dir, "o/r", ""); err == nil {
		t.Error("expected detached error")
	}
	if _, err := hostcmd.Git(context.Background(), dir, "checkout", "-q", "main"); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyCheckout(context.Background(), dir, "o/r", ""); err == nil {
		t.Error("expected protected branch error")
	}
}

func TestVerifyReviewHead(t *testing.T) {
	const prURL = "https://github.com/o/r/pull/7"

	t.Run("matching clean checkout and Draft head", func(t *testing.T) {
		gh := prGH(t, goodPR())
		git := cleanGit("1")
		installFakes(t, gh, git)
		sha, err := VerifyReviewHead(context.Background(), "o/r", "/w", "feat/x", prURL)
		if err != nil {
			t.Fatalf("VerifyReviewHead: %v", err)
		}
		if sha != testSHA {
			t.Errorf("sha = %q, want %q", sha, testSHA)
		}
		assertNoWrites(t, gh, git)
	})

	prMutations := map[string]func(*prJSON){
		"external push":  func(p *prJSON) { p.HeadRefOid = strings.Repeat("f", 40) },
		"ready PR":       func(p *prJSON) { p.IsDraft = false },
		"closed PR":      func(p *prJSON) { p.State = "CLOSED" },
		"renamed branch": func(p *prJSON) { p.HeadRefName = "feat/y" },
	}
	for name, m := range prMutations {
		t.Run("refuses "+name, func(t *testing.T) {
			p := goodPR()
			m(&p)
			gh := prGH(t, p)
			git := cleanGit("1")
			installFakes(t, gh, git)
			if _, err := VerifyReviewHead(context.Background(), "o/r", "/w", "feat/x", prURL); err == nil {
				t.Fatal("expected error")
			}
			assertNoWrites(t, gh, git)
		})
	}

	checkoutCases := map[string]struct {
		branch string
		state  gitState
	}{
		"local edits":     {"feat/x", func() gitState { s := cleanState("1"); s.status = " M main.go"; return s }()},
		"switched branch": {"feat/x", func() gitState { s := cleanState("1"); s.ref = "refs/heads/feat/y"; return s }()},
		"detached HEAD":   {"feat/x", func() gitState { s := cleanState("1"); s.ref = ""; return s }()},
		"empty branch":    {"", cleanState("1")},
	}
	for name, c := range checkoutCases {
		t.Run("refuses "+name, func(t *testing.T) {
			gh := prGH(t, goodPR())
			git := fakeGit(c.state)
			installFakes(t, gh, git)
			if _, err := VerifyReviewHead(context.Background(), "o/r", "/w", c.branch, prURL); err == nil {
				t.Fatal("expected error")
			}
			if len(gh.calls) != 0 {
				t.Errorf("gh must not be queried for an unverified checkout: %v", gh.calls)
			}
			assertNoWrites(t, gh, git)
		})
	}

	t.Run("failed head lookup refuses", func(t *testing.T) {
		gh := &fakeRunner{respond: func([]string) (string, error) { return "", errors.New("api down") }}
		git := cleanGit("1")
		installFakes(t, gh, git)
		if _, err := VerifyReviewHead(context.Background(), "o/r", "/w", "feat/x", prURL); err == nil {
			t.Fatal("expected error")
		}
		assertNoWrites(t, gh, git)
	})
}

func TestReviewHeadMismatchRequiresDraft(t *testing.T) {
	for _, draft := range []bool{true, false} {
		p := goodPR()
		p.IsDraft = draft
		p.HeadRefOid = strings.Repeat("f", 40)
		installFakes(t, prGH(t, p), cleanGit("1"))
		_, err := VerifyReviewHead(context.Background(), "o/r", "/w", "feat/x", "https://github.com/o/r/pull/7")
		var mismatch *HeadMismatchError
		if err == nil || errors.As(err, &mismatch) != draft {
			t.Fatalf("draft=%v: %v", draft, err)
		}
		if draft && (mismatch.Published != p.HeadRefOid || mismatch.Local != testSHA) {
			t.Fatal(mismatch)
		}
	}
}
