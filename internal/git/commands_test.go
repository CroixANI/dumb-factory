package git

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/testcmd"
)

func installGitWrapper(t *testing.T, mode string, data ...string) {
	t.Helper()
	if runtime.GOOS == "windows" && strings.HasPrefix(mode, "interrupt-") {
		t.Skip("sending os.Interrupt to another process requires Unix")
	}
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("Git unavailable")
	}
	dir := t.TempDir()
	testcmd.Install(t, filepath.Join(dir, "git"), mode, data...)
	t.Setenv("DUMB_FACTORY_TEST_REAL_GIT", gitPath)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func interruptParent() {
	parent, err := os.FindProcess(os.Getppid())
	testcmd.Must(err)
	testcmd.Must(parent.Signal(os.Interrupt))
	time.Sleep(time.Minute)
}

func injectedFailure(code int) int {
	fmt.Fprintln(os.Stderr, "fatal: injected")
	return code
}

func runGitFixture(c testcmd.Command) int {
	if c.Arg(0) == "hold-pipes" {
		time.Sleep(8 * time.Second)
		return 0
	}
	gitPath := os.Getenv("DUMB_FACTORY_TEST_REAL_GIT")
	run := func() int { return testcmd.Run(gitPath, c.Args...) }
	if c.Mode == "legacy-implementation-git" {
		if slices.Contains(c.Args, "--no-lazy-fetch") {
			return injectedFailure(129)
		}
		if slices.Contains(c.Args, "--no-optional-locks") {
			protocols, set := os.LookupEnv("GIT_ALLOW_PROTOCOL")
			if !set || protocols != "" || os.Getenv("GIT_NO_LAZY_FETCH") != "1" {
				return injectedFailure(128)
			}
		}
		return run()
	}
	dir, op, sub, path := c.Arg(1), c.Arg(2), c.Arg(3), c.Arg(4)
	mode := c.Mode
	marker := c.File("injected")
	switch op {
	case "show-ref":
		if mode == "fail-show-ref" {
			return injectedFailure(2)
		}
	case "merge":
		if mode == "interrupt-merge" {
			interruptParent()
		}
		if mode == "fail-merge" {
			return injectedFailure(1)
		}
	case "ls-files":
		if mode == "relock" || mode == "substitute" || mode == "vanish" {
			code := run()
			changeRegistration(gitPath, c.Data[0], c.Data[1], mode)
			return code
		}
	case "rev-parse":
		if mode == "swap-marker" && sub == "--absolute-git-dir" && dir == c.Data[2] && !testcmd.Exists(marker) {
			testcmd.Write(marker, "")
			code := run()
			swapClone(c, gitPath, dir)
			return code
		}
	case "worktree":
		switch sub {
		case "add":
			if mode == "switch-primary" {
				fixtureGit(gitPath, dir, "switch", "-q", repairBranch)
			}
			if mode == "compete" {
				fixtureGit(gitPath, dir, "worktree", "add", "-q", c.Data[0], repairBranch)
			}
			if code := run(); code != 0 {
				return code
			}
			return mutateAdded(c, gitPath, dir, c.Args[len(c.Args)-2])
		case "remove":
			return interceptRemoval(c, gitPath, dir, path, marker)
		case "list":
			if mode == "fail-list" || mode == "registrations cannot be read" && testcmd.Exists(marker) {
				return injectedFailure(2)
			}
		case "lock":
			if mode == "fail-restore" {
				return injectedFailure(1)
			}
		case "unlock":
			if mode == "replace-unlock" {
				if code := run(); code != 0 {
					return code
				}
				fixtureGit(gitPath, dir, "worktree", "remove", path)
				fixtureGit(gitPath, dir, "worktree", "add", "-q", path, repairBranch)
				return 0
			}
		}
	}
	if mode == "interrupt-command" && op == os.Getenv("DUMB_FACTORY_TEST_CANCEL_GIT") {
		interruptParent()
	}
	return run()
}

func fixtureGit(gitPath, dir string, args ...string) string {
	cmd := exec.Command(gitPath, append([]string{"-C", dir}, args...)...)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	testcmd.Must(err)
	return strings.TrimSpace(string(out))
}

func changeRegistration(gitPath, dir, path, mode string) {
	fixtureGit(gitPath, dir, "worktree", "unlock", path)
	if mode == "relock" {
		fixtureGit(gitPath, dir, "worktree", "lock", "--reason", "operator", path)
		return
	}
	fixtureGit(gitPath, dir, "worktree", "remove", path)
	if mode != "vanish" {
		fixtureGit(gitPath, dir, "worktree", "add", "-q", "--lock", "--reason", "theirs", path, repairBranch)
	}
}

func swapClone(c testcmd.Command, gitPath, path string) {
	testcmd.Must(os.Rename(path, c.File("moved")))
	fixtureGit(gitPath, c.Dir(), "clone", "-q", c.Data[0], path)
	fixtureGit(gitPath, path, "checkout", "-q", "-b", repairBranch, c.Data[1])
}

func mutateAdded(c testcmd.Command, gitPath, dir, path string) int {
	switch c.Mode {
	case "interrupt-add":
		interruptParent()
	case "partial":
		fmt.Fprintln(os.Stderr, "fatal: simulated failure")
		testcmd.Write(filepath.Join(path, "leftover.txt"), "x\n")
		return 1
	case "dirty":
		testcmd.Write(filepath.Join(path, "scratch.txt"), "x\n")
	case "detached branch":
		fixtureGit(gitPath, path, "checkout", "-q", "--detach")
	case "another commit":
		fixtureGit(gitPath, path, "commit", "-q", "--allow-empty", "-m", "hook")
	case "switch-other":
		fixtureGit(gitPath, path, "switch", "-q", "other")
	case "foreign lock", "lock lifted":
		fixtureGit(gitPath, path, "worktree", "unlock", ".")
		if c.Mode == "foreign lock" {
			fixtureGit(gitPath, path, "worktree", "lock", "--reason", "foreign", ".")
		}
	case "marker-dir", "foreign-marker":
		marker := filepath.Join(fixtureGit(gitPath, path, "rev-parse", "--absolute-git-dir"), ownerMarker)
		if c.Mode == "marker-dir" {
			testcmd.Must(os.Mkdir(marker, 0700))
		} else {
			testcmd.Write(marker, "somebody else\n")
		}
	case "replace-add":
		changeRegistration(gitPath, dir, path, "substitute")
	case "swap-add":
		swapClone(c, gitPath, path)
	case "orphan", "orphan-failure":
		child := exec.Command(c.Path, "hold-pipes")
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		testcmd.Must(child.Start())
		testcmd.Must(child.Process.Release())
		if c.Mode == "orphan-failure" {
			return injectedFailure(1)
		}
	}
	return 0
}

func interceptRemoval(c testcmd.Command, gitPath, dir, path, marker string) int {
	switch c.Mode {
	case "interrupt-remove":
		if !testcmd.Exists(marker) {
			testcmd.Write(marker, "")
			interruptParent()
		}
	case "interrupt-removed":
		testcmd.Run(gitPath, c.Args...)
		interruptParent()
	case "relock-remove":
		fixtureGit(gitPath, dir, "worktree", "lock", "--reason", "someone else", path)
		return injectedFailure(1)
	case "fail-restore":
		return injectedFailure(1)
	case "replace-remove", "locked replacement", "unlocked replacement", "registrations cannot be read":
		if code := testcmd.Run(gitPath, c.Args...); code != 0 {
			return code
		}
		switch c.Mode {
		case "registrations cannot be read":
			testcmd.Write(marker, "")
		case "locked replacement":
			fixtureGit(gitPath, dir, "worktree", "add", "-q", "--lock", "--reason", "someone else", path, repairBranch)
		default:
			fixtureGit(gitPath, dir, "worktree", "add", "-q", path, repairBranch)
			if c.Mode == "replace-remove" {
				testcmd.Write(filepath.Join(path, "theirs.txt"), "theirs\n")
			}
		}
		return injectedFailure(1)
	}
	return testcmd.Run(gitPath, c.Args...)
}
