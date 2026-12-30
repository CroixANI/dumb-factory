package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git/gittest"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

const (
	configWithCommands    = `{"repo":"o/r","coder":"claude","log_dir":"logs","repository":{"setup_commands":[["npm","ci"]],"checks":[{"name":"test","run":["npm","test"]}],"check_timeout":30}}`
	configWithoutCommands = `{"repo":"o/r","coder":"claude","log_dir":"logs","repository":{"check_timeout":30}}`
)

type commandSourceFixture struct {
	root, checkout, nested, task, bin, calls, gitPath string
}

func newCommandSourceFixture(t *testing.T) commandSourceFixture {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("uses Linux state and cache paths")
	}
	gittest.Isolate(t)
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not available")
	}
	root := t.TempDir()
	f := commandSourceFixture{
		root:     root,
		checkout: filepath.Join(root, "checkout"),
		task:     filepath.Join(root, "worktrees", "issue-7"),
		bin:      filepath.Join(root, "bin"),
		calls:    filepath.Join(root, "calls"),
		gitPath:  gitPath,
	}
	f.nested = filepath.Join(f.checkout, "nested")
	for _, dir := range []string{f.checkout, f.bin} {
		if err := os.Mkdir(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	gittest.Git(t, f.checkout, false, "init", "-q", "-b", "main")
	gittest.Git(t, f.checkout, false, "config", "remote.origin.url", "https://github.com/o/r.git")
	gittest.WriteFile(t, f.checkout, "README.md", "hello\n")
	gittest.CommitAll(t, f.checkout, "initial")
	gittest.Git(t, f.checkout, false, "worktree", "add", "-q", "-b", "nested", f.nested)
	gittest.Git(t, f.checkout, false, "worktree", "add", "-q", "--detach", f.task)
	testcmd.Install(t, filepath.Join(f.bin, "git"), "startup-git")
	testcmd.Install(t, filepath.Join(f.bin, "claude"), "startup-claude")
	return f
}

type commandSourceCase struct {
	name    string
	path    func(f commandSourceFixture, t *testing.T, body string) string
	body    string
	refused bool
}

func writeConfigAt(t *testing.T, path, body string) string {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func commandSourceCases() []commandSourceCase {
	cases := []commandSourceCase{{name: "main checkout with commands", body: configWithCommands, path: func(f commandSourceFixture, t *testing.T, body string) string {
		return writeConfigAt(t, filepath.Join(f.checkout, "config.json"), body)
	}}}
	linked := []struct {
		name string
		path func(f commandSourceFixture, t *testing.T, body string) string
	}{
		{"task worktree", func(f commandSourceFixture, t *testing.T, body string) string {
			return writeConfigAt(t, filepath.Join(f.task, "config.json"), body)
		}},
		{"link to a task worktree", func(f commandSourceFixture, t *testing.T, body string) string {
			target := writeConfigAt(t, filepath.Join(f.task, "config.json"), body)
			link := filepath.Join(f.root, "config.json")
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			return link
		}},
		{"linked worktree inside the main checkout", func(f commandSourceFixture, t *testing.T, body string) string {
			return writeConfigAt(t, filepath.Join(f.nested, "config.json"), body)
		}},
	}
	for _, loc := range linked {
		cases = append(cases,
			commandSourceCase{name: loc.name + " with commands", path: loc.path, body: configWithCommands, refused: true},
			commandSourceCase{name: loc.name + " without commands", path: loc.path, body: configWithoutCommands})
	}
	return cases
}

func (f commandSourceFixture) callLog(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(f.calls)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return string(data)
}

func (f commandSourceFixture) useInProcess(t *testing.T) {
	t.Helper()
	testcmd.Install(t, filepath.Join(f.bin, "gh"), "startup-unexpected")
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(f.checkout); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(wd); err != nil {
			t.Error(err)
		}
	})
	t.Setenv("PATH", f.bin)
	t.Setenv("STARTUP_CALLS", f.calls)
	t.Setenv("STARTUP_GIT", f.gitPath)
	t.Setenv("STARTUP_ROOT", f.checkout)
	t.Setenv("XDG_STATE_HOME", filepath.Join(f.root, "state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(f.root, "cache"))
}

func TestCommandSourceMainCheckoutKeepsStartupCommands(t *testing.T) {
	f := newCommandSourceFixture(t)
	path := writeConfigAt(t, filepath.Join(f.checkout, "config.json"), configWithCommands)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyCommandSource(context.Background(), f.checkout, path, cfg); err != nil {
		t.Fatalf("configuration in the main checkout refused: %v", err)
	}
	want := &config.RepositoryConfig{
		SetupCommands: [][]string{{"npm", "ci"}},
		Checks:        []config.Check{{Name: "test", Run: []string{"npm", "test"}}},
		CheckTimeout:  30,
	}
	if !reflect.DeepEqual(cfg.Repository, want) {
		t.Fatalf("repository = %+v, want %+v", cfg.Repository, want)
	}

	edited := `{"repo":"o/r","coder":"claude","repository":{"setup_commands":[["make","setup"]],"checks":[{"name":"lint","run":["make","lint"]}]}}`
	writeConfigAt(t, path, edited)
	writeConfigAt(t, filepath.Join(f.task, "config.json"), edited)
	gittest.Git(t, f.task, false, "add", "config.json")
	gittest.Git(t, f.task, false, "commit", "-q", "-m", "change commands")
	if !reflect.DeepEqual(cfg.Repository, want) || cfg.Repository.EffectiveCheckTimeout() != 30*time.Second {
		t.Fatalf("repository after edits = %+v, want %+v", cfg.Repository, want)
	}
	if err := verifyCommandSource(context.Background(), f.checkout, path, cfg); err != nil {
		t.Fatalf("configuration in the main checkout refused after edits: %v", err)
	}
}

func TestCommandSourceAtStartup(t *testing.T) {
	for _, tc := range commandSourceCases() {
		t.Run(tc.name, func(t *testing.T) {
			f := newCommandSourceFixture(t)
			testcmd.Install(t, filepath.Join(f.bin, "gh"), "startup-gh")
			cfgPath := tc.path(f, t, tc.body)
			state, cache := t.TempDir(), t.TempDir()
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestStartupHelperProcess$")
			cmd.Dir = f.checkout
			cmd.Env = append(startupGitEnv(f.root),
				"STARTUP_CONFIG="+cfgPath,
				"STARTUP_CALLS="+f.calls,
				"STARTUP_GIT="+f.gitPath,
				"STARTUP_ROOT="+f.checkout,
				"PATH="+f.bin,
				"XDG_STATE_HOME="+state,
				"XDG_CACHE_HOME="+cache,
			)
			out, err := cmd.CombinedOutput()
			calls := f.callLog(t)
			listed := strings.Contains(calls, "git worktree list --porcelain\n")
			if !tc.refused {
				if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != exitOK || strings.Contains(string(out), "refusing configuration") {
					t.Fatalf("exit: %v\n%s", err, out)
				}
				if listed != (tc.body == configWithCommands) || !strings.Contains(calls, "git worktree prune\n") {
					t.Errorf("unexpected startup calls:\n%s", calls)
				}
				return
			}
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != exitFailure {
				t.Fatalf("exit: %v, want %d\n%s", err, exitFailure, out)
			}
			if !strings.Contains(string(out), "refusing configuration") || !strings.Contains(string(out), cfgPath) ||
				!strings.Contains(string(out), "inside linked worktree") {
				t.Errorf("unexpected refusal diagnostic:\n%s", out)
			}
			if !listed || strings.Contains(calls, "worktree prune") || strings.Contains(calls, "gh ") || strings.Contains(calls, "claude") {
				t.Errorf("startup continued after the refusal:\n%s", calls)
			}
			if entries := dirNames(t, cache); len(entries) != 0 {
				t.Errorf("startup created runtime files: %v", entries)
			}
		})
	}
}

func TestCommandSourceAtResume(t *testing.T) {
	for _, tc := range commandSourceCases() {
		t.Run(tc.name, func(t *testing.T) {
			f := newCommandSourceFixture(t)
			cfgPath := tc.path(f, t, tc.body)
			f.useInProcess(t)
			var out bytes.Buffer
			report := &resumeReport{pr: 42, disposition: "failed"}
			err := runResumeCommand(context.Background(), slog.New(slog.NewTextHandler(&out, nil)), cfgPath, report)
			calls := f.callLog(t)
			if tc.refused {
				if !errors.Is(err, config.ErrCommandSourceInLinkedWorktree) || !strings.Contains(err.Error(), cfgPath) ||
					strings.Contains(calls, "gh\n") {
					t.Fatalf("resume = %v, calls:\n%s", err, calls)
				}
				return
			}
			if err == nil || errors.Is(err, config.ErrCommandSourceInLinkedWorktree) || !strings.Contains(err.Error(), "observe PR head") ||
				!strings.Contains(calls, "gh\n") {
				t.Fatalf("resume = %v, want it to reach GitHub, calls:\n%s", err, calls)
			}
		})
	}
}

func TestCommandSourceAtArchive(t *testing.T) {
	errOpened := errors.New("archive session opened")
	for _, tc := range commandSourceCases() {
		t.Run(tc.name, func(t *testing.T) {
			f := newCommandSourceFixture(t)
			cfgPath := tc.path(f, t, tc.body)
			f.useInProcess(t)
			stateRoot := filepath.Join(f.root, "state")
			var out, stderr bytes.Buffer
			env := archiveEnv{
				stateRoot: func() (string, error) { return stateRoot, nil },
				stderr:    &stderr,
				now:       time.Now,
				open: func(ctx context.Context, logger *slog.Logger, cfgPath string, cfg *config.Config, lock *store.RepoLock) (featureArchiveSession, error) {
					session, err := openFeatureArchiveSession(ctx, logger, cfgPath, cfg, lock)
					if err != nil {
						return session, err
					}
					session.close()
					return featureArchiveSession{}, errOpened
				},
			}
			code := runArchiveCommand(context.Background(), slog.New(slog.NewTextHandler(&out, nil)), cfgPath, archiveRequest{feature: 7}, env)
			if code != exitFailure || !strings.Contains(out.String(), "Feature archive could not start") {
				t.Fatalf("exit = %d, output = %s", code, &out)
			}
			opened := strings.Contains(out.String(), errOpened.Error())
			if tc.refused {
				if opened || !strings.Contains(out.String(), "inside linked worktree") || !strings.Contains(out.String(), cfgPath) {
					t.Fatalf("archive was not refused: %s", &out)
				}
				if _, err := os.Stat(filepath.Join(f.root, "cache")); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("archive created runtime files after the refusal: %v", err)
				}
			} else if !opened {
				t.Fatalf("archive session did not open: %s", &out)
			}
			if strings.Contains(f.callLog(t), "gh\n") {
				t.Errorf("archive reached GitHub: %s", f.callLog(t))
			}
		})
	}
}
