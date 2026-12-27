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

type codexCall struct {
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
	if c.Mode == "agy" {
		return runAgy(c)
	}
	if c.Mode != "codex" {
		return 99
	}
	call := codexCall{Args: c.Args}
	var err error
	call.Dir, err = os.Getwd()
	testcmd.Must(err)
	entries, err := os.ReadDir(".")
	testcmd.Must(err)
	call.Entries = len(entries)
	fmt.Fprintln(os.Stderr, "MARKER-STDERR")
	input := bufio.NewReader(os.Stdin)
	receive := func(times int) {
		for i := 0; i < times; i++ {
			line, err := input.ReadString('\n')
			testcmd.Must(err)
			call.Requests += line
		}
		data, err := json.Marshal(call)
		testcmd.Must(err)
		testcmd.Write(c.File("call.tmp"), string(data))
		testcmd.Must(os.Rename(c.File("call.tmp"), c.File("call.json")))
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
		time.Sleep(time.Minute)
	case "flood":
		line := `{"method":"account/updated","params":{"text":"` + strings.Repeat("x", 1000) + `"}}`
		for written := 0; ; written += len(line) {
			if _, err := fmt.Println(line); err != nil {
				return 1
			}
			if written > 16*maxProgramOutput && !testcmd.Exists(c.File("drained")) {
				testcmd.Write(c.File("drained"), "")
			}
		}
	case "long line":
		_, _ = fmt.Print(strings.Repeat("x", 2*maxProgramOutput))
	default:
		fmt.Println(`{"method":"account/rateLimits/updated","params":{"rateLimits":{"primary":{"usedPercent":99,"windowDurationMins":300}}}}`)
		fmt.Println()
		fmt.Println(`{"id":2,"method":"server/request","params":{}}`)
		fmt.Println(`{"id":"other","result":{"rateLimits":{}}}`)
		fmt.Println(answer)
	}
	_, err = input.ReadString('\n')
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

func recordedCall(t *testing.T, program Program) codexCall {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(filepath.Dir(program.Binary), "call.json"))
	if err != nil {
		t.Fatal(err)
	}
	var call codexCall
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
