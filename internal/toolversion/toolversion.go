package toolversion

import (
	"context"
	"slices"
	"strings"
	"sync"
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
	var readers sync.WaitGroup
	for i, tool := range tools {
		readers.Add(1)
		go func(index int, tool string) {
			defer readers.Done()
			versions[index].Version = readOne(deadline, timeout, tool)
		}(i, tool)
	}
	readers.Wait()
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
