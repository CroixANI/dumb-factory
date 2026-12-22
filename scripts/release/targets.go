package main

import (
	"errors"
	"fmt"
	"io"
)

type target struct {
	goos, goarch string
}

var releaseTargets = []target{
	{"linux", "amd64"},
	{"linux", "arm64"},
	{"darwin", "arm64"},
	{"darwin", "amd64"},
	{"windows", "amd64"},
}

func (t target) filename(version string) string {
	name := "dumb-factory-" + version + "-" + t.goos + "-" + t.goarch
	if t.goos == "windows" {
		name += ".exe"
	}
	return name
}

func writeTargets(out io.Writer, args []string) error {
	if len(args) == 0 || args[0] != "targets" || len(args) > 2 {
		return errors.New("usage: go run ./scripts/release targets [version]")
	}
	if len(args) == 2 && !releaseTag.MatchString("release/"+args[1]) {
		return errors.New("invalid release version")
	}
	for _, t := range releaseTargets {
		line := t.goos + " " + t.goarch
		if len(args) == 2 {
			line += " " + t.filename(args[1])
		}
		if _, err := fmt.Fprintln(out, line); err != nil {
			return err
		}
	}
	return nil
}
