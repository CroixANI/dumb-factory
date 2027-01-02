package limits

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/testcmd"
)

const markerPrefix = "MARKER-"

type programCall struct {
	Args     []string
	Dir      string
	Entries  int
	Requests string
}

func TestMain(m *testing.M) {
	testcmd.Dispatch(runFixture)
	os.Exit(m.Run())
}

func runFixture(c testcmd.Command) int {
	call := programCall{Args: c.Args}
	var err error
	call.Dir, err = os.Getwd()
	testcmd.Must(err)
	entries, err := os.ReadDir(".")
	testcmd.Must(err)
	call.Entries = len(entries)
	fmt.Fprintln(os.Stderr, "MARKER-STDERR")
	switch c.Mode {
	case "agy":
		return runAgy(c, call)
	case "claude":
		return runClaude(c, call)
	case "codex":
		return runCodex(c, call)
	}
	return 99
}

func record(c testcmd.Command, call programCall) {
	data, err := json.Marshal(call)
	testcmd.Must(err)
	testcmd.Write(c.File("call.tmp"), string(data))
	testcmd.Must(os.Rename(c.File("call.tmp"), c.File("call.json")))
}

func runClaude(c testcmd.Command, call programCall) int {
	call.Requests = c.Input()
	record(c, call)
	switch answer := c.Data[0]; answer {
	case "flood":
		return flood(c)
	case "flood after the result":
		fmt.Println(claudeReport(claudeSession))
		fmt.Println(claudeFreeResult)
		return flood(c)
	case "limit on a line boundary":
		head := claudeAnswer(claudeReport(claudeSession), claudeFreeResult)
		prefix, suffix := `{"type":"system","text":"`, `"}`+"\n"
		padding := strings.Repeat("x", maxProgramOutput+1-len(head)-len(prefix)-len(suffix))
		fmt.Print(head + prefix + padding + suffix + claudeAnswer(claudeFreeResult))
	case "exactly the limit":
		fmt.Print(strings.Repeat("x", maxProgramOutput))
	case "one byte over":
		fmt.Print(strings.Repeat("x", maxProgramOutput+1))
	case "hang after the result":
		fmt.Print(claudeAnswer(claudeReport(claudeSession), claudeFreeResult))
		testcmd.Write(c.File("answered"), "")
		time.Sleep(time.Minute)
	case "long line":
		_, _ = fmt.Print(strings.Repeat("x", 2*maxProgramOutput))
	default:
		fmt.Print(answer)
	}
	return 0
}

func flood(c testcmd.Command) int {
	line := `{"method":"account/updated","params":{"text":"` + strings.Repeat("x", 1000) + `"}}`
	for written := 0; ; written += len(line) {
		if _, err := fmt.Println(line); err != nil {
			return 1
		}
		if written > 16*maxProgramOutput && !testcmd.Exists(c.File("drained")) {
			testcmd.Write(c.File("drained"), "")
		}
	}
}

func runCodex(c testcmd.Command, call programCall) int {
	input := bufio.NewReader(os.Stdin)
	receive := func(times int) {
		for i := 0; i < times; i++ {
			line, err := input.ReadString('\n')
			testcmd.Must(err)
			call.Requests += line
		}
		record(c, call)
	}
	answer := c.Data[0]
	receive(1)
	if strings.HasPrefix(answer, `{"id":1,`) {
		fmt.Println(answer)
		return 1
	}
	fmt.Println(`{"id":1,"result":{"userAgent":"MARKER-AGENT","unknown":{"nested":[1]}}}`)
	receive(2)
	switch answer {
	case "exit":
		return 1
	case "hang":
		testcmd.Write(c.File("answered"), "")
		time.Sleep(time.Minute)
	case "flood":
		return flood(c)
	case "long line":
		_, _ = fmt.Print(strings.Repeat("x", 2*maxProgramOutput))
	default:
		fmt.Println(`{"method":"account/rateLimits/updated","params":{"rateLimits":{"primary":{"usedPercent":99,"windowDurationMins":300}}}}`)
		fmt.Println()
		fmt.Println(`{"id":2,"method":"server/request","params":{}}`)
		fmt.Println(`{"id":"other","result":{"rateLimits":{}}}`)
		fmt.Println(answer)
	}
	_, err := input.ReadString('\n')
	if err == nil {
		return 98
	}
	return 0
}

func installCodex(t *testing.T, answer string) Program {
	t.Helper()
	return Program{Binary: testcmd.Install(t, filepath.Join(t.TempDir(), "codex"), "codex", answer)}
}

func fixture(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func recordedCall(t *testing.T, program Program) programCall {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(filepath.Dir(program.Binary), "call.json"))
	if err != nil {
		t.Fatal(err)
	}
	var call programCall
	if err := json.Unmarshal(data, &call); err != nil {
		t.Fatal(err)
	}
	return call
}

func isolateTemporaryFiles(t *testing.T) (requireEmpty func()) {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, dir)
	}
	return func() {
		t.Helper()
		if entries, err := os.ReadDir(dir); err != nil || len(entries) > 0 {
			t.Errorf("temporary files left: %v, %v", entries, err)
		}
	}
}
