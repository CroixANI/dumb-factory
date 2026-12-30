package main

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"dumb-factory/internal/testcmd"
	"dumb-factory/internal/testnet"
)

const appRejection = " ! [remote rejected] release/1.2.3 -> release/1.2.3 (refusing to allow a GitHub App to create or update workflow `.github/workflows/ci.yml` without `workflows` permission)\n"

var inheritedTracing = map[string]string{
	"GIT_TRACE": "1", "GIT_TRACE_CURL": "1", "GIT_TRACE_REDACT": "0", "GIT_TRACE2_EVENT": "1", "GIT_TRACE2_CONFIG_PARAMS": "*",
	"GIT_TRACE2_ENV_VARS": "GH_TOKEN,GIT_CONFIG_VALUE_1", "GIT_CURL_VERBOSE": "1", "GH_DEBUG": "api", "DEBUG": "1",
}

func TestMain(m *testing.M) {
	testcmd.Dispatch(func(c testcmd.Command) int {
		if c.Mode != "trace" {
			return 2
		}
		for _, entry := range os.Environ() {
			if strings.HasPrefix(entry, "GIT_") || strings.HasPrefix(entry, "GH_") || strings.HasPrefix(entry, "DEBUG=") {
				_, err := fmt.Fprintln(os.Stderr, entry)
				testcmd.Must(err)
			}
		}
		return 1
	})
	os.Exit(m.Run())
}

func traceInheritedVariables(t *testing.T) {
	for key, value := range inheritedTracing {
		t.Setenv(key, value)
	}
}

func clearGitEnvironment(t *testing.T) {
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(strings.ToUpper(key), "GIT_") {
			t.Setenv(key, "")
			testcmd.Must(os.Unsetenv(key))
		}
	}
}

func syntheticToken(t *testing.T) string {
	random := make([]byte, 16)
	if _, err := rand.Read(random); err != nil {
		t.Fatal(err)
	}
	return "synthetic-" + hex.EncodeToString(random)
}

func assertHidden(t *testing.T, output []byte, token string) {
	t.Helper()
	encoded := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	for _, secret := range []string{token, encoded} {
		if bytes.Contains(output, []byte(secret)) {
			t.Errorf("output contains %q: %q", secret, output)
		}
	}
}

func TestDedicatedTokenReachesOnlyRestrictedWrites(t *testing.T) {
	encoded := base64.StdEncoding.EncodeToString([]byte("x-access-token:dedicated"))
	gitEnv := credentials{
		env: []string{
			"GIT_CONFIG_COUNT=2",
			"GIT_CONFIG_KEY_0=http.https://github.com/.extraheader", "GIT_CONFIG_VALUE_0=",
			"GIT_CONFIG_KEY_1=http.https://github.com/.extraheader", "GIT_CONFIG_VALUE_1=AUTHORIZATION: basic " + encoded,
		},
		secrets: []string{"dedicated", encoded},
	}
	ghEnv := credentials{env: []string{"GH_TOKEN=dedicated"}, secrets: []string{"dedicated"}}
	const (
		push    = "git push origin"
		create  = "gh release create"
		publish = "gh api repos/{owner}/{repo}/releases/42"
	)
	for _, tt := range []struct {
		name, event, token string
		want               map[string]credentials
	}{
		{"milestone without secret", "milestone", "", map[string]credentials{push: {}, create: {}, publish: {}}},
		{"milestone with secret", "milestone", "dedicated", map[string]credentials{push: gitEnv, create: ghEnv, publish: ghEnv}},
		{"existing tag without secret", "push", "", map[string]credentials{create: {}, publish: {}}},
		{"existing tag with secret", "push", "dedicated", map[string]credentials{create: ghEnv, publish: ghEnv}},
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
			if !reflect.DeepEqual(f.credentialed, tt.want) {
				t.Errorf("credentials = %q, want %q", f.credentialed, tt.want)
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

func TestCredentialedCommandsHideTheToken(t *testing.T) {
	const token = "synthetic-token"
	fake := testcmd.Install(t, filepath.Join(t.TempDir(), "trace"), "trace")
	traceInheritedVariables(t)
	for name, c := range map[string]credentials{"git": gitCredentials(gitHubServer, token), "gh": ghCredentials(token)} {
		t.Run(name, func(t *testing.T) {
			var output bytes.Buffer
			_, err := runCommand(&output, c, fake, "push")
			var exit *exec.ExitError
			if !errors.As(err, &exit) || !bytes.Equal(exit.Stderr, output.Bytes()) {
				t.Fatalf("error = %v, captured %q, logged %q", err, exit, output.Bytes())
			}
			assertHidden(t, output.Bytes(), token)
			if !bytes.Contains(output.Bytes(), []byte("***")) {
				t.Errorf("the command did not receive the credentials: %q", output.Bytes())
			}
			lines := strings.Split(output.String(), "\n")
			for key, value := range inheritedTracing {
				if slices.Contains(lines, key+"="+value) {
					t.Errorf("the command inherited %s=%s", key, value)
				}
			}
			for _, disabled := range []string{"GIT_TRACE2=0", "GIT_TRACE2_EVENT=0", "GIT_TRACE2_PERF=0"} {
				if !slices.Contains(lines, disabled) {
					t.Errorf("the command environment lacks %s", disabled)
				}
			}
		})
	}
}

func TestDedicatedTokenReplacesCheckoutCredentials(t *testing.T) {
	callerConfig := os.Getenv("GIT_CONFIG")
	if callerConfig == "" {
		callerConfig = filepath.Join(t.TempDir(), "config")
		testcmd.Must(os.WriteFile(callerConfig, []byte("[user]\n\tname = caller\n"), 0o600))
		t.Setenv("GIT_CONFIG", callerConfig)
	}
	callerBefore, callerReadErr := os.ReadFile(callerConfig)
	clearGitEnvironment(t)
	testnet.RequireLoopback(t)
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
		"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1", "GIT_TERMINAL_PROMPT": "0",
		"NO_PROXY": "127.0.0.1", "no_proxy": "127.0.0.1",
	} {
		t.Setenv(key, value)
	}
	dir := t.TempDir()
	inRepository := func(c credentials, args ...string) ([]byte, error) {
		return commandWithCredentials(c, append([]string{"git", "-C", dir}, args...)...)
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "base"},
		{"-c", "user.name=t", "-c", "user.email=t@example.com", "tag", "-a", "release/1.2.3", "-m", "Release 1.2.3"},
		{"remote", "add", "origin", server.URL + "/o/r"},
		{"config", "http." + server.URL + "/.extraheader", "AUTHORIZATION: basic checkout"},
	} {
		if _, err := inRepository(credentials{}, args...); err != nil {
			t.Fatal(err)
		}
	}
	before, err := inRepository(credentials{}, "config", "--list", "--local")
	if err != nil {
		t.Fatal(err)
	}
	token := syntheticToken(t)
	dedicated := "basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token))
	for _, tt := range []struct{ name, token, want string }{{"dedicated token", token, dedicated}, {"checkout token", "", "basic checkout"}} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.token != "" {
				traceInheritedVariables(t)
			}
			mu.Lock()
			received = nil
			mu.Unlock()
			var output bytes.Buffer
			_, err := runCommand(&output, gitCredentials(server.URL, tt.token), "git", "-C", dir, "push", "origin", "refs/tags/release/1.2.3")
			var exit *exec.ExitError
			if !errors.As(err, &exit) || !strings.Contains(string(exit.Stderr), "403") {
				t.Fatalf("push error = %v", err)
			}
			assertHidden(t, output.Bytes(), token)
			mu.Lock()
			if len(received) == 0 || slices.ContainsFunc(received, func(got string) bool { return got != tt.want }) {
				t.Errorf("Authorization headers = %q, want only %q", received, tt.want)
			}
			mu.Unlock()
		})
	}
	after, err := inRepository(credentials{}, "config", "--list", "--local")
	if err != nil || string(after) != string(before) {
		t.Errorf("repository configuration = %q, %v, want %q", after, err, before)
	}
	callerAfter, err := os.ReadFile(callerConfig)
	if !bytes.Equal(callerAfter, callerBefore) || (err == nil) != (callerReadErr == nil) {
		t.Errorf("caller configuration %s = %q, %v, want %q, %v", callerConfig, callerAfter, err, callerBefore, callerReadErr)
	}
}
