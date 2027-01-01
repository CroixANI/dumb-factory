package main

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
)

const usage = "usage: go run ./scripts/testshard [-record <file>] (delivery|git|root <shard>/<total>)|rest [go test flags]"

const (
	shortMode = "short"
	fullMode  = "full"
)

var shardedPackages = map[string]string{
	"delivery": "dumb-factory/internal/delivery",
	"git":      "dumb-factory/internal/git",
	"root":     "dumb-factory",
}

type suite struct {
	packages map[string]string
	list     func(args ...string) (string, error)
	run      func(args ...string) error
}

func main() {
	start := time.Now()
	if len(os.Args) > 1 && os.Args[1] == "budget" {
		os.Exit(checkBudget(os.Args[2:], os.Stdout))
	}
	s := suite{packages: shardedPackages, list: goOutput, run: goRun}
	os.Exit(s.measure(os.Args[1:], func() time.Duration { return time.Since(start) }))
}

func (s suite) measure(args []string, elapsed func() time.Duration) int {
	flags := flag.NewFlagSet("testshard", flag.ContinueOnError)
	path := flags.String("record", "", "write the time and the exit code of the test command to this `file`")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	selected, testFlags, err := s.parsePart(flags.Args())
	if err != nil {
		log.Print(err)
		return 2
	}
	err = s.execute(selected, testFlags)
	if err != nil {
		log.Print(err)
	}
	code := exitCode(err)
	if *path != "" {
		entry := record{Job: selected.String(), Mode: testMode(testFlags), Seconds: elapsed().Seconds(), ExitCode: code, Attempt: runAttempt()}
		if err := entry.write(*path); err != nil {
			log.Printf("write the test time: %v", err)
		}
	}
	return code
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() > 0 {
		return exit.ExitCode()
	}
	return 1
}

func runAttempt() int {
	attempt, err := strconv.Atoi(os.Getenv("GITHUB_RUN_ATTEMPT"))
	if err != nil {
		return 0
	}
	return attempt
}

func testMode(flags []string) string {
	if slices.Contains(flags, "-short") {
		return shortMode
	}
	return fullMode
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

func (s suite) parsePart(args []string) (part, []string, error) {
	if len(args) == 0 {
		return part{}, nil, errors.New(usage)
	}
	if args[0] == restPackages {
		return part{suite: restPackages}, args[1:], nil
	}
	if s.packages[args[0]] == "" || len(args) < 2 {
		return part{}, nil, errors.New(usage)
	}
	index, total, err := parseShard(args[1])
	return part{suite: args[0], index: index, total: total}, args[2:], err
}

func (s suite) execute(selected part, flags []string) error {
	if selected.suite == restPackages {
		return s.runRest(flags)
	}
	return s.runShard(s.packages[selected.suite], selected.index, selected.total, flags)
}

func (s suite) runShard(pkg string, index, total int, flags []string) error {
	listing, err := s.list(testArgs(flags, "-list", ".", pkg)...)
	if err != nil {
		return err
	}
	names, err := parseListing(listing)
	if err != nil {
		return err
	}
	shard := split(names, total)[index-1]
	if len(shard) == 0 {
		return fmt.Errorf("shard %d/%d of %s has no tests", index, total, pkg)
	}
	log.Printf("shard %d/%d runs %d of %d tests in %s", index, total, len(shard), len(names), pkg)
	return s.run(testArgs(flags, "-run", runPattern(shard), pkg)...)
}

func (s suite) runRest(flags []string) error {
	listing, err := s.list("list", "./...")
	if err != nil {
		return err
	}
	packages := strings.Fields(listing)
	for _, pkg := range s.packages {
		index := slices.Index(packages, pkg)
		if index < 0 {
			return fmt.Errorf("go list ./... does not contain the sharded package %s", pkg)
		}
		packages = slices.Delete(packages, index, index+1)
	}
	if len(packages) == 0 {
		return errors.New("go list ./... contains only the sharded packages")
	}
	return s.run(testArgs(flags, packages...)...)
}

func testArgs(flags []string, rest ...string) []string {
	return append(append([]string{"test"}, flags...), rest...)
}
