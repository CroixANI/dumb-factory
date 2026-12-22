package acp

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"dumb-factory/internal/testcmd"
)

func TestMain(m *testing.M) {
	testcmd.Dispatch(runHeadless)
	os.Exit(m.Run())
}

func runHeadless(c testcmd.Command) int {
	args := strings.Join(c.Args, " ")
	for _, bad := range []string{"submit_review", "--attempt-dir", "--mcp"} {
		if strings.Contains(args, bad) {
			return 1
		}
	}
	if !strings.Contains(args, "--json-schema") {
		return 2
	}
	fmt.Println(`{"type":"result","structured_output":{"status":"success","prUrl":null,"summary":"fixed"}}`)
	return 0
}
