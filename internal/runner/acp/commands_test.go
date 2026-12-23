package acp

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"dumb-factory/internal/testcmd"
)

func TestMain(m *testing.M) {
	testcmd.Dispatch(func(c testcmd.Command) int {
		switch c.Mode {
		case "coder", "edit-turn":
			return runCoderPeer(c)
		case "session":
			return runSessionPeer(c)
		}
		return runHeadless(c)
	})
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
