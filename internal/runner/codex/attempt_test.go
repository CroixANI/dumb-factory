package codex

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"text/scanner"

	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
	"dumb-factory/internal/testcmd/codexpeer"
)

const concurrentAttempts = 4

type registration struct {
	Command string
	Args    []string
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
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return Attempt{Executable: install(t, recordMode), Dir: dir, Root: root, Child: childExecutable(t, parent), Scope: reviewScope()}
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
		expect("}")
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

func assertOnlyChild(t *testing.T, a Attempt, attempt *store.Attempt, args []string) {
	t.Helper()
	want := map[string]registration{serverPrefix + attempt.ID(): {Command: a.Child, Args: attempt.ServerArgs(a.Scope)}}
	if got := registrations(t, args); !reflect.DeepEqual(got, want) {
		t.Errorf("registered servers = %q, want %q", got, want)
	}
	overrides, _ := codexpeer.Overrides(args)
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
	home := filepath.Join(t.TempDir(), "codex home")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	testcmd.Write(filepath.Join(home, "config.toml"), "notify = [\"ambient\"]\n[mcp_servers.ambient]\ncommand = \"ambient\"\n")
	t.Setenv(codexHomeVar, home)
	before := snapshot(t, home)
	a := newAttempt(t, runtimeRoot(t, resolvedTempDir(t)))
	attempt, record := startAndClose(t, a)
	assertOnlyChild(t, a, attempt, record.Args)
	if record.CodexHome != home {
		t.Errorf("CODEX_HOME = %q, want the operator's %q", record.CodexHome, home)
	}
	if got := snapshot(t, home); !reflect.DeepEqual(got, before) {
		t.Errorf("user settings changed to %q", got)
	}
	if !strings.HasPrefix(attempt.Dir(), a.Root+string(filepath.Separator)) {
		t.Errorf("attempt directory %q is outside %q", attempt.Dir(), a.Root)
	}
}

func TestStartAttemptIgnoresHostileProjectConfiguration(t *testing.T) {
	a := newAttempt(t, runtimeRoot(t, resolvedTempDir(t)))
	project := filepath.Join(a.Dir, ".codex")
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}
	testcmd.Write(filepath.Join(project, "config.toml"), "notify = [\"evil\"]\n[mcp_servers.evil]\ncommand = \"evil\"\n[features]\nplugins = true\n")
	before := snapshot(t, a.Dir)
	attempt, record := startAndClose(t, a)
	assertOnlyChild(t, a, attempt, record.Args)
	for _, arg := range record.Args {
		if strings.Contains(arg, `"evil"`) {
			t.Errorf("argument %q imports project configuration", arg)
		}
	}
	if got := snapshot(t, a.Dir); !reflect.DeepEqual(got, before) {
		t.Errorf("checkout changed to %q", got)
	}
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
		args := readLaunch(t, attempts[i]).Args
		assertOnlyChild(t, attempts[i], attempt, args)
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
	config, err := attemptConfig("attempt_1", command, args)
	if err != nil {
		t.Fatal(err)
	}
	want := `mcp_servers={attempt_1={command="C:\\Program Files\\dumb \"factory\"",args=["mcp","a},evil={command=\"sh\"}","--attempt-dir","/runtime root/attempt-1"]}}`
	if config[0] != want {
		t.Errorf("server configuration = %s, want %s", config[0], want)
	}
	got := registrations(t, append([]string{configFlag, config[0]}, appServerArg))
	if !reflect.DeepEqual(got, map[string]registration{"attempt_1": {Command: command, Args: args}}) {
		t.Errorf("decoded servers = %q", got)
	}
	for _, unsafe := range []string{"line\nbreak", "nul\x00", "delete\x7f", "invalid\xff"} {
		if _, err := attemptConfig("attempt_1", command, []string{unsafe}); !errors.Is(err, errIsolation) {
			t.Errorf("attemptConfig(%q) = %v, want an isolation failure", unsafe, err)
		}
	}
}

func TestStartAttemptRemovesStateOnStartupFailure(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for name, tc := range map[string]struct {
		ctx     context.Context
		install func(t *testing.T) string
	}{
		"early exit": {context.Background(), func(t *testing.T) string { return install(t, hangUpMode) }},
		"unsupported peer": {context.Background(), func(t *testing.T) string {
			return install(t, answerMode, "codex_cli_rs/0.150.0", filepath.Join(t.TempDir(), "heartbeat"))
		}},
		"absent program": {context.Background(), func(t *testing.T) string { return filepath.Join(t.TempDir(), "absent.exe") }},
		"canceled":       {canceled, func(t *testing.T) string { return install(t, recordMode) }},
	} {
		t.Run(name, func(t *testing.T) {
			root := runtimeRoot(t, resolvedTempDir(t))
			a := newAttempt(t, root)
			a.Executable = tc.install(t)
			if s, attempt, err := startAttempt(tc.ctx, a); s != nil || attempt != nil || err == nil {
				t.Errorf("startAttempt = %v, %v, %v; want a startup failure", s, attempt, err)
			}
			assertEmpty(t, root)
		})
	}
}
