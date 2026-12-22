package main

import (
	"strings"
	"testing"
)

func TestTargetLists(t *testing.T) {
	const ci = `linux amd64
linux arm64
darwin arm64
darwin amd64
windows amd64
`
	const binaries = `linux amd64 dumb-factory-1.2.3-rc.1-linux-amd64
linux arm64 dumb-factory-1.2.3-rc.1-linux-arm64
darwin arm64 dumb-factory-1.2.3-rc.1-darwin-arm64
darwin amd64 dumb-factory-1.2.3-rc.1-darwin-amd64
windows amd64 dumb-factory-1.2.3-rc.1-windows-amd64.exe
`
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"targets"}, ci},
		{[]string{"targets", "1.2.3-rc.1"}, binaries},
	} {
		var out strings.Builder
		if err := writeTargets(&out, tt.args); err != nil {
			t.Fatal(err)
		}
		if out.String() != tt.want {
			t.Errorf("%v output = %q, want %q", tt.args, out.String(), tt.want)
		}
	}
}

func TestInvalidTargetArguments(t *testing.T) {
	for _, args := range [][]string{{"unknown"}, {"targets", ""}, {"targets", "../1.2.3"}, {"targets", "1.2.3", "extra"}} {
		var out strings.Builder
		if err := writeTargets(&out, args); err == nil || out.Len() != 0 {
			t.Errorf("%v returned %v and wrote %q", args, err, out.String())
		}
	}
}
