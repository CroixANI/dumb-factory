package main

import (
	"embed"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"dumb-factory/internal/testcmd"
)

var interruptStartupGroup func(int) error

//go:embed testdata/*.tmpl
var responseFiles embed.FS

var renderResponse = testcmd.ParseResponses(responseFiles)

func answerVersion(c testcmd.Command) bool {
	if len(c.Args) != 1 || c.Arg(0) != "--version" {
		return false
	}
	if c.Mode == "tool-version" {
		fmt.Print(c.Data[0])
	} else {
		fmt.Println(filepath.Base(c.Path) + " fixture")
	}
	return true
}

func runCLICommand(c testcmd.Command) int {
	events := os.Getenv("EVENTS")
	dir := os.Getenv(resumeE2EEnv)
	switch c.Mode {
	case "record":
		testcmd.Append(c.Data[0], c.Data[1]+"\n")
		return 1
	case "tool-version":
		return 2
	case "unexpected":
		testcmd.Append(events, c.Path+"\n")
		return 99
	case "once-git", "resume-git", "startup-git":
		return cliGit(c)
	case "once-gh", "approval-gh":
		return onceGitHub(c)
	case "owner-prs-gh":
		return ownerPRsGitHub(c)
	case "once-claude", "approval-claude":
		return onceClaude(c)
	case "codex-limits":
		return codexLimitsServer(c)
	case "claude-usage":
		return claudeUsageProgram(c)
	case "resume-gh":
		return resumeGitHub(c)
	case "resume-claude":
		testcmd.Append(events, "harness\n")
		return 99
	case "startup-term", "startup-group":
		return startupSignal(c)
	case "startup-gh":
		args := c.Arg(0) + " " + c.Arg(1)
		testcmd.Append(os.Getenv("STARTUP_CALLS"), "gh "+args+"\n")
		if args == "api graphql" {
			fmt.Println(`{"data":{"repository":{"visibility":"PRIVATE","nameWithOwner":"o/r","pullRequests":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}`)
		} else if strings.HasPrefix(args, "api repos/o/r/") {
			fmt.Println("[]")
		} else {
			return 1
		}
	case "startup-unexpected", "startup-claude":
		testcmd.Append(os.Getenv("STARTUP_CALLS"), filepath.Base(c.Path)+"\n")
		return 1
	case "post-receive":
		testcmd.Append(filepath.Join(dir, "pushed-refs"), c.Input())
	case "local-ssh":
		if len(c.Args) != 2 || c.Arg(0) != "git@github.com" {
			return 99
		}
		remote := filepath.Join(dir, "remote.git")
		switch c.Arg(1) {
		case "git-upload-pack 'o/r.git'":
			return testcmd.Run("git", "upload-pack", remote)
		case "git-receive-pack 'o/r.git'":
			testcmd.Append(filepath.Join(dir, "push-attempts"), "push\n")
			return testcmd.Run("git", "receive-pack", remote)
		default:
			return 99
		}
	case "session-git":
		testcmd.Append(c.Data[0], "git "+strings.Join(c.Args, " ")+"\n")
		if len(c.Args) != 6 || c.Arg(0) != "-C" || strings.Join(c.Args[2:], " ") != "remote get-url --all origin" {
			return 1
		}
		fmt.Println(c.Data[1])
	default:
		return 99
	}
	return 0
}

func startupSignal(c testcmd.Command) int {
	testcmd.Append(os.Getenv("STARTUP_CALLS"), "git "+strings.Join(c.Args, " ")+"\n")
	pid := os.Getppid()
	if pid <= 1 || fmt.Sprint(pid) != os.Getenv("STARTUP_HELPER_PID") {
		return 1
	}
	if c.Mode == "startup-group" {
		testcmd.Must(interruptStartupGroup(pid))
	} else {
		parent, err := os.FindProcess(pid)
		testcmd.Must(err)
		testcmd.Must(parent.Signal(syscall.SIGTERM))
	}
	time.Sleep(5 * time.Second)
	return 0
}

func cliGit(c testcmd.Command) int {
	cwd, err := os.Getwd()
	testcmd.Must(err)
	dir := cwd
	if c.Arg(0) == "-C" {
		dir = c.Arg(1)
		c.Args = c.Args[2:]
	}
	args := strings.Join(c.Args, " ")
	events := os.Getenv("EVENTS")
	switch c.Mode {
	case "startup-git":
		calls := os.Getenv("STARTUP_CALLS")
		testcmd.Append(calls, "git "+args+"\n")
		switch args {
		case "rev-parse --show-toplevel", "rev-parse --path-format=absolute --git-dir --git-common-dir":
		case "remote get-url --all origin", "remote get-url --push --all origin", "worktree prune", "worktree list --porcelain":
			root, err := os.Stat(os.Getenv("STARTUP_ROOT"))
			testcmd.Must(err)
			info, err := os.Stat(dir)
			if err != nil || !os.SameFile(info, root) {
				testcmd.Append(calls, "unexpected git directory: "+dir+"\n")
				return 1
			}
		default:
			return 1
		}
		return testcmd.Run(os.Getenv("STARTUP_GIT"), append([]string{"-C", dir}, c.Args...)...)
	case "resume-git":
		testcmd.Append(events, "git "+args+"\n")
		switch args {
		case "rev-parse --show-toplevel":
			fmt.Println(cwd)
		case "remote get-url --all origin", "remote get-url --push --all origin":
			if os.Getenv("BATCH") == "wrong checkout" && args == "remote get-url --all origin" {
				fmt.Println("https://github.com/o/other.git")
			} else {
				fmt.Println("https://github.com/o/r.git")
			}
		default:
			return 99
		}
		return 0
	}
	common := c.File("git-common")
	private := filepath.Join(common, "worktrees", filepath.Base(dir))
	switch c.Arg(0) {
	case "worktree":
		path := c.Arg(3)
		switch c.Arg(1) {
		case "add":
			testcmd.Must(os.MkdirAll(path, 0700))
			registration := filepath.Join(common, "worktrees", filepath.Base(path))
			testcmd.Must(os.MkdirAll(registration, 0700))
			testcmd.Write(filepath.Join(registration, "gitdir"), filepath.Join(path, ".git"))
			testcmd.Write(os.Getenv("WORKTREE"), path+"\n")
		case "remove":
			if !strings.HasPrefix(filepath.Clean(path), c.Dir()+string(os.PathSeparator)) {
				return 1
			}
			testcmd.Must(os.RemoveAll(path))
			testcmd.Append(events, "cleanup "+path+"\n")
		case "list":
			fmt.Println("worktree " + dir)
		}
	case "switch":
		testcmd.Write(filepath.Join(dir, "branch"), c.Arg(3))
	case "symbolic-ref":
		fmt.Println("refs/heads/" + testcmd.Read(filepath.Join(dir, "branch")))
	case "status":
		if edit := filepath.Join(dir, "edit.txt"); testcmd.Exists(edit) && testcmd.Read(edit) == "retained" {
			fmt.Println("?? edit.txt")
		}
	case "ls-files":
		fmt.Print("edit.txt\x00")
	case "diff":
		if strings.Contains(args, "--name-only") {
			fmt.Print("edit.txt\x00")
		}
	case "remote":
		fmt.Println("https://github.com/" + fakeRepository() + ".git")
	case "rev-parse":
		switch c.Arg(1) {
		case "--show-toplevel":
			fmt.Println(dir)
		case "--path-format=absolute":
			fmt.Println(filepath.Join(common, "hooks"))
		case "--git-common-dir":
			fmt.Println(common)
		case "--absolute-git-dir":
			fmt.Println(private)
		case "--abbrev-ref":
			fmt.Println("HEAD")
		default:
			fmt.Println(strings.Repeat("a", 40))
		}
	case "rev-list":
		fmt.Println(1)
	}
	return 0
}

func onceClaude(c testcmd.Command) int {
	prompt := c.Input()
	if c.Mode == "approval-claude" {
		testcmd.Append(os.Getenv("EVENTS"), "launched\n")
	} else {
		switch os.Getenv("BATCH") {
		case "bundled":
			testcmd.Append(os.Getenv("EVENTS")+".prompts", prompt+"\x00")
		case "bundled-invalid":
			testcmd.Write("edit.txt", "change")
			fmt.Printf(`{"type":"result","subtype":"success","is_error":false,"structured_output":{"status":"success","prUrl":null,"branch":%q,"files":["edit.txt"],"summary":""}}`+"\n", testcmd.Read("branch"))
			return 0
		case "quota":
			fmt.Println(claudeRejectedLimitEvent)
			fmt.Println(`{"type":"result","subtype":"success","is_error":true,"result":"You have hit your usage limit"}`)
			return 1
		case "canceled":
			testcmd.Write("edit.txt", "retained")
			if !waitForRelease() {
				return 99
			}
		case "failed":
			return 1
		case "mixed":
			dir, err := os.Getwd()
			testcmd.Must(err)
			if filepath.Base(dir) == "issue-2" {
				return 1
			}
		case "merged":
			fmt.Println(claudeRateLimitEvent)
		default:
			return 0
		}
	}
	testcmd.Write("edit.txt", "change")
	fmt.Printf(`{"type":"result","subtype":"success","is_error":false,"structured_output":{"status":"success","prUrl":null,"branch":%q,"files":["edit.txt"],"summary":"ok"}}`+"\n", testcmd.Read("branch"))
	return 0
}

func waitForCancellation() int {
	testcmd.Write(os.Getenv("READY"), "ready\n")
	time.Sleep(time.Minute)
	return 99
}

func waitForRelease() bool {
	testcmd.Write(os.Getenv("READY"), "ready\n")
	deadline := time.Now().Add(time.Minute)
	for time.Now().Before(deadline) {
		if testcmd.Exists(os.Getenv("RELEASE")) {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

func resumeGitHub(c testcmd.Command) int {
	events, batch := os.Getenv("EVENTS"), os.Getenv("BATCH")
	args := strings.Join(c.Args, " ")
	switch {
	case strings.HasPrefix(args, "pr view 42 --repo o/r --json"):
		testcmd.Append(events, "gh observe 42\n")
		url, head := "https://github.com/o/r/pull/42", resumeCLIHead
		switch batch {
		case "foreign PR":
			url = "https://github.com/o/other/pull/42"
		case "short SHA":
			head = "aaaaaaaa"
		}
		fmt.Printf(`{"number":42,"url":"%s","state":"OPEN","headRefOid":"%s"}`+"\n", url, head)
		return 0
	case strings.HasPrefix(args, "api graphql "):
		if batch == "block eligibility" {
			testcmd.Append(events, "gh eligibility\n")
			return waitForCancellation()
		}
	default:
		testcmd.Append(events, "unexpected gh "+args+"\n")
	}
	return 99
}

func fakeRepository() string {
	if repository := os.Getenv("FAKE_REPOSITORY"); repository != "" {
		return repository
	}
	return "o/r"
}

func onceGitHub(c testcmd.Command) int {
	events, batch := os.Getenv("EVENTS"), os.Getenv("BATCH")
	args := strings.Join(c.Args, " ")
	if strings.HasPrefix(batch, "bundled") {
		testcmd.Append(events+".gh", args+"\n")
	}
	if c.Mode == "approval-gh" {
		switch {
		case strings.Contains(args, "LaunchVisibility"):
			fmt.Println(`{"data":{"repository":{"visibility":"PUBLIC","nameWithOwner":"o/r"}}}`)
			return 0
		case strings.Contains(args, "LaunchApproval"):
			actor := "owner"
			if batch == "forged" || batch == "revoked" && testcmd.Exists(events+".grant") {
				actor = "other"
			}
			testcmd.Append(events+".grant", "checked\n")
			fmt.Println(renderResponse("launch-approval.json", map[string]any{"Actor": actor}))
			return 0
		case strings.HasPrefix(args, "api repos/o/r/issues?"):
			if batch == "unlabelled" {
				fmt.Println(`[{"number":1,"title":"task","state":"open"}]`)
			} else {
				fmt.Println(`[{"number":1,"title":"task","state":"open","labels":[{"name":"agent:ready"}]}]`)
			}
			return 0
		}
	}
	switch {
	case strings.HasPrefix(args, "api graphql"):
		number := "1"
		for _, arg := range c.Args {
			if n, ok := strings.CutPrefix(arg, "number="); ok {
				number = n
			}
		}
		fmt.Println(renderResponse("private-issue.json", map[string]any{"Number": number, "Repository": fakeRepository()}))
	case strings.HasPrefix(args, "api repos/"+fakeRepository()+"/pulls?"):
		path := os.Getenv("WORKTREE")
		live := false
		if testcmd.Exists(path) {
			root, _, ok := strings.Cut(testcmd.Read(path), "/worktrees/")
			live = ok && testcmd.Exists(root)
		}
		if live {
			testcmd.Append(events, "pulls-live\n")
		} else {
			testcmd.Append(events, "pulls-dead\n")
		}
		fmt.Println("[]")
	case strings.HasPrefix(args, "api repos/"+fakeRepository()+"/issues?"):
		testcmd.Append(events, "discovery\n")
		switch batch {
		case "empty":
			fmt.Println("[]")
		case "mixed":
			fmt.Println(`[{"number":1,"title":"task","state":"open"},{"number":2,"title":"task","state":"open"},{"number":3,"title":"task","state":"open"}]`)
		default:
			fmt.Println(`[{"number":1,"title":"task","state":"open"}]`)
		}
	case strings.HasPrefix(args, "issue view"):
		fmt.Printf(`{"number":%s,"state":"OPEN","title":"task"}`+"\n", c.Arg(2))
	case strings.HasPrefix(args, "pr create"):
		fmt.Println("https://github.com/o/r/pull/42")
	case strings.HasPrefix(args, "pr view"):
		fmt.Println(`{"number":42,"state":"MERGED","mergedAt":"2026-01-01T00:00:00Z"}`)
	default:
		fmt.Println("[]")
	}
	return 0
}
