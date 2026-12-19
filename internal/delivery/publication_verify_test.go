package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"dumb-factory/internal/github"
)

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
		pub := newTestPublisher(t, &fakeRunner{}, git)
		co, pr, err := pub.verifyPublication(context.Background(), publicationRequest{Repo: "o/r", WorkDir: "/w"})
		if err != nil {
			t.Fatalf("verifyPublication: %v", err)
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
			pub := newTestPublisher(t, gh, git)
			if _, _, err := pub.verifyPublication(context.Background(), publicationRequest{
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
		pub := newTestPublisher(t, nil, git)
		if _, _, err := pub.verifyPublication(context.Background(), publicationRequest{Repo: "o", WorkDir: "/w"}); err == nil {
			t.Fatal("expected error")
		}
	})
}

func TestVerifyPublicationSuppliedPR(t *testing.T) {
	t.Run("matching draft PR is accepted", func(t *testing.T) {
		gh := prGH(t, goodPR())
		git := cleanGit("1")
		pub := newTestPublisher(t, gh, git)
		_, pr, err := pub.verifyPublication(context.Background(), publicationRequest{
			Repo: "o/r", WorkDir: "/w", PRURL: "https://github.com/O/R/pull/7", RequireDraft: true,
		})
		if err != nil {
			t.Fatalf("verifyPublication: %v", err)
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
		pub := newTestPublisher(t, gh, cleanGit("1"))
		if _, _, err := pub.verifyPublication(context.Background(), publicationRequest{
			Repo: "o/r", WorkDir: "/w", PRURL: p.URL,
		}); err != nil {
			t.Fatalf("verifyPublication: %v", err)
		}
	})

	// The full PR identity matrix is tested on github.Client.VerifyPR; these
	// cases check that the runner refuses on that result and never writes.
	mutate := map[string]func(*prJSON){
		"non-draft review target": func(p *prJSON) { p.IsDraft = false },
		"closed":                  func(p *prJSON) { p.State = "CLOSED" },
		"other head branch":       func(p *prJSON) { p.HeadRefName = "feat/other" },
		"other head sha":          func(p *prJSON) { p.HeadRefOid = strings.Repeat("f", 40) },
		"fork head":               func(p *prJSON) { p.IsCrossRepository = true; p.HeadRepositoryOwner.Login = "evil" },
	}
	for name, m := range mutate {
		t.Run("refuses "+name, func(t *testing.T) {
			p := goodPR()
			m(&p)
			gh := prGH(t, p)
			git := cleanGit("1")
			pub := newTestPublisher(t, gh, git)
			if _, _, err := pub.verifyPublication(context.Background(), publicationRequest{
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
			pub := newTestPublisher(t, gh, git)
			if _, _, err := pub.verifyPublication(context.Background(), publicationRequest{Repo: "o/r", WorkDir: "/w", PRURL: u}); err == nil {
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
		pub := newTestPublisher(t, gh, git)
		if _, _, err := pub.verifyPublication(context.Background(), publicationRequest{Repo: "o/r", WorkDir: "/w", PRURL: "https://github.com/o/r/pull/7"}); err == nil {
			t.Fatal("expected error")
		}
		assertNoWrites(t, gh, git)
	})

	t.Run("missing identity fields refuse", func(t *testing.T) {
		gh := &fakeRunner{respond: func([]string) (string, error) {
			return `{"number":7,"state":"OPEN","isDraft":true,"baseRefName":"main","headRefName":"feat/x","headRefOid":"` + testSHA + `"}`, nil
		}}
		pub := newTestPublisher(t, gh, cleanGit("1"))
		if _, _, err := pub.verifyPublication(context.Background(), publicationRequest{Repo: "o/r", WorkDir: "/w", PRURL: "https://github.com/o/r/pull/7"}); err == nil {
			t.Fatal("expected error")
		}
	})
}

func TestPublishPRVerifiesCheckout(t *testing.T) {
	t.Run("omitted branch publishes verified branch with refspec", func(t *testing.T) {
		gh := &fakeRunner{respond: func([]string) (string, error) { return "https://github.com/o/r/pull/7", nil }}
		git := cleanGit("1")
		pub := newTestPublisher(t, gh, git)
		if _, err := pub.publishPR(context.Background(), publishOptions{Repo: "o/r", WorkDir: "/w", IssueNumber: 5, Milestone: "m"}); err != nil {
			t.Fatalf("publishPR: %v", err)
		}
		p := pushCalls(git)
		if len(p) != 1 || !hasArgs(p[0], "push", "origin", testSHA+"^{commit}:refs/heads/feat/x") {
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
			pub := newTestPublisher(t, gh, git)
			if _, err := pub.publishPR(context.Background(), publishOptions{Repo: "o/r", WorkDir: "/w", Branch: c.branch, IssueNumber: 5, Milestone: "m"}); err == nil {
				t.Fatal("expected error")
			}
			if len(gh.calls) != 0 {
				t.Errorf("unexpected gh calls: %v", gh.calls)
			}
			assertNoWrites(t, gh, git)
		})
	}
}

// publicationGitFixture creates a real repository with one commit on feat/x and an
// origin pointing at github.com/o/r (never contacted).
func publicationGitFixture(t *testing.T) string {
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

func TestVerifyReviewHead(t *testing.T) {
	const prURL = "https://github.com/o/r/pull/7"

	t.Run("matching clean checkout and Draft head", func(t *testing.T) {
		gh := prGH(t, goodPR())
		git := cleanGit("1")
		pub := newTestPublisher(t, gh, git)
		sha, err := pub.verifyReviewHead(context.Background(), "o/r", "/w", "feat/x", prURL)
		if err != nil {
			t.Fatalf("verifyReviewHead: %v", err)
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
			pub := newTestPublisher(t, gh, git)
			if _, err := pub.verifyReviewHead(context.Background(), "o/r", "/w", "feat/x", prURL); err == nil {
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
			pub := newTestPublisher(t, gh, git)
			if _, err := pub.verifyReviewHead(context.Background(), "o/r", "/w", c.branch, prURL); err == nil {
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
		pub := newTestPublisher(t, gh, git)
		if _, err := pub.verifyReviewHead(context.Background(), "o/r", "/w", "feat/x", prURL); err == nil {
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
		pub := newTestPublisher(t, prGH(t, p), cleanGit("1"))
		_, err := pub.verifyReviewHead(context.Background(), "o/r", "/w", "feat/x", "https://github.com/o/r/pull/7")
		var mismatch *github.HeadMismatchError
		if err == nil || errors.As(err, &mismatch) != draft {
			t.Fatalf("draft=%v: %v", draft, err)
		}
		if draft && (mismatch.Published != p.HeadRefOid || mismatch.Local != testSHA) {
			t.Fatal(mismatch)
		}
	}
}
