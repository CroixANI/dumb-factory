package main

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var (
	runnableName  = regexp.MustCompile(`^(Test|Fuzz|Example)[\pL\p{Nd}_]*$`)
	benchmarkName = regexp.MustCompile(`^Benchmark[\pL\p{Nd}_]*$`)
)

const restPackages = "rest"

type part struct {
	suite        string
	index, total int
}

func (p part) String() string {
	if p.suite == restPackages {
		return "test other packages"
	}
	return fmt.Sprintf("test %s (%d/%d)", p.suite, p.index, p.total)
}

func (p part) output() string {
	if p.suite == restPackages {
		return restPackages
	}
	return fmt.Sprintf("%s-%d", p.suite, p.index)
}

func parseShard(value string) (index, total int, err error) {
	first, second, _ := strings.Cut(value, "/")
	index, indexErr := strconv.Atoi(first)
	total, totalErr := strconv.Atoi(second)
	if indexErr != nil || totalErr != nil || index < 1 || index > total {
		return 0, 0, fmt.Errorf("invalid shard %q: want <shard>/<total> with 1 <= shard <= total", value)
	}
	return index, total, nil
}

func parseListing(listing string) ([]string, error) {
	var names []string
	seen := make(map[string]bool)
	complete := false
	for _, line := range strings.Split(listing, "\n") {
		line = strings.TrimSuffix(line, "\r")
		switch {
		case complete && line != "":
			return nil, fmt.Errorf("unexpected line after the go test -list summary: %q", line)
		case strings.HasPrefix(line, "ok  \t"):
			complete = true
		case runnableName.MatchString(line):
			if !seen[line] {
				seen[line] = true
				names = append(names, line)
			}
		case line != "" && !benchmarkName.MatchString(line):
			return nil, fmt.Errorf("unexpected line in go test -list output: %q", line)
		}
	}
	if !complete {
		return nil, errors.New("go test -list output has no final ok line")
	}
	if len(names) == 0 {
		return nil, errors.New("go test -list found no tests")
	}
	return names, nil
}

func split(names []string, total int) [][]string {
	shards := make([][]string, total)
	for i, name := range names {
		shards[i%total] = append(shards[i%total], name)
	}
	return shards
}

func runPattern(names []string) string {
	return "^(" + strings.Join(names, "|") + ")$"
}
