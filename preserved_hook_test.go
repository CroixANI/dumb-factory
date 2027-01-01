package main

import (
	"os"
	"testing"

	"dumb-factory/internal/git"
	"dumb-factory/internal/testcmd"
)

func TestMain(m *testing.M) {
	testcmd.Dispatch(func(c testcmd.Command) int {
		if answerVersion(c) {
			return 0
		}
		if c.Mode == "resume-peer" {
			os.Args = append([]string{c.Path, "-test.run=^TestResumeE2EExecutable$", "--", c.Data[0]}, c.Args...)
			return m.Run()
		}
		return runCLICommand(c)
	})
	if code, hook := git.RunPreservedPushHook(); hook {
		os.Exit(code)
	}
	if os.Getenv("DF_RUNTIME_PATH_FIXTURE") == "1" {
		os.Exit(runPathFixture())
	}
	os.Exit(m.Run())
}
