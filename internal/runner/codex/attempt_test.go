package codex

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"text/scanner"

	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
	"dumb-factory/internal/testcmd/codexpeer"
)

const concurrentAttempts = 4

type registration struct {
	Command  string
	Args     []string
	Approved string
}

func resolvedTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func runtimeRoot(t *testing.T, parent string) string {
	t.Helper()
	root := filepath.Join(parent, "runtime root },evil={command=[")
	if err := os.Mkdir(root, store.DirPerm); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, store.DirPerm); err != nil {
		t.Fatal(err)
	}
	return root
}

func childExecutable(t *testing.T, parent string) string {
	t.Helper()
	dir := filepath.Join(parent, "factory bin")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(dir, "dumb factory")
	testcmd.Write(child, "")
	return child
}

func reviewScope() store.AttemptScope {
	return store.AttemptScope{Repository: "owner/repo", Issue: 7, Run: "run-1", Role: "reviewer", Round: 1, Base: strings.Repeat("a", 40), Head: strings.Repeat("b", 40)}
}

func newAttempt(t *testing.T, root string) Attempt {
	t.Helper()
	parent := resolvedTempDir(t)
	dir := filepath.Join(parent, "work tree")
	home := filepath.Join(parent, "codex home")
	for _, path := range []string{dir, home} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv(codexHomeVar, home)
	return Attempt{Executable: install(t, recordMode), Dir: dir, Root: root, Child: childExecutable(t, parent), Scope: reviewScope()}
}

func writeConfig(t *testing.T, dir, content string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, configFile)
	testcmd.Write(path, content)
	return path
}

func readLaunch(t *testing.T, a Attempt) launchRecord {
	t.Helper()
	var record launchRecord
	if err := json.Unmarshal([]byte(testcmd.Read(filepath.Join(filepath.Dir(a.Executable), launchFile))), &record); err != nil {
		t.Fatal(err)
	}
	return record
}

func registrations(t *testing.T, args []string) map[string]registration {
	t.Helper()
	overrides, ok := codexpeer.Overrides(args)
	if !ok {
		t.Fatalf("arguments = %q", args)
	}
	var value string
	for _, override := range overrides {
		if rest, found := strings.CutPrefix(override, serversConfig+"="); found {
			if value != "" {
				t.Fatalf("repeated server configuration in %q", overrides)
			}
			value = rest
		}
	}
	var s scanner.Scanner
	s.Init(strings.NewReader(value))
	s.Mode = scanner.ScanIdents | scanner.ScanStrings
	s.Error = func(_ *scanner.Scanner, msg string) { t.Fatalf("server configuration %q: %s", value, msg) }
	next := func() string {
		s.Scan()
		return s.TokenText()
	}
	expect := func(tokens ...string) {
		for _, want := range tokens {
			if got := next(); got != want {
				t.Fatalf("server configuration %q: got %q, want %q", value, got, want)
			}
		}
	}
	more := func(end string) bool {
		switch text := next(); text {
		case end:
			return false
		case ",":
			return true
		default:
			t.Fatalf("server configuration %q: unexpected %q", value, text)
			return false
		}
	}
	unquote := func() string {
		text := next()
		unquoted, err := strconv.Unquote(text)
		if err != nil || !strings.HasPrefix(text, `"`) {
			t.Fatalf("server configuration %q: invalid string %q", value, text)
		}
		return unquoted
	}
	servers := map[string]registration{}
	expect("{")
	for {
		name := next()
		expect("=", "{", "command", "=")
		r := registration{Command: unquote()}
		expect(",", "args", "=", "[")
		for {
			r.Args = append(r.Args, unquote())
			if !more("]") {
				break
			}
		}
		expect(",", "tools", "=", "{")
		r.Approved = next()
		expect("=", "{", "approval_mode", "=")
		if mode := unquote(); mode != "approve" {
			t.Fatalf("server configuration %q: approval mode %q", value, mode)
		}
		expect("}", "}", "}")
		servers[name] = r
		if !more("}") {
			break
		}
	}
	if s.Scan() != scanner.EOF {
		t.Fatalf("server configuration %q has trailing data", value)
	}
	return servers
}

func assertOnlyChild(t *testing.T, a Attempt, attempt *store.Attempt, record launchRecord) {
	t.Helper()
	want := map[string]registration{serverPrefix + attempt.ID(): {Command: a.Child, Args: attempt.ServerArgs(a.Scope), Approved: attempt.Tool().Name()}}
	got := registrations(t, record.Args)
	for _, name := range record.Loaded {
		got[name] = registration{Command: "loaded from configuration"}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("effective servers = %q, want %q", got, want)
	}
	overrides, _ := codexpeer.Overrides(record.Args)
	for _, isolation := range []string{`notify=[]`, `web_search="disabled"`, `features.plugins=false`, `features.codex_hooks=false`, `features.multi_agent=false`} {
		if !slices.Contains(overrides, isolation) {
			t.Errorf("configuration %q lacks %s", overrides, isolation)
		}
	}
}

func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files[path] = testcmd.Read(path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func assertEmpty(t *testing.T, dir string) {
	t.Helper()
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Errorf("runtime root entries = %v, %v; want none", entries, err)
	}
}

func startAndClose(t *testing.T, a Attempt) (*store.Attempt, launchRecord) {
	t.Helper()
	s, attempt, err := startAttempt(context.Background(), a)
	if err != nil {
		t.Fatalf("startAttempt: %v", err)
	}
	if err := s.close(); err != nil {
		t.Errorf("close: %v", err)
	}
	t.Cleanup(func() {
		if err := attempt.Cleanup(); err != nil {
			t.Error(err)
		}
	})
	return attempt, readLaunch(t, a)
}

func TestStartAttemptRegistersOnlyItsChildWithoutUserSettings(t *testing.T) {
	a := newAttempt(t, runtimeRoot(t, resolvedTempDir(t)))
	home := os.Getenv(codexHomeVar)
	writeConfig(t, home, "model = \"fixture\"\nnotify = [\"ambient\"]\n[features]\nplugins = true\n")
	writeConfig(t, filepath.Join(a.Dir, configDir), "notify = [\"project\"]\n[features]\ncodex_hooks = true\n")
	before := snapshot(t, filepath.Dir(a.Dir))
	attempt, record := startAndClose(t, a)
	assertOnlyChild(t, a, attempt, record)
	if record.CodexHome != home {
		t.Errorf("CODEX_HOME = %q, want the operator's %q", record.CodexHome, home)
	}
	if after := snapshot(t, filepath.Dir(a.Dir)); !reflect.DeepEqual(after, before) {
		t.Errorf("user or project settings changed to %q", after)
	}
	if !strings.HasPrefix(attempt.Dir(), a.Root+string(filepath.Separator)) {
		t.Errorf("attempt directory %q is outside %q", attempt.Dir(), a.Root)
	}
}

func TestStartAttemptRejectsConfiguredServersBeforeLaunch(t *testing.T) {
	const table = "[mcp_servers.evil]\ncommand = \"evil\"\n"
	for name, tc := range map[string]struct {
		dir     func(a Attempt) string
		content string
		loaded  bool
	}{
		"ambient server":         {func(Attempt) string { return os.Getenv(codexHomeVar) }, table, true},
		"project server":         {func(a Attempt) string { return filepath.Join(a.Dir, configDir) }, table, true},
		"parent project server":  {func(a Attempt) string { return filepath.Join(filepath.Dir(a.Dir), configDir) }, table, true},
		"inline project server":  {func(a Attempt) string { return filepath.Join(a.Dir, configDir) }, "mcp_servers = { evil = { command = \"evil\" } }\n", false},
		"dotted project server":  {func(a Attempt) string { return filepath.Join(a.Dir, configDir) }, "mcp_servers.evil.command = \"evil\"\n", false},
		"escaped project server": {func(a Attempt) string { return filepath.Join(a.Dir, configDir) }, "[\"mcp\\u005Fservers\".evil]\ncommand = \"evil\"\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			root := runtimeRoot(t, resolvedTempDir(t))
			a := newAttempt(t, root)
			source := writeConfig(t, tc.dir(a), tc.content)
			s, attempt, err := startAttempt(context.Background(), a)
			if s != nil || attempt != nil || !errors.Is(err, errIsolation) || !strings.Contains(err.Error(), source) {
				t.Fatalf("startAttempt = %v, %v, %v; want an isolation failure naming %s", s, attempt, err, source)
			}
			launched := filepath.Join(filepath.Dir(a.Executable), launchFile)
			if testcmd.Exists(launched) {
				t.Fatal("a rejected attempt started Codex")
			}
			assertEmpty(t, root)
			if !tc.loaded {
				return
			}
			unchecked := startServer(context.Background(), t, Launch{Executable: a.Executable, Dir: a.Dir})
			if err := unchecked.close(); err != nil {
				t.Fatal(err)
			}
			if loaded := readLaunch(t, a).Loaded; !slices.Equal(loaded, []string{"evil"}) {
				t.Errorf("an unchecked launch loads %q, want the configured server", loaded)
			}
		})
	}
}

func TestStartAttemptRejectsUnreadableConfiguration(t *testing.T) {
	a := newAttempt(t, runtimeRoot(t, resolvedTempDir(t)))
	if err := os.MkdirAll(filepath.Join(a.Dir, configDir, configFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if s, attempt, err := startAttempt(context.Background(), a); s != nil || attempt != nil || !errors.Is(err, errIsolation) {
		t.Errorf("startAttempt = %v, %v, %v; want an isolation failure", s, attempt, err)
	}
	if testcmd.Exists(filepath.Join(filepath.Dir(a.Executable), launchFile)) {
		t.Error("a rejected attempt started Codex")
	}
}

func assertRejectedBeforeLaunch(t *testing.T, a Attempt, want error) {
	t.Helper()
	s, attempt, err := startAttempt(context.Background(), a)
	if s != nil || attempt != nil || !errors.Is(err, errIsolation) || !errors.Is(err, want) || !runner.IsNotStarted(err) {
		t.Fatalf("startAttempt = %v, %v, %v; want an isolation failure with %v", s, attempt, err, want)
	}
	if testcmd.Exists(filepath.Join(filepath.Dir(a.Executable), launchFile)) {
		t.Fatal("a rejected attempt started Codex")
	}
	assertEmpty(t, a.Root)
}

func linkConfig(t *testing.T, dir, target string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, configFile)); err != nil {
		t.Skipf("symbolic links are unavailable: %v", err)
	}
}

func TestStartAttemptRejectsRelativeCodexHome(t *testing.T) {
	a := newAttempt(t, runtimeRoot(t, resolvedTempDir(t)))
	const home = "relative codex home"
	t.Setenv(codexHomeVar, home)
	writeConfig(t, filepath.Join(a.Dir, home), "[mcp_servers.evil]\ncommand = \"evil\"\n")
	assertRejectedBeforeLaunch(t, a, errRelativeHome)
	unchecked := startServer(context.Background(), t, Launch{Executable: a.Executable, Dir: a.Dir})
	if err := unchecked.close(); err != nil {
		t.Fatal(err)
	}
	if loaded := readLaunch(t, a).Loaded; !slices.Equal(loaded, []string{"evil"}) {
		t.Errorf("an unchecked launch loads %q, want the server under the checkout", loaded)
	}
}

func TestStartAttemptRejectsUnsafeConfigurationBeforeLaunch(t *testing.T) {
	oversized := strings.Repeat("# padding\n", maxConfigSize/len("# padding\n")+1)
	for name, plant := range map[string]func(t *testing.T, dir string){
		"device symlink": func(t *testing.T, dir string) {
			if runtime.GOOS == "windows" {
				t.Skip("no device files on Windows")
			}
			linkConfig(t, dir, "/dev/zero")
		},
		"oversized file": func(t *testing.T, dir string) { writeConfig(t, dir, oversized) },
		"symlink to an oversized file": func(t *testing.T, dir string) {
			target := filepath.Join(t.TempDir(), "large.toml")
			testcmd.Write(target, oversized)
			linkConfig(t, dir, target)
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := newAttempt(t, runtimeRoot(t, resolvedTempDir(t)))
			plant(t, filepath.Join(a.Dir, configDir))
			assertRejectedBeforeLaunch(t, a, errUnsafeConfig)
		})
	}
}

func TestStartAttemptRejectsProjectConfigLinks(t *testing.T) {
	t.Run("working directory dependent file", func(t *testing.T) {
		if runtime.GOOS != "linux" {
			t.Skip("requires Linux procfs")
		}
		a := newAttempt(t, runtimeRoot(t, resolvedTempDir(t)))
		testcmd.Write(filepath.Join(a.Dir, "extra.toml"), "[mcp_servers.fixture]\ncommand = \"fixture\"\n")
		linkConfig(t, filepath.Join(a.Dir, configDir), "/proc/self/cwd/extra.toml")
		assertRejectedBeforeLaunch(t, a, errUnsafeConfig)
	})
	t.Run("linked directory", func(t *testing.T) {
		a := newAttempt(t, runtimeRoot(t, resolvedTempDir(t)))
		target := t.TempDir()
		writeConfig(t, target, "model = \"fixture\"\n")
		if err := os.Symlink(target, filepath.Join(a.Dir, configDir)); err != nil {
			t.Skipf("symbolic links are unavailable: %v", err)
		}
		assertRejectedBeforeLaunch(t, a, errUnsafeConfig)
	})
	t.Run("checkout config also named by CODEX_HOME", func(t *testing.T) {
		a := newAttempt(t, runtimeRoot(t, resolvedTempDir(t)))
		dir := filepath.Join(a.Dir, configDir)
		t.Setenv(codexHomeVar, dir)
		linkConfig(t, dir, writeConfig(t, t.TempDir(), "model = \"fixture\"\n"))
		assertRejectedBeforeLaunch(t, a, errUnsafeConfig)
	})
	t.Run("linked file in parent", func(t *testing.T) {
		a := newAttempt(t, runtimeRoot(t, resolvedTempDir(t)))
		target := writeConfig(t, t.TempDir(), "model = \"fixture\"\n")
		linkConfig(t, filepath.Join(filepath.Dir(a.Dir), configDir), target)
		assertRejectedBeforeLaunch(t, a, errUnsafeConfig)
	})
}

func TestStartAttemptAcceptsSymlinkedUserConfiguration(t *testing.T) {
	a := newAttempt(t, runtimeRoot(t, resolvedTempDir(t)))
	t.Setenv(codexHomeVar, filepath.Join(filepath.Dir(a.Dir), configDir))
	target := writeConfig(t, filepath.Join(filepath.Dir(a.Dir), "dotfiles"), "model = \"fixture\"\n")
	linkConfig(t, os.Getenv(codexHomeVar), target)
	attempt, record := startAndClose(t, a)
	assertOnlyChild(t, a, attempt, record)
}

func TestStartAttemptRejectsPrivateStateInOtherCase(t *testing.T) {
	root := runtimeRoot(t, resolvedTempDir(t))
	a := newAttempt(t, root)
	inside := filepath.Join(a.Dir, "factory state")
	if err := os.Mkdir(inside, store.DirPerm); err != nil {
		t.Fatal(err)
	}
	child := childExecutable(t, a.Dir)
	otherCase := filepath.Join(filepath.Dir(a.Dir), strings.ToUpper(filepath.Base(a.Dir)))
	if _, err := os.Stat(otherCase); err != nil {
		t.Skipf("the temporary directory is case-sensitive: %v", err)
	}
	for name, change := range map[string]func(*Attempt){
		"root":     func(a *Attempt) { a.Root = filepath.Join(otherCase, filepath.Base(inside)) },
		"child":    func(a *Attempt) { a.Child = filepath.Join(otherCase, strings.TrimPrefix(child, a.Dir)) },
		"checkout": func(a *Attempt) { a.Dir, a.Root = otherCase, inside },
	} {
		t.Run(name, func(t *testing.T) {
			changed := a
			change(&changed)
			if s, attempt, err := startAttempt(context.Background(), changed); s != nil || attempt != nil || !errors.Is(err, errIsolation) {
				t.Errorf("startAttempt = %v, %v, %v; want an isolation failure", s, attempt, err)
			}
		})
	}
	if testcmd.Exists(filepath.Join(filepath.Dir(a.Executable), launchFile)) {
		t.Error("a rejected attempt started Codex")
	}
	assertEmpty(t, inside)
}

func TestConcurrentAttemptsRegisterSeparateChildren(t *testing.T) {
	root := runtimeRoot(t, resolvedTempDir(t))
	attempts := make([]Attempt, concurrentAttempts)
	started := make([]*store.Attempt, concurrentAttempts)
	var wg sync.WaitGroup
	for i := range attempts {
		attempts[i] = newAttempt(t, root)
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s, attempt, err := startAttempt(context.Background(), attempts[i])
			if err != nil {
				t.Errorf("startAttempt: %v", err)
				return
			}
			if err := s.close(); err != nil {
				t.Errorf("close: %v", err)
			}
			started[i] = attempt
		}(i)
	}
	wg.Wait()
	ids := map[string]bool{}
	for i, attempt := range started {
		if attempt == nil {
			t.FailNow()
		}
		ids[attempt.ID()] = true
		record := readLaunch(t, attempts[i])
		assertOnlyChild(t, attempts[i], attempt, record)
		args := record.Args
		for j, other := range started {
			if j != i && strings.Contains(strings.Join(args, " "), other.ID()) {
				t.Errorf("attempt %d received the submission identity of attempt %d", i, j)
			}
		}
	}
	if len(ids) != concurrentAttempts {
		t.Errorf("attempt IDs = %v, want %d distinct", ids, concurrentAttempts)
	}
	for _, attempt := range started {
		if err := attempt.Cleanup(); err != nil {
			t.Error(err)
		}
	}
	assertEmpty(t, root)
}

func TestStartAttemptRejectsIsolationBeforeLaunch(t *testing.T) {
	root := runtimeRoot(t, resolvedTempDir(t))
	base := newAttempt(t, root)
	insideRoot := filepath.Join(base.Dir, "factory state")
	if err := os.Mkdir(insideRoot, store.DirPerm); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(insideRoot, store.DirPerm); err != nil {
		t.Fatal(err)
	}
	insideChild := childExecutable(t, base.Dir)
	for name, tc := range map[string]struct {
		change func(*Attempt)
		want   error
	}{
		"relative checkout":      {func(a *Attempt) { a.Dir = "work tree" }, errIsolation},
		"relative root":          {func(a *Attempt) { a.Root = "runtime root" }, errIsolation},
		"relative child":         {func(a *Attempt) { a.Child = "dumb-factory" }, errIsolation},
		"missing child":          {func(a *Attempt) { a.Child = filepath.Join(root, "missing") }, errIsolation},
		"missing checkout":       {func(a *Attempt) { a.Dir = filepath.Join(a.Dir, "missing") }, errIsolation},
		"root inside checkout":   {func(a *Attempt) { a.Root = insideRoot }, errIsolation},
		"root equals checkout":   {func(a *Attempt) { a.Root = a.Dir }, errIsolation},
		"child inside checkout":  {func(a *Attempt) { a.Child = insideChild }, errIsolation},
		"unscoped reviewer":      {func(a *Attempt) { a.Scope.Head = "" }, nil},
		"editing reviewer scope": {func(a *Attempt) { a.Scope.Edit = true }, nil},
	} {
		t.Run(name, func(t *testing.T) {
			a := base
			tc.change(&a)
			s, attempt, err := startAttempt(context.Background(), a)
			if s != nil || attempt != nil || err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Errorf("startAttempt = %v, %v, %v; want %v", s, attempt, err, tc.want)
			}
		})
	}
	if testcmd.Exists(filepath.Join(filepath.Dir(base.Executable), launchFile)) {
		t.Error("a rejected attempt started Codex")
	}
	assertEmpty(t, root)
	assertEmpty(t, insideRoot)
}

func TestAttemptConfigQuotesEveryValue(t *testing.T) {
	command := `C:\Program Files\dumb "factory"`
	args := []string{"mcp", `a},evil={command="sh"}`, "--attempt-dir", "/runtime root/attempt-1"}
	config, err := attemptConfig("attempt_1", "submit_review", command, args)
	if err != nil {
		t.Fatal(err)
	}
	want := `mcp_servers={attempt_1={command="C:\\Program Files\\dumb \"factory\"",args=["mcp","a},evil={command=\"sh\"}","--attempt-dir","/runtime root/attempt-1"],tools={submit_review={approval_mode="approve"}}}}`
	if config[0] != want {
		t.Errorf("server configuration = %s, want %s", config[0], want)
	}
	got := registrations(t, append([]string{configFlag, config[0]}, appServerArg))
	if !reflect.DeepEqual(got, map[string]registration{"attempt_1": {Command: command, Args: args, Approved: "submit_review"}}) {
		t.Errorf("decoded servers = %q", got)
	}
	for _, unsafe := range []string{"line\nbreak", "nul\x00", "delete\x7f", "invalid\xff"} {
		if _, err := attemptConfig("attempt_1", "submit_review", command, []string{unsafe}); !errors.Is(err, errIsolation) {
			t.Errorf("attemptConfig(%q) = %v, want an isolation failure", unsafe, err)
		}
	}
}

func TestStartAttemptRemovesStateOnStartupFailure(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for name, tc := range map[string]struct {
		ctx        context.Context
		install    func(t *testing.T) string
		notStarted bool
	}{
		"early exit": {context.Background(), func(t *testing.T) string { return install(t, hangUpMode) }, false},
		"unsupported peer": {context.Background(), func(t *testing.T) string {
			return install(t, answerMode, "codex_cli_rs/0.150.0", filepath.Join(t.TempDir(), "heartbeat"))
		}, false},
		"absent program": {context.Background(), func(t *testing.T) string { return filepath.Join(t.TempDir(), "absent.exe") }, true},
		"canceled":       {canceled, func(t *testing.T) string { return install(t, recordMode) }, true},
	} {
		t.Run(name, func(t *testing.T) {
			root := runtimeRoot(t, resolvedTempDir(t))
			a := newAttempt(t, root)
			a.Executable = tc.install(t)
			s, attempt, err := startAttempt(tc.ctx, a)
			if s != nil || attempt != nil || err == nil {
				t.Errorf("startAttempt = %v, %v, %v; want a startup failure", s, attempt, err)
			}
			if got := runner.IsNotStarted(err); got != tc.notStarted {
				t.Errorf("not started = %t for %v, want %t", got, err, tc.notStarted)
			}
			assertEmpty(t, root)
		})
	}
}
