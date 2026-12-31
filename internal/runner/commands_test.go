package runner

import (
	_ "embed"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/testcmd"
)

//go:embed testdata/coder-success.json
var coderWithMetricsJSON string

//go:embed testdata/reviewer-success.json
var reviewerSuccessJSON string

//go:embed testdata/quoted-limit.jsonl
var quotedLimitJSONL string

//go:embed testdata/truncated-review.jsonl
var truncatedReviewJSONL string

//go:embed testdata/agy-success.json
var agySuccessJSON string

//go:embed testdata/agy-review.jsonl
var agyReviewJSONL string

//go:embed testdata/agy-coder.jsonl
var agyCoderJSONL string

func TestMain(m *testing.M) {
	testcmd.Dispatch(runFixture)
	os.Exit(m.Run())
}

func killFixtureChild(pid []byte) {
	id, err := strconv.Atoi(strings.TrimSpace(string(pid)))
	if err == nil && id > 0 {
		if child, err := os.FindProcess(id); err == nil {
			_ = child.Kill()
			_ = child.Release()
		}
	}
}

func retainPipes(c testcmd.Command) {
	if !testcmd.Exists(c.File("with-child")) {
		return
	}
	child := exec.Command(c.Path, "retain-pipes")
	child.Stdout, child.Stderr = os.Stdout, os.Stderr
	if testcmd.Read(c.File("with-child")) == "stderr" {
		child.Stdout = nil
	}
	testcmd.Must(child.Start())
	testcmd.Write(c.File("child.pid"), strconv.Itoa(child.Process.Pid))
	testcmd.Must(child.Process.Release())
}

func runFixture(c testcmd.Command) int {
	if c.Arg(0) == "retain-pipes" {
		time.Sleep(30 * time.Second)
		return 0
	}
	if c.Mode == "exit" {
		fmt.Println("started")
		var line [1]byte
		_, _ = os.Stdin.Read(line[:])
		code, err := strconv.Atoi(c.Arg(0))
		testcmd.Must(err)
		return code
	}
	input := c.Input()
	switch c.Mode {
	case "drain":
		return 0
	case "await-release":
		testcmd.Write(c.File("ready"), "")
		for !testcmd.Exists(c.File("release")) {
			time.Sleep(time.Millisecond)
		}
		fmt.Println(c.Data[0])
	case "parent-of-heartbeat":
		c.StartHeartbeat(c.File("heartbeat"))
		time.Sleep(time.Minute)
	case "diagnostic":
		fmt.Fprintln(os.Stderr, c.Data[0])
		code, err := strconv.Atoi(c.Data[1])
		testcmd.Must(err)
		return code
	case "agy-failure":
		fmt.Print(c.Data[0])
		fmt.Fprint(os.Stderr, c.Data[1])
		code, err := strconv.Atoi(c.Data[2])
		testcmd.Must(err)
		return code
	case "marker":
		fmt.Fprintln(os.Stderr, "marker-repo-"+c.Data[0])
		fmt.Println(coderSuccessJSON)
	case "success":
		fmt.Println(coderSuccessJSON)
	case "big-out":
		testcmd.Write(c.Arg(0), strings.Repeat("x", 10000))
	case "slow":
		fmt.Println("before cancel")
		fmt.Fprintln(os.Stderr, "stderr before cancel")
		testcmd.Write(c.File("started"), "")
		time.Sleep(time.Minute)
	case "blocked":
		fmt.Println(`{"type":"system","subtype":"init"}`)
		time.Sleep(time.Minute)
	case "receive":
		for _, a := range c.Args {
			if strings.HasPrefix(a, "-p=") {
				return 2
			}
		}
		testcmd.Write("received", input)
		fmt.Println(`{"type":"result","is_error":false,"structured_output":{"status":"success","prUrl":null,"summary":"ok"}}`)
	case "streams":
		fmt.Print(c.Data[0])
		fmt.Fprint(os.Stderr, c.Data[1])
	case "claude-stream":
		testcmd.Write("args", strings.Join(c.Args, "\n")+"\n")
		fmt.Print(c.Data[0])
	case "claude-stream-failed":
		fmt.Print(c.Data[0])
		return 1
	case "claude-stream-hang":
		fmt.Print(c.Data[0])
		time.Sleep(time.Minute)
	case "cancel-drain":
		fmt.Println(`{"type":"system","subtype":"init"}`)
		retainPipes(c)
		for !testcmd.Exists(c.File("go")) {
			time.Sleep(20 * time.Millisecond)
		}
		fmt.Print(testcmd.Read(c.File("result")))
	case "claude-limit":
		retainPipes(c)
		fmt.Println(`{"type":"system","subtype":"init","session_id":"REDACTED"}`)
		fmt.Println(`{"type":"assistant","message":{"id":"m1","content":[{"type":"text","text":"Checking the GitHub API rate limit"}]}}`)
		fmt.Printf(`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":%s,"rateLimitType":"five_hour"}}`+"\n", strings.TrimSpace(testcmd.Read(c.File("reset"))))
		fmt.Print(testcmd.Read(c.File("envelope")))
		return 1
	case "stdout-only":
		fmt.Println(`{"verdict":"approve","summary":"stdout only","comments":[]}`)
	case "codex-stream", "codex-coder", "codex-reviewer":
		return runCodexFixture(c)
	case "agy-prompt", "agy-coder", "agy-stream-coder", "agy-stream-review":
		return runAgyFixture(c, input)
	case "large-streams", "noisy-both", "noisy-stderr", "chatty":
		writeLargeStreams(c)
	case "coder-log":
		fmt.Fprintln(os.Stderr, "stderr diagnostic line")
		fmt.Println(coderWithMetricsJSON)
	case "reviewer-log":
		fmt.Fprintln(os.Stderr, "reviewer stderr:", strings.TrimRight(input, "\n"))
		fmt.Println(reviewerSuccessJSON)
	case "quoted-limit":
		fmt.Println(quotedLimitJSONL)
	case "malformed-review":
		fmt.Println(truncatedReviewJSONL)
	default:
		panic(c.Mode)
	}
	return 0
}

func runCodexFixture(c testcmd.Command) int {
	out, schema := c.Option("-o"), c.Option("--output-schema")
	if c.Mode == "codex-stream" {
		if !slices.Contains(c.Args, "--json") {
			return 4
		}
		fmt.Println(os.Getenv("FIXTURE_EVENTS"))
		if output := os.Getenv("FIXTURE_OUTPUT"); output != "" {
			testcmd.Write(out, output)
		}
		return 0
	}
	if st, err := os.Stat(schema); err != nil || st.Size() == 0 {
		fmt.Fprintln(os.Stderr, "schema missing")
		return 3
	}
	if c.Mode == "codex-reviewer" {
		testcmd.Write(c.File("record.txt"), strings.Join([]string{schema, out, c.Option("-C"), ""}, "\n"))
		fmt.Println("codex progress chatter")
		testcmd.Write(out, `{"verdict":"request_changes","summary":"fix bug","comments":[{"file":"x.go","line":5,"severity":"blocker","comment":"nil deref"}]}`)
	} else {
		testcmd.Write(c.File("record.txt"), schema+"\n"+c.Option("-s")+"\n")
		fmt.Println("codex chatter")
		if os.Getenv("FIXTURE_STDOUT") == "true" {
			fmt.Println(os.Getenv("FIXTURE_PAYLOAD"))
		} else {
			testcmd.Write(out, os.Getenv("FIXTURE_PAYLOAD"))
		}
	}
	return 0
}

func runAgyFixture(c testcmd.Command, input string) int {
	switch c.Mode {
	case "agy-prompt":
		count := 0
		for _, a := range c.Args {
			if a == "-p" {
				return 2
			}
			if p, ok := strings.CutPrefix(a, "-p="); ok {
				count++
				testcmd.Write("received", p)
			}
		}
		if count != 1 || input != "" {
			return 2
		}
		fmt.Println(os.Getenv("FIXTURE_PAYLOAD"))
	case "agy-coder":
		for _, a := range c.Args {
			if !strings.HasPrefix(a, "-p=") {
				testcmd.Append(c.File("args.txt"), a+"\n")
			}
		}
		fmt.Fprintln(os.Stderr, "agy stderr chatter")
		fmt.Println(agySuccessJSON)
	default:
		testcmd.Write("args", strings.Join(c.Args, "\n")+"\n")
		testcmd.Write("input", input)
		switch {
		case len(c.Data) > 0:
			fmt.Print(c.Data[0])
		case c.Mode == "agy-stream-review":
			fmt.Println(agyReviewJSONL)
		default:
			fmt.Println(agyCoderJSONL)
		}
	}
	return 0
}

func writeLargeStreams(c testcmd.Command) {
	switch c.Mode {
	case "large-streams":
		fmt.Println(strings.Repeat("x", 2000))
		for i := 0; i < 500; i++ {
			fmt.Printf(`{"type":"assistant","message":{"id":"m%d","content":[{"type":"tool_use","name":"Read"}]}}`+"\n", i)
		}
		fmt.Fprintln(os.Stderr, "first stderr line, followed by final diagnostics")
	case "noisy-both":
		for i := 0; i < 2000; i++ {
			fmt.Printf("stdout record %d ........................................................\n", i)
			fmt.Fprintln(os.Stderr, "stderr record", i)
		}
		fmt.Fprintln(os.Stderr, "last stderr")
		return
	case "noisy-stderr":
		for i := 0; i < 2000; i++ {
			fmt.Fprintf(os.Stderr, "stderr line %d padded with text to make the stream large enough........\n", i)
		}
		fmt.Fprintln(os.Stderr, "final stderr marker")
	case "chatty":
		for i := 0; i < 5000; i++ {
			fmt.Fprintf(os.Stderr, "progress %d ................................................................\n", i)
		}
		fmt.Println(coderSuccessJSON)
		return
	}
	fmt.Print(testcmd.Read(c.File("success.json")))
}
