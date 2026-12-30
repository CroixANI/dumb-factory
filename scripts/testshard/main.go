package main

import (
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"slices"
	"strings"
)

const shardedPackage = "dumb-factory/internal/delivery"

type suite struct {
	pkg  string
	list func(args ...string) (string, error)
	run  func(args ...string) error
}

func main() {
	s := suite{pkg: shardedPackage, list: goOutput, run: goRun}
	if err := s.execute(os.Args[1:]); err != nil {
		log.Fatal(err)
	}
}

func goOutput(args ...string) (string, error) {
	cmd := exec.Command("go", args...)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("go %s: %w\n%s", strings.Join(args, " "), err, out)
	}
	return string(out), nil
}

func goRun(args ...string) error {
	cmd := exec.Command("go", args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

func (s suite) execute(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: go run ./scripts/testshard <shard>/<total>|rest [go test flags]")
	}
	if args[0] == "rest" {
		return s.runRest(args[1:])
	}
	index, total, err := parseShard(args[0])
	if err != nil {
		return err
	}
	return s.runShard(index, total, args[1:])
}

func (s suite) runShard(index, total int, flags []string) error {
	listing, err := s.list(testArgs(flags, "-list", ".", s.pkg)...)
	if err != nil {
		return err
	}
	names, err := parseListing(listing)
	if err != nil {
		return err
	}
	shard := split(names, total)[index-1]
	if len(shard) == 0 {
		return fmt.Errorf("shard %d/%d of %s has no tests", index, total, s.pkg)
	}
	log.Printf("shard %d/%d runs %d of %d tests in %s", index, total, len(shard), len(names), s.pkg)
	return s.run(testArgs(flags, "-run", runPattern(shard), s.pkg)...)
}

func (s suite) runRest(flags []string) error {
	listing, err := s.list("list", "./...")
	if err != nil {
		return err
	}
	packages := strings.Fields(listing)
	index := slices.Index(packages, s.pkg)
	if index < 0 {
		return fmt.Errorf("go list ./... does not contain the sharded package %s", s.pkg)
	}
	packages = slices.Delete(packages, index, index+1)
	if len(packages) == 0 {
		return fmt.Errorf("no packages other than %s", s.pkg)
	}
	return s.run(testArgs(flags, packages...)...)
}

func testArgs(flags []string, rest ...string) []string {
	return append(append([]string{"test"}, flags...), rest...)
}
