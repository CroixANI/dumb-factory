package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const identityPRURL = "https://github.com/o/r/pull/7"

// identityPR describes a gh pr view response for VerifyPR.
type identityPR struct {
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

func goodIdentityPR() identityPR {
	p := identityPR{
		Number: 7, URL: identityPRURL, State: "OPEN", IsDraft: true,
		BaseRefName: "main", HeadRefName: "feat/x", HeadRefOid: testSHA,
	}
	p.HeadRepository.Name = "r"
	p.HeadRepositoryOwner.Login = "o"
	return p
}

func goodExpectation() PRExpectation {
	return PRExpectation{Repo: "o/r", Branch: "feat/x", HeadSHA: testSHA, RequireDraft: true}
}

// identityGH returns a client whose gh answers every command with pr and
// records the arguments of each call.
func identityGH(t *testing.T, pr identityPR) (*Client, *[][]string) {
	t.Helper()
	raw, err := json.Marshal(pr)
	if err != nil {
		t.Fatal(err)
	}
	return routeGH(t, func([]string) (string, error) { return string(raw), nil })
}

func TestVerifyPRAcceptsMatchingPR(t *testing.T) {
	gh, calls := identityGH(t, goodIdentityPR())
	pr, err := gh.VerifyPR(context.Background(), identityPRURL, goodExpectation())
	if err != nil {
		t.Fatalf("VerifyPR: %v", err)
	}
	if want := (&PRInfo{URL: identityPRURL, Number: 7, IsDraft: true}); !reflect.DeepEqual(pr, want) {
		t.Errorf("pr = %+v, want %+v", pr, want)
	}
	want := [][]string{{"pr", "view", "7", "--repo", "o/r", "--json", prViewFields}}
	if !reflect.DeepEqual(*calls, want) {
		t.Errorf("gh calls = %v, want %v", *calls, want)
	}
	if prViewFields != "number,url,state,isDraft,isCrossRepository,baseRefName,headRefName,headRefOid,headRepository,headRepositoryOwner" {
		t.Errorf("prViewFields = %q", prViewFields)
	}
}

func TestVerifyPRCaseHandling(t *testing.T) {
	p := goodIdentityPR()
	p.State = "open"
	p.HeadRefOid = strings.ToUpper(testSHA)
	p.HeadRepository.Name = "R"
	p.HeadRepositoryOwner.Login = "O"
	gh, calls := identityGH(t, p)
	pr, err := gh.VerifyPR(context.Background(), "https://github.com/O/R/pull/7", PRExpectation{
		Repo: "o/r", Branch: "feat/x", HeadSHA: testSHA, RequireDraft: true,
	})
	if err != nil {
		t.Fatalf("VerifyPR: %v", err)
	}
	// GitHub's URL names the same repository and number, so it is canonical.
	if pr.URL != identityPRURL {
		t.Errorf("URL = %q, want GitHub's URL %q", pr.URL, identityPRURL)
	}
	// The configured repository, not the URL spelling, is passed to gh.
	if len(*calls) != 1 || !hasArgs((*calls)[0], "--repo", "o/r") {
		t.Errorf("gh calls = %v", *calls)
	}

	// The head branch comparison is case-sensitive.
	p = goodIdentityPR()
	p.HeadRefName = "Feat/x"
	gh, _ = identityGH(t, p)
	if _, err := gh.VerifyPR(context.Background(), identityPRURL, goodExpectation()); err == nil ||
		err.Error() != fmt.Sprintf("PR %s head branch is %q, not %q", identityPRURL, "Feat/x", "feat/x") {
		t.Errorf("branch case error = %v", err)
	}
}

func TestVerifyPRCanonicalURLFallback(t *testing.T) {
	const asked = "https://github.com/O/R/pull/7"
	cases := map[string]struct {
		reported string
		want     string
	}{
		"reported URL": {identityPRURL, identityPRURL},
		"padded URL":   {"  " + identityPRURL + "\n", identityPRURL},
		"empty":        {"", asked},
		"not a PR URL": {"https://example.com/o/r/pull/7", asked},
		"other repo":   {"https://github.com/x/y/pull/7", asked},
		"other number": {"https://github.com/o/r/pull/8", asked},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			p := goodIdentityPR()
			p.URL = c.reported
			gh, _ := identityGH(t, p)
			pr, err := gh.VerifyPR(context.Background(), asked, goodExpectation())
			if err != nil {
				t.Fatalf("VerifyPR: %v", err)
			}
			if pr.URL != c.want || pr.Number != 7 || !pr.IsDraft {
				t.Errorf("pr = %+v, want URL %q", pr, c.want)
			}
		})
	}
}

func TestVerifyPRDraftRequirement(t *testing.T) {
	p := goodIdentityPR()
	p.IsDraft = false
	gh, _ := identityGH(t, p)

	pr, err := gh.VerifyPR(context.Background(), identityPRURL, PRExpectation{Repo: "o/r", Branch: "feat/x", HeadSHA: testSHA})
	if err != nil || pr.IsDraft {
		t.Fatalf("Ready PR without RequireDraft = %+v, %v", pr, err)
	}
	_, err = gh.VerifyPR(context.Background(), identityPRURL, goodExpectation())
	if want := "PR " + identityPRURL + " is not a Draft; refusing automated review"; err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}

	// The Draft check precedes the commit check, so a Ready PR with a moved
	// head is not reported as a retryable head mismatch.
	p.HeadRefOid = strings.Repeat("f", 40)
	gh, _ = identityGH(t, p)
	_, err = gh.VerifyPR(context.Background(), identityPRURL, goodExpectation())
	var mismatch *HeadMismatchError
	if err == nil || errors.As(err, &mismatch) {
		t.Fatalf("error = %v, want a non-mismatch refusal", err)
	}
}

func TestVerifyPRRefusals(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*identityPR)
		want   string
	}{
		{"closed", func(p *identityPR) { p.State = "CLOSED" }, "PR " + identityPRURL + " is CLOSED, not open"},
		{"merged", func(p *identityPR) { p.State = "MERGED" }, "PR " + identityPRURL + " is MERGED, not open"},
		{"base not main", func(p *identityPR) { p.BaseRefName = "release" }, `PR ` + identityPRURL + ` targets "release", not main`},
		{"other head branch", func(p *identityPR) { p.HeadRefName = "feat/other" },
			`PR ` + identityPRURL + ` head branch is "feat/other", not "feat/x"`},
		{"other number", func(p *identityPR) { p.Number = 8 }, "PR " + identityPRURL + ": GitHub returned PR #8"},
		{"fork head", func(p *identityPR) { p.IsCrossRepository = true; p.HeadRepositoryOwner.Login = "evil" },
			"PR " + identityPRURL + " does not come from configured repository o/r"},
		{"cross repo flag", func(p *identityPR) { p.IsCrossRepository = true },
			"PR " + identityPRURL + " does not come from configured repository o/r"},
		{"other head repo", func(p *identityPR) { p.HeadRepository.Name = "other" },
			"PR " + identityPRURL + " does not come from configured repository o/r"},
		{"non-draft", func(p *identityPR) { p.IsDraft = false }, "PR " + identityPRURL + " is not a Draft; refusing automated review"},
		{"other head sha", func(p *identityPR) { p.HeadRefOid = strings.Repeat("f", 40) },
			"PR " + identityPRURL + " head commit " + strings.Repeat("f", 40) + " does not match local " + testSHA},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := goodIdentityPR()
			c.mutate(&p)
			gh, calls := identityGH(t, p)
			pr, err := gh.VerifyPR(context.Background(), identityPRURL, goodExpectation())
			if pr != nil || err == nil || err.Error() != c.want {
				t.Fatalf("VerifyPR = %+v, %v; want error %q", pr, err, c.want)
			}
			if len(*calls) != 1 {
				t.Errorf("gh calls = %v, want one pr view", *calls)
			}
		})
	}
}

func TestVerifyPRTypedErrors(t *testing.T) {
	for _, state := range []string{"CLOSED", "MERGED"} {
		p := goodIdentityPR()
		p.State = state
		gh, _ := identityGH(t, p)
		_, err := gh.VerifyPR(context.Background(), identityPRURL, goodExpectation())
		var notOpen *PRNotOpenError
		if !errors.As(err, &notOpen) || notOpen.URL != identityPRURL || notOpen.State != state {
			t.Errorf("%s: error = %#v, want PRNotOpenError", state, err)
		}
	}

	p := goodIdentityPR()
	p.HeadRefOid = strings.Repeat("f", 40)
	gh, _ := identityGH(t, p)
	_, err := gh.VerifyPR(context.Background(), identityPRURL, goodExpectation())
	var mismatch *HeadMismatchError
	if !errors.As(err, &mismatch) || mismatch.URL != identityPRURL ||
		mismatch.Published != p.HeadRefOid || mismatch.Local != testSHA {
		t.Fatalf("error = %#v, want HeadMismatchError", err)
	}
	// Wrapping keeps the typed error reachable for errors.As consumers.
	wrapped := fmt.Errorf("verify review head: %w", err)
	if !errors.As(wrapped, &mismatch) {
		t.Fatal("wrapped HeadMismatchError is not reachable")
	}
}

// TestVerifyPRValidatesBeforeCalling checks the validation order: URL, then
// repository, branch and expected commit, all before any gh call.
func TestVerifyPRValidatesBeforeCalling(t *testing.T) {
	cases := []struct {
		name string
		url  string
		want PRExpectation
		msg  string
	}{
		{"not a URL", "not a url", goodExpectation(), `PR URL "not a url" is not a github.com pull request URL`},
		{"foreign host", "https://evil.com/o/r/pull/7", goodExpectation(), `PR URL "https://evil.com/o/r/pull/7" is not a github.com pull request URL`},
		{"foreign repo", "https://github.com/evil/r/pull/7", goodExpectation(),
			"PR https://github.com/evil/r/pull/7 belongs to evil/r, not configured repository o/r"},
		{"URL error precedes repo", "https://github.com/evil/r/pull/x", PRExpectation{Repo: "o/r", Branch: "main", HeadSHA: "x"},
			`PR URL "https://github.com/evil/r/pull/x" has invalid number`},
		{"repo precedes branch", "https://github.com/evil/r/pull/7", PRExpectation{Repo: "o/r", Branch: "main", HeadSHA: "x"},
			"PR https://github.com/evil/r/pull/7 belongs to evil/r, not configured repository o/r"},
		{"protected branch", identityPRURL, PRExpectation{Repo: "o/r", Branch: "main", HeadSHA: "x"}, "verify PR " + identityPRURL + ": "},
		{"option branch", identityPRURL, PRExpectation{Repo: "o/r", Branch: "--mirror", HeadSHA: testSHA}, "verify PR " + identityPRURL + ": "},
		{"branch precedes head", identityPRURL, PRExpectation{Repo: "o/r", Branch: "", HeadSHA: "x"}, "verify PR " + identityPRURL + ": "},
		{"short head", identityPRURL, PRExpectation{Repo: "o/r", Branch: "feat/x", HeadSHA: "deadbeef"},
			`verify PR ` + identityPRURL + `: invalid expected head "deadbeef"`},
		{"upper-case head", identityPRURL, PRExpectation{Repo: "o/r", Branch: "feat/x", HeadSHA: strings.ToUpper(testSHA)},
			`verify PR ` + identityPRURL + `: invalid expected head "` + strings.ToUpper(testSHA) + `"`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gh, calls := identityGH(t, goodIdentityPR())
			pr, err := gh.VerifyPR(context.Background(), c.url, c.want)
			if pr != nil || err == nil || !strings.HasPrefix(err.Error(), c.msg) {
				t.Fatalf("VerifyPR = %+v, %v; want error starting %q", pr, err, c.msg)
			}
			if len(*calls) != 0 {
				t.Errorf("gh must not be called: %v", *calls)
			}
		})
	}
}

func TestVerifyPRGHFailure(t *testing.T) {
	lost := errors.New("api down")
	gh, _ := routeGH(t, func([]string) (string, error) { return "", lost })
	pr, err := gh.VerifyPR(context.Background(), identityPRURL, goodExpectation())
	if pr != nil || !errors.Is(err, lost) || err.Error() != "gh pr view "+identityPRURL+": api down" {
		t.Fatalf("VerifyPR = %+v, %v", pr, err)
	}
}

func TestVerifyPRMalformedResponses(t *testing.T) {
	cases := map[string]string{
		"not JSON":        "oops",
		"empty object":    "{}",
		"missing repo":    `{"number":7,"state":"OPEN","isDraft":true,"baseRefName":"main","headRefName":"feat/x","headRefOid":"` + testSHA + `"}`,
		"missing cross":   `{"number":7,"state":"OPEN","isDraft":true,"baseRefName":"main","headRefName":"feat/x","headRefOid":"` + testSHA + `","headRepository":{"name":"r"},"headRepositoryOwner":{"login":"o"}}`,
		"missing owner":   `{"number":7,"state":"OPEN","isDraft":true,"isCrossRepository":false,"baseRefName":"main","headRefName":"feat/x","headRefOid":"` + testSHA + `","headRepository":{"name":"r"}}`,
		"null repository": `{"number":7,"state":"OPEN","isDraft":true,"isCrossRepository":false,"baseRefName":"main","headRefName":"feat/x","headRefOid":"` + testSHA + `","headRepository":null,"headRepositoryOwner":{"login":"o"}}`,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			gh, _ := routeGH(t, func([]string) (string, error) { return raw, nil })
			pr, err := gh.VerifyPR(context.Background(), identityPRURL, goodExpectation())
			if pr != nil || err == nil {
				t.Fatalf("VerifyPR = %+v, %v; want error", pr, err)
			}
		})
	}
	gh, _ := routeGH(t, func([]string) (string, error) { return "oops", nil })
	if _, err := gh.VerifyPR(context.Background(), identityPRURL, goodExpectation()); err == nil ||
		!strings.HasPrefix(err.Error(), "decode gh pr view "+identityPRURL+": ") {
		t.Errorf("decode error = %v", err)
	}
}

func TestVerifyPRCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var seen context.Context
	gh := NewClient(func(ctx context.Context, _ ...string) (string, error) {
		seen = ctx
		cancel()
		return "", ctx.Err()
	})
	pr, err := gh.VerifyPR(ctx, identityPRURL, goodExpectation())
	if pr != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("VerifyPR = %+v, %v; want context.Canceled", pr, err)
	}
	if seen != ctx {
		t.Error("VerifyPR did not pass its context to gh")
	}

	// A canceled context still fails validation without reaching gh.
	called := false
	gh = NewClient(func(context.Context, ...string) (string, error) { called = true; return "", nil })
	if _, err := gh.VerifyPR(ctx, "not a url", goodExpectation()); err == nil || called {
		t.Fatalf("invalid URL: err = %v, gh called = %v", err, called)
	}
}

// TestVerifyPRIndependentConcurrentClients runs clients with different fake
// gh runners in parallel: each verifies its own PR and never sees another
// client's calls or responses.
func TestVerifyPRIndependentConcurrentClients(t *testing.T) {
	const clients = 8
	type result struct {
		pr    *PRInfo
		err   error
		calls [][]string
	}
	results := make([]result, clients)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < clients; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			number := i + 1
			p := goodIdentityPR()
			p.Number = number
			p.URL = fmt.Sprintf("https://github.com/o/r/pull/%d", number)
			p.HeadRefName = fmt.Sprintf("feat/c%d", i)
			p.IsDraft = i%2 == 0
			raw, err := json.Marshal(p)
			if err != nil {
				results[i].err = err
				return
			}
			var calls [][]string
			gh := NewClient(func(_ context.Context, args ...string) (string, error) {
				calls = append(calls, append([]string(nil), args...))
				return string(raw), nil
			})
			<-start
			pr, err := gh.VerifyPR(context.Background(), p.URL, PRExpectation{
				Repo: "o/r", Branch: p.HeadRefName, HeadSHA: testSHA, RequireDraft: p.IsDraft,
			})
			results[i] = result{pr: pr, err: err, calls: calls}
		}(i)
	}
	close(start)
	wg.Wait()

	for i, r := range results {
		number := i + 1
		if r.err != nil {
			t.Errorf("client %d: %v", i, r.err)
			continue
		}
		wantURL := fmt.Sprintf("https://github.com/o/r/pull/%d", number)
		if r.pr.Number != number || r.pr.URL != wantURL || r.pr.IsDraft != (i%2 == 0) {
			t.Errorf("client %d: pr = %+v", i, r.pr)
		}
		wantCall := []string{"pr", "view", fmt.Sprint(number), "--repo", "o/r", "--json", prViewFields}
		if len(r.calls) != 1 || !reflect.DeepEqual(r.calls[0], wantCall) {
			t.Errorf("client %d: calls = %v", i, r.calls)
		}
	}
}

// TestVerifyPRSharedClientConcurrentUse checks that one Client, which holds
// no mutable state, verifies different PRs from several goroutines.
func TestVerifyPRSharedClientConcurrentUse(t *testing.T) {
	gh := NewClient(func(_ context.Context, args ...string) (string, error) {
		p := goodIdentityPR()
		number, err := strconv.Atoi(args[2])
		if err != nil {
			return "", err
		}
		p.Number = number
		p.URL = fmt.Sprintf("https://github.com/o/r/pull/%d", p.Number)
		raw, err := json.Marshal(p)
		return string(raw), err
	})
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for n := 1; n <= 16; n++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			url := fmt.Sprintf("https://github.com/o/r/pull/%d", n)
			pr, err := gh.VerifyPR(context.Background(), url, goodExpectation())
			switch {
			case err != nil:
				errs <- err
			case pr.Number != n || pr.URL != url:
				errs <- fmt.Errorf("PR %d verified as %+v", n, pr)
			}
		}(n)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}
