package main

import (
	_ "embed"
	"strings"
	"testing"
)

//go:embed testdata/ci-targets.golden
var ciTargetsOutput string

//go:embed testdata/binary-targets.golden
var binaryTargetsOutput string

func TestTargetLists(t *testing.T) {
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"targets"}, ciTargetsOutput},
		{[]string{"targets", "1.2.3-rc.1"}, binaryTargetsOutput},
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
