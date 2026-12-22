package main

import (
	"os"
	"testing"

	"dumb-factory/internal/git"
)

// Git launches a private copy of the running executable, which is the
// package test binary during integration tests.
func TestMain(m *testing.M) {
	if code, hook := git.RunPreservedPushHook(); hook {
		os.Exit(code)
	}
	if os.Getenv("DF_RUNTIME_PATH_FIXTURE") == "1" {
		os.Exit(runPathFixture())
	}
	os.Exit(m.Run())
}
