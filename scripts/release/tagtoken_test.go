package main

import (
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
)

const appRejection = " ! [remote rejected] release/1.2.3 -> release/1.2.3 (refusing to allow a GitHub App to create or update workflow `.github/workflows/ci.yml` without `workflows` permission)\n"

func TestDedicatedTokenReachesOnlyRestrictedWrites(t *testing.T) {
	encoded := base64.StdEncoding.EncodeToString([]byte("x-access-token:dedicated"))
	gitEnv := []string{
		"GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_0=http.https://github.com/.extraheader", "GIT_CONFIG_VALUE_0=",
		"GIT_CONFIG_KEY_1=http.https://github.com/.extraheader", "GIT_CONFIG_VALUE_1=AUTHORIZATION: basic " + encoded,
	}
	ghEnv := []string{"GH_TOKEN=dedicated"}
	const (
		push    = "git push origin"
		create  = "gh release create"
		publish = "gh api repos/{owner}/{repo}/releases/42"
	)
	for _, tt := range []struct {
		name, event, token string
		want               map[string][]string
	}{
		{"milestone without secret", "milestone", "", map[string][]string{push: nil, create: nil, publish: nil}},
		{"milestone with secret", "milestone", "dedicated", map[string][]string{push: gitEnv, create: ghEnv, publish: ghEnv}},
		{"existing tag without secret", "push", "", map[string][]string{create: nil, publish: nil}},
		{"existing tag with secret", "push", "dedicated", map[string][]string{create: ghEnv, publish: ghEnv}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newRemote(t, tt.event, "1.2.3")
			f.tagToken = tt.token
			writes := append(append([]string{"create"}, f.names()...), "publish")
			if tt.event == "milestone" {
				f.tagCommit = ""
				writes = append([]string{"tag", "push"}, writes...)
			}
			f.run = func(args ...string) ([]byte, error) {
				if slices.ContainsFunc(args, func(arg string) bool {
					return strings.Contains(arg, "dedicated") || strings.Contains(arg, encoded)
				}) {
					t.Errorf("token in arguments %q", args)
				}
				return f.command(args...)
			}
			f.check(t, false, writes...)
			if !reflect.DeepEqual(f.envs, tt.want) {
				t.Errorf("environments = %q, want %q", f.envs, tt.want)
			}
		})
	}
}

func TestDraftAuthorMatchesTheTokenInUse(t *testing.T) {
	for _, tt := range []struct {
		author, token string
		accepted      bool
	}{
		{"github-actions[bot]", "", true},
		{"github-actions[bot]", "dedicated", true},
		{"owner", "dedicated", true},
		{"owner", "", false},
		{"person", "dedicated", false},
	} {
		f := newRemote(t, "push", "1.2.3")
		f.existing(true, len(f.files))
		f.list[0].Author.Login, f.tagToken = tt.author, tt.token
		if err := f.publish(); (err == nil) != tt.accepted {
			t.Errorf("draft by %q with token %q: error = %v, want accepted %t", tt.author, tt.token, err, tt.accepted)
		}
	}
}

func TestReleaseWriteRejection(t *testing.T) {
	const forbidden = "HTTP 403: Resource not accessible by integration (https://api.github.com/repos/o/r/releases)\n"
	for _, tt := range []struct {
		name, command, token, stderr string
		hinted                       bool
	}{
		{"create without secret", "create", "", forbidden, true},
		{"create hidden without secret", "create", "", "HTTP 404: Not Found\n", true},
		{"create with secret", "create", "dedicated", forbidden, false},
		{"create with another failure", "create", "", "HTTP 502: Bad Gateway\n", false},
		{"publish without secret", "PATCH", "", "gh: Resource not accessible by integration (HTTP 403)\n", true},
		{"publish with secret", "PATCH", "dedicated", "gh: Resource not accessible by integration (HTTP 403)\n", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newRemote(t, "push", "1.2.3")
			f.tagToken = tt.token
			f.run = func(args ...string) ([]byte, error) {
				if slices.Contains(args, tt.command) {
					return nil, &exec.ExitError{Stderr: []byte(tt.stderr)}
				}
				return f.command(args...)
			}
			err := f.publish()
			if err == nil {
				t.Fatal("the rejected write was accepted")
			}
			const hint = "the Actions secret RELEASE_TAG_TOKEN is not set; to recover, set the secret and rerun the failed job"
			if strings.Contains(err.Error(), hint) != tt.hinted {
				t.Errorf("error = %q, want hint %t", err, tt.hinted)
			}
		})
	}
}

func TestTagTokenLeavesTheInheritedEnvironment(t *testing.T) {
	for _, tt := range []struct{ value, want string }{{"", ""}, {" \n", ""}, {"dedicated\n", "dedicated"}} {
		t.Setenv(tagTokenName, tt.value)
		token, err := takeTagToken()
		if err != nil || token != tt.want {
			t.Errorf("token = %q, %v, want %q", token, err, tt.want)
		}
		if _, present := os.LookupEnv(tagTokenName); present {
			t.Errorf("%s stays in the environment of later commands", tagTokenName)
		}
	}
}

func TestTagPushRejection(t *testing.T) {
	const hint = "Actions secret RELEASE_TAG_TOKEN is not set"
	for _, tt := range []struct {
		name, token, stderr string
		hinted              bool
	}{
		{"without secret", "", appRejection, true},
		{"with secret", "dedicated", appRejection, false},
		{"another reason", "", "fatal: unable to access the remote\n", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newRemote(t, "milestone", "1.2.3")
			f.tagCommit, f.tagToken = "", tt.token
			f.run = func(args ...string) ([]byte, error) {
				if args[1] == "push" {
					return nil, &exec.ExitError{Stderr: []byte(tt.stderr)}
				}
				return f.command(args...)
			}
			err := f.publish()
			if err == nil || !strings.Contains(err.Error(), "missing remote tag release/1.2.3") {
				t.Fatalf("publish error = %v", err)
			}
			for _, part := range []string{
				hint,
				"`git tag -a release/1.2.3 " + verified + " -m \"Release 1.2.3\"`",
				"`git push origin refs/tags/release/1.2.3`",
			} {
				if strings.Contains(err.Error(), part) != tt.hinted {
					t.Errorf("error %q contains %q = %t, want %t", err, part, !tt.hinted, tt.hinted)
				}
			}
			if strings.Contains(err.Error(), "dedicated") {
				t.Errorf("error %q contains the token", err)
			}
		})
	}
}

func TestDedicatedTokenReplacesCheckoutCredentials(t *testing.T) {
	var mu sync.Mutex
	var received []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		received = append(received, strings.Join(r.Header.Values("Authorization"), ", "))
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	for key, value := range map[string]string{
		"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_COUNT": "0", "GIT_CONFIG_PARAMETERS": "",
		"GIT_TERMINAL_PROMPT": "0", "NO_PROXY": "127.0.0.1", "no_proxy": "127.0.0.1",
	} {
		t.Setenv(key, value)
	}
	dir := t.TempDir()
	inRepository := func(env []string, args ...string) ([]byte, error) {
		return commandWithEnv(env, append([]string{"git", "-C", dir}, args...)...)
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "base"},
		{"-c", "user.name=t", "-c", "user.email=t@example.com", "tag", "-a", "release/1.2.3", "-m", "Release 1.2.3"},
		{"remote", "add", "origin", server.URL + "/o/r"},
		{"config", "http." + server.URL + "/.extraheader", "AUTHORIZATION: basic checkout"},
	} {
		if _, err := inRepository(nil, args...); err != nil {
			t.Fatal(err)
		}
	}
	before, err := inRepository(nil, "config", "--list", "--local")
	if err != nil {
		t.Fatal(err)
	}
	dedicated := "basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:dedicated"))
	for _, tt := range []struct{ token, want string }{{"dedicated", dedicated}, {"", "basic checkout"}} {
		mu.Lock()
		received = nil
		mu.Unlock()
		_, err := inRepository(gitTokenEnv(server.URL, tt.token), "push", "origin", "refs/tags/release/1.2.3")
		var exit *exec.ExitError
		if !errors.As(err, &exit) || !strings.Contains(string(exit.Stderr), "403") {
			t.Fatalf("push error = %v", err)
		}
		mu.Lock()
		if len(received) == 0 || slices.ContainsFunc(received, func(got string) bool { return got != tt.want }) {
			t.Errorf("Authorization headers = %q, want only %q", received, tt.want)
		}
		mu.Unlock()
	}
	after, err := inRepository(nil, "config", "--list", "--local")
	if err != nil || string(after) != string(before) {
		t.Errorf("repository configuration = %q, %v, want %q", after, err, before)
	}
}
