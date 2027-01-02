package delivery

import (
	"bufio"
	"embed"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"dumb-factory/internal/testcmd"
)

//go:embed testdata/observed-runs.json
var observedRunsJSON string

//go:embed testdata/quota-recovery-review.json
var quotaRecoveryReviewJSON string

//go:embed testdata/quota-recovery-success.json
var quotaRecoverySuccessJSON string

//go:embed testdata/*.tmpl
var responseFiles embed.FS

var renderResponse = testcmd.ParseResponses(responseFiles)

func runDeliveryCommand(c testcmd.Command) int {
	env := os.Getenv
	switch c.Mode {
	case "ready-observation-gh":
		testcmd.Append(c.File("calls"), strings.Join(c.Args, " ")+"\n")
		switch c.Arg(0) {
		case "pr":
			fmt.Print(adapterSnapshotJSON("OPEN", "", "MERGEABLE"))
		case "api":
			fmt.Print(observedRunsJSON)
		default:
			return 1
		}
	case "outcome-gh":
		testcmd.Append(env("OUTCOME_CALLS"), strings.Join(c.Args, " ")+"\n")
		if testcmd.Exists(env("OUTCOME_FAIL")) {
			fmt.Fprintln(os.Stderr, "API rate limit exceeded")
			return 1
		}
		if c.Arg(0)+" "+c.Arg(1) != "pr view" || env("OUTCOME_PR_"+c.Arg(2)) == "" {
			return 1
		}
		fmt.Print(env("OUTCOME_PR_" + c.Arg(2)))
	case "reviews-gh":
		number := ""
		for _, a := range c.Args {
			if v, ok := strings.CutPrefix(a, "number="); ok {
				number = v
			}
		}
		testcmd.Append(env("REVIEWS_CALLS"), number+"\n")
		if testcmd.Exists(env("REVIEWS_FAIL")) {
			fmt.Fprintln(os.Stderr, "gh: API rate limit exceeded for user ID 1")
			return 1
		}
		if c.Arg(0)+" "+c.Arg(1) != "api graphql" || env("REVIEWS_PR_"+number) == "" {
			return 1
		}
		fmt.Print(env("REVIEWS_PR_" + number))
	case "print":
		fmt.Print(c.Data[0])
	case "agy-quota-reviewer":
		c.Input()
		testcmd.Append(c.File("calls"), "review\n")
		if testcmd.Read(c.File("calls")) == "review\n" {
			fmt.Print(agyQuotaStdout)
			fmt.Fprint(os.Stderr, agyQuotaStderr)
			return 3
		}
		fmt.Println(`{"event":"result","result":{"status":"SUCCESS","structured_output":{"verdict":"approve","summary":"ok","comments":[]}}}`)
	case "approving-reviewer":
		c.Input()
		fmt.Println(`{"type":"result","subtype":"success","structured_output":{"verdict":"approve","summary":"ok","comments":[]}}`)
	case "live-coder":
		return runLiveCoder(c)
	case "retained-coder":
		return retainedCoderPeer(c)
	case "drain-coder":
		return drainCoder(c)
	case "drain-reviewer":
		c.Input()
		testcmd.Append(c.File("reviews"), "review\n")
		if len(c.Data) > 0 && c.Data[0] == "hold" {
			holdFixture(c)
		}
		if c.Option("--input-format") == "stream-json" {
			fmt.Println(`{"event":"result","result":{"status":"SUCCESS","structured_output":{"verdict":"approve","summary":"ok","comments":[]}}}`)
			return 0
		}
		fmt.Println(`{"type":"result","subtype":"success","structured_output":{"verdict":"approve","summary":"ok","comments":[]}}`)
	case "archive-merged", "archive-escalation-gh", "archive-external-head-gh", "conflict-report-gh":
		return archiveCommand(c)
	case "conflict-git":
		return conflictGit(c)
	case "publication-pre-push":
		return publicationPrePush(c)
	case "git-without-attr-source":
		for _, arg := range c.Args {
			if arg == "--attr-source" || strings.HasPrefix(arg, "--attr-source=") {
				return 129
			}
		}
		testcmd.Must(os.Unsetenv("GIT_ATTR_SOURCE"))
		return testcmd.Run(c.Data[0], c.Args...)
	case "hold-pinned-review-dispatch":
		if c.Arg(0) == "--no-replace-objects" && c.Arg(5) == "status" && c.Arg(6) == "--porcelain=v1" {
			if !testcmd.Exists(c.File("inventory-status")) {
				testcmd.Write(c.File("inventory-status"), "")
			} else if !testcmd.Exists(c.File("holding")) {
				holdFixture(c)
			}
		}
		return testcmd.Run(c.Data[0], c.Args...)
	case "conflict-gh", "publication-gh":
		return publicationGH(c)
	case "conflict-claude", "publication-claude":
		return repairAgent(c)
	case "quota-recovery":
		return quotaAgent(c)
	case "implementation-quota":
		return runImplementationQuotaHarness(c)
	case "setup-command":
		return runSetupCommand(c)
	case "setup-coder":
		return runSetupCoder(c)
	case "check-command":
		return runCheckCommand(c)
	case "check-coder":
		return runCheckCoder(c)
	case "detached-check":
		return runDetachedCheck(c)
	case "ci-runs-gh":
		return runCIRunsGH(c)
	case "failed-ci-gh":
		switch call := strings.Join(c.Args, " "); {
		case strings.HasPrefix(call, "api repos/o/r/actions/runs?"):
			fmt.Print(env("CI_RUNS"))
		case strings.Contains(call, "/attempts/2/jobs?"):
			fmt.Print(ciFailedJobs)
		case strings.HasSuffix(call, "--log-failed"):
			fmt.Print("test failed")
		default:
			return 1
		}
	case "settings-agent":
		return runSettingsAgent(c)
	case "retained-edit-quota":
		return runRetainedEditQuotaHarness(c)
	case "held-agent":
		c.Input()
		fmt.Print(c.Data[0])
		for deadline := time.Now().Add(30 * time.Second); !testcmd.Exists(c.File("release")); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				return 1
			}
		}
		fmt.Print(c.Data[1])
	case "failed-agent":
		c.Input()
		fmt.Print(c.Data[0])
		return 1
	case "conflicting-verdict":
		c.Input()
		fmt.Printf(`{"type":"result","structured_output":{"verdict":"request_changes","summary":"%s","comments":[]}}`+"\n", strings.Repeat(" ", (1<<24)-7)+"changes")
		fmt.Print(`{"type":"result","structured_output":{"verdict":"approve","summary":"ok","comments":[]}}`)
	case "acp-handshake":
		return handshakeReviewerPeer(c)
	case "acp-late-model":
		return lateModelReviewerPeer(c)
	case codexReviewPeerMode:
		return serveCodexReviewPeer(c)
	case codexStalledPeerMode:
		return stallCodexPeer(c)
	case "acp":
		dir, err := os.Getwd()
		testcmd.Must(err)
		testcmd.Write(c.Path+".args", dir+"\n"+strings.Join(c.Args, "\n")+"\n")
		bufio.NewScanner(os.Stdin).Scan()
	case "agy":
		for _, a := range c.Args {
			if strings.HasPrefix(a, "-p=") {
				a = "PROMPT"
			}
			testcmd.Append(c.File("args.txt"), a+"\n")
		}
		fmt.Println(`{"type":"result","subtype":"success","is_error":false,"structured_output":{"status":"success","prUrl":null,"branch":"feat/issue-3-x","summary":"done"}}`)
	case "ssh":
		for _, verb := range []string{"upload-pack", "receive-pack"} {
			if strings.HasPrefix(c.Arg(1), "git-"+verb+" ") {
				return testcmd.Run("git", verb, env("DF_RESUME_LOCAL_RECEIVER"))
			}
		}
		return 2
	case "advance":
		for _, key := range []string{"GIT_QUARANTINE_PATH", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES"} {
			testcmd.Must(os.Unsetenv(key))
		}
		return testcmd.Run("git", "update-ref", "refs/heads/"+rsBranch, c.Data[0], c.Data[1])
	case "await-release":
		testcmd.Write(c.File("ready"), "")
		for deadline := time.Now().Add(time.Minute); !testcmd.Exists(c.File("release")); time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				return 4
			}
		}
		fmt.Print("released")
	case "parent-of-heartbeat":
		c.StartHeartbeat(c.File("heartbeat"))
		time.Sleep(time.Minute)
	default:
		panic(c.Mode)
	}
	return 0
}

func archiveCommand(c testcmd.Command) int {
	env := os.Getenv
	op := c.Arg(0) + " " + c.Arg(1)
	if c.Mode == "conflict-report-gh" {
		switch op {
		case "pr comment":
			testcmd.Append(env("FACTORY_REPORT_WRITES"), "comment\n")
		case "label list":
			fmt.Println("[]")
		case "label create":
		case "pr edit":
			testcmd.Append(env("FACTORY_REPORT_WRITES"), "label\n")
		default:
			return 1
		}
		return 0
	}
	testcmd.Append(env("ARCHIVE_CALLS"), op+"\n")
	if c.Mode == "archive-merged" && op != "pr view" {
		return 1
	}
	viewed, commented := env("ARCHIVE_VIEWED"), env("ARCHIVE_COMMENTED")
	switch op {
	case "pr view":
		key := "ARCHIVE_SNAPSHOT"
		switch c.Mode {
		case "archive-escalation-gh":
			if env("ARCHIVE_TERMINAL") != "" && testcmd.Exists(viewed) {
				key = "ARCHIVE_TERMINAL"
			} else if testcmd.Exists(commented) && env("ARCHIVE_AFTER_COMMENT") != "" {
				key = "ARCHIVE_AFTER_COMMENT"
			}
			testcmd.Write(viewed, "")
		case "archive-external-head-gh":
			if testcmd.Exists(commented) {
				key = "ARCHIVE_AFTER_COMMENT"
			} else if testcmd.Exists(viewed) {
				key = "ARCHIVE_BEFORE_COMMENT"
			} else {
				testcmd.Write(viewed, "")
			}
		}
		fmt.Println(env(key))
	case "pr comment":
		testcmd.Write(commented, strings.Join(c.Args, "\n"))
	case "label list":
		fmt.Println("[]")
	case "label create", "pr edit":
	case "api repos/o/r/git/ref/heads/spec%2Farchive-milestone-2":
		if c.Mode != "archive-external-head-gh" {
			return 1
		}
		fmt.Println(env("ARCHIVE_BRANCH_HEAD"))
	default:
		return 1
	}
	return 0
}

func fixtureBranch() string {
	if os.Getenv("FIXTURE_EVENTS") != "" && testcmd.Exists(os.Getenv("FIXTURE_EVENTS")+".branch") {
		return testcmd.Read(os.Getenv("FIXTURE_EVENTS") + ".branch")
	}
	return os.Getenv("FIXTURE_BRANCH")
}

func publicationPrePush(c testcmd.Command) int {
	refspecs := "up-to-date\n"
	if updates := strings.TrimSpace(c.Input()); updates != "" {
		refspecs = ""
		for _, update := range strings.Split(updates, "\n") {
			fields := strings.Fields(update)
			refspecs += fields[1] + ":" + fields[2] + "\n"
		}
	}
	testcmd.Append(os.Getenv("FIXTURE_PUSHES"), refspecs)
	if os.Getenv("FIXTURE_PUSH_FAIL") != "" {
		fmt.Fprintln(os.Stderr, "remote: push declined")
		return 1
	}
	return 0
}

func conflictGit(c testcmd.Command) int {
	env := os.Getenv
	gitPath := env("REAL_GIT")
	switch c.Arg(2) + " " + c.Arg(3) {
	case "remote get-url":
		fmt.Println("https://github.com/o/r.git")
		return 0
	case "push origin":
		if code := testcmd.Run(gitPath, c.Args...); code != 0 {
			return code
		}
		if strings.HasSuffix(c.Arg(4), ":refs/heads/"+fixtureBranch()) {
			root := env("FIXTURE_ROOT")
			testcmd.Write(filepath.Join(root, "shared.txt"), "main after "+c.Arg(4)+"\n")
			if code := testcmd.Run(gitPath, "-C", root, "commit", "-qam", "advance main"); code != 0 {
				return code
			}
			return testcmd.Run(gitPath, "-C", root, "push", "origin", "main")
		}
		return 0
	}
	return testcmd.Run(gitPath, c.Args...)
}

func publicationGH(c testcmd.Command) int {
	env := os.Getenv
	matrix := c.Mode == "publication-gh"
	if matrix {
		testcmd.Append(env("FIXTURE_GH"), strings.ReplaceAll(strings.Join(c.Args, " "), "\n", " ")+" \n")
	}
	switch c.Arg(0) + " " + c.Arg(1) {
	case "issue view":
		if matrix {
			return 1
		}
		fmt.Println(`{"number":7,"title":"Do X","state":"OPEN"}`)
	case "pr create":
		if matrix {
			fmt.Println(env("FIXTURE_CREATE_URL"))
		} else {
			fmt.Println("https://github.com/o/r/pull/9")
		}
	case "pr view":
		branch := fixtureBranch()
		head, err := exec.Command(env("REAL_GIT"), "--git-dir", env("FIXTURE_REMOTE"), "rev-parse", "refs/heads/"+branch).Output()
		testcmd.Must(err)
		if marker := env("FIXTURE_MERGED_AFTER_CLOSE"); marker != "" && testcmd.Exists(marker) {
			fmt.Println(renderResponse("archive-merged.json", map[string]any{"URL": testPRURL, "Number": 9, "Branch": branch, "Head": strings.TrimSpace(string(head))}))
			return 0
		}
		draft, labels, milestone := "false", "[]", "null"
		if matrix {
			draft, labels, milestone = env("FIXTURE_DRAFT"), env("FIXTURE_LABELS"), env("FIXTURE_MILESTONE")
			if testcmd.Exists(env("FIXTURE_GH") + ".ready-" + c.Arg(2)) {
				draft = "false"
			}
			marker := env("FIXTURE_GH") + ".drafted"
			if env("FIXTURE_DRAFT_ONCE") == "1" && !testcmd.Exists(marker) {
				testcmd.Write(marker, "")
				draft = "true"
			}
		} else if branch == "spec/archive-milestone-5" {
			milestone = `{"number":5}`
		}
		if marker := env("FIXTURE_HELD_AFTER_CLOSE"); marker != "" && testcmd.Exists(marker) {
			draft, labels = env("FIXTURE_HELD_DRAFT"), env("FIXTURE_HELD_LABELS")
		}
		fmt.Println(renderResponse("publication.json", map[string]any{
			"Number": c.Arg(2), "URL": "https://github.com/o/r/pull/" + c.Arg(2),
			"Draft":     draft,
			"Labels":    labels,
			"Milestone": milestone,
			"Branch":    branch,
			"Head":      strings.TrimSpace(string(head)),
		}))
	case "pr comment":
		msg := c.Arg(6)
		if matrix {
			msg = "comment"
		}
		testcmd.Append(env("FIXTURE_EVENTS"), msg+"\n")
	case "pr ready":
		testcmd.Write(env("FIXTURE_GH")+".ready-"+filepath.Base(c.Arg(2)), "")
	case "pr edit", "label create":
	default:
		return 1
	}
	return 0
}

func repairAgent(c testcmd.Command) int {
	env := os.Getenv
	prompt := c.Input()
	for _, line := range strings.Split(prompt, "\n") {
		if strings.HasPrefix(line, "## Merge conflict repair ") || strings.HasPrefix(line, "## Check repair ") {
			testcmd.Append(env("FIXTURE_EVENTS"), line+"\n")
		}
	}
	gitPath, branch := env("REAL_GIT"), fixtureBranch()
	matrix := c.Mode == "publication-claude"
	if matrix && env("FIXTURE_CODER") != "resolve" {
		return 1
	}
	if !matrix && !testcmd.Exists(env("FIXTURE_EVENTS")+".branch") {
		actual, err := exec.Command(gitPath, "branch", "--show-current").Output()
		testcmd.Must(err)
		branch = strings.TrimSpace(string(actual))
		testcmd.Write(env("FIXTURE_EVENTS")+".branch", branch)
		testcmd.Write("shared.txt", "feature\n")
		testcmd.Write(fixtureTasks, fixtureTaskList("3.5", "3.6"))
		root := env("FIXTURE_ROOT")
		testcmd.Write(filepath.Join(root, "shared.txt"), "concurrent main\n")
		testcmd.Must(exec.Command(gitPath, "-C", root, "commit", "-qam", "advance main").Run())
		testcmd.Must(exec.Command(gitPath, "-C", root, "push", "origin", "main").Run())
		fmt.Printf(`{"type":"result","structured_output":{"status":"success","prUrl":null,"branch":%q,"files":["shared.txt",%q],"summary":"ok"}}`+"\n", branch, fixtureTasks)
		return 0
	}

	if exec.Command(gitPath, "rev-parse", "--verify", "MERGE_HEAD").Run() != nil {
		return 1
	}
	if _, after, ok := strings.Cut(prompt, "## Check repair "); matrix && ok {
		attempt, _, _ := strings.Cut(after, "/")
		testcmd.Write(env("FIXTURE_EVENTS")+".restored-"+attempt, testcmd.Read("shared.txt"))
		if quotaCheckRepair(c) {
			return 1
		}
		conflictCheckRepair(env("FIXTURE_CHECK_REPAIR"), attempt)
	} else if matrix {
		testcmd.Write("shared.txt", "resolved\n")
	} else {
		testcmd.Write("shared.txt", "feature\n")
		testcmd.Write(fixtureTasks, fixtureTaskList("3.5", "3.6"))
	}

	fmt.Printf(`{"type":"result","subtype":"success","structured_output":{"status":"success","prUrl":null,"branch":%q,"summary":"ok"}}`+"\n", branch)
	return 0
}

func quotaCheckRepair(c testcmd.Command) bool {
	env := os.Getenv
	main := env("FIXTURE_QUOTA_ADVANCES_MAIN")
	if main == "" || testcmd.Exists(c.File("quota-done")) {
		return false
	}
	testcmd.Write(c.File("quota-done"), "")
	gitPath := env("REAL_GIT")
	testcmd.Write(filepath.Join(main, "after-pause.txt"), "main after the pause\n")
	testcmd.Must(exec.Command(gitPath, "-C", main, "add", "after-pause.txt").Run())
	testcmd.Must(exec.Command(gitPath, "-C", main, "commit", "-qm", "advance main during the pause").Run())
	testcmd.Must(exec.Command(gitPath, "-C", main, "push", "-q", "origin", "main").Run())
	fmt.Println(limitEnvelope)
	return true
}

func conflictCheckRepair(mode, attempt string) {
	switch mode {
	case "outside":
		testcmd.Write("skill.md", "edited outside the merge\n")
	case "restore":
		testcmd.Write("skill.md", "Workflow skill")
	case "markers":
		testcmd.Write("shared.txt", "<<<<<<< HEAD\nfeature\n=======\nmain\n>>>>>>> main\n")
	default:
		testcmd.Write("shared.txt", "resolved after check repair "+attempt+"\n")
	}
}

func quotaAgent(c testcmd.Command) int {
	prompt := c.Input()
	_, role, _ := strings.Cut(prompt, "ROLE=")
	role, _, _ = strings.Cut(role, " ")
	role, _, _ = strings.Cut(role, "\n")
	kind := "fresh"
	if strings.Contains(prompt, "Resuming after a provider quota pause") {
		kind = "resume"
	}
	testcmd.Append(c.File("calls"), role+" "+kind+"\n")
	fmt.Fprintln(os.Stderr, "stderr:", secretDiagnostic)
	fields := strings.Fields(testcmd.Read(c.File("mode")))
	mode := fields[0]
	if mode == "barrier-limit" || mode == "hold-limit" || mode == "hold-ok" {
		prefix := "held."
		if mode == "barrier-limit" {
			prefix = "started."
		}
		testcmd.Write(c.File(prefix+fmt.Sprint(os.Getpid())), "")
		for i := 0; i < 200; i++ {
			if mode == "barrier-limit" {
				entries, err := os.ReadDir(c.Dir())
				testcmd.Must(err)
				n := 0
				for _, e := range entries {
					if strings.HasPrefix(e.Name(), prefix) {
						n++
					}
				}
				if n >= 2 {
					break
				}
			} else if testcmd.Exists(c.File("release")) {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	if mode == "barrier-limit" || mode == "hold-limit" {
		fmt.Println(`{"type":"system","subtype":"init","session_id":"REDACTED"}`)
		fmt.Printf(`{"type":"assistant","message":{"id":"m1","content":[{"type":"text","text":"internal note %s"}]}}`+"\n", secretDiagnostic)
		fmt.Printf(`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":%s,"rateLimitType":"five_hour"}}`+"\n", fields[1])
		fmt.Println(limitEnvelope)
		return 1
	}
	if role == "review" {
		fmt.Println(quotaRecoveryReviewJSON)
	} else {
		fmt.Println(quotaRecoverySuccessJSON)
	}
	return 0
}
