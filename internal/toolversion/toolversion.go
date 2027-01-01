package toolversion

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode"

	"dumb-factory/internal/hostcmd"
)

const (
	Unknown        = "unknown"
	DefaultTimeout = 5 * time.Second
	MaxLength      = 120
	versionFlag    = "--version"
	waitDelay      = 500 * time.Millisecond
)

type Version struct {
	Name    string
	Version string
}

func Tools(agentBinaries ...string) []string {
	tools := []string{"git", "gh"}
	for _, binary := range agentBinaries {
		binary = strings.TrimSpace(binary)
		if binary != "" && !slices.Contains(tools, binary) {
			tools = append(tools, binary)
		}
	}
	return tools
}

type reading struct {
	index   int
	version string
}

func Read(ctx context.Context, timeout time.Duration, tools []string) []Version {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	versions := make([]Version, len(tools))
	for i, tool := range tools {
		versions[i] = Version{Name: tool, Version: Unknown}
	}
	if len(tools) == 0 {
		return versions
	}
	deadline, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	readings := make(chan reading, len(tools))
	for i, tool := range tools {
		go func(index int, tool string) {
			readings <- reading{index: index, version: readOne(deadline, timeout, tool)}
		}(i, tool)
	}
	for range tools {
		select {
		case r := <-readings:
			versions[r.index].Version = r.version
		case <-deadline.Done():
			return versions
		}
	}
	return versions
}

func readOne(ctx context.Context, timeout time.Duration, tool string) string {
	out, err := hostcmd.Run(ctx, hostcmd.Options{Timeout: timeout, WaitDelay: waitDelay}, tool, versionFlag)
	if err != nil {
		return Unknown
	}
	return Clean(out)
}

func Clean(output string) string {
	line, _, _ := strings.Cut(output, "\n")
	var kept []rune
	for _, r := range line {
		if !unicode.IsPrint(r) {
			continue
		}
		if len(kept) == MaxLength {
			break
		}
		kept = append(kept, r)
	}
	version := strings.TrimSpace(string(kept))
	if version == "" {
		return Unknown
	}
	return version
}
