package repocmd

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"dumb-factory/internal/hostcmd"
)

func worktreeStatus(ctx context.Context, dir string) (map[string]string, error) {
	out, err := hostcmd.Git(ctx, dir, "--no-optional-locks", "status", "--porcelain=v2", "-z",
		"--untracked-files=all", "--no-renames", "--ignore-submodules=none")
	if err != nil {
		return nil, err
	}
	return parseStatus(out)
}

func parseStatus(raw string) (map[string]string, error) {
	entries := map[string]string{}
	for _, entry := range strings.Split(raw, "\x00") {
		if entry == "" {
			continue
		}
		fields := 0
		switch entry[0] {
		case '1':
			fields = 9
		case 'u':
			fields = 11
		case '?':
			fields = 2
		default:
			return nil, fmt.Errorf("unexpected status entry %q", entry)
		}
		parts := strings.SplitN(entry, " ", fields)
		if len(parts) != fields || parts[fields-1] == "" {
			return nil, fmt.Errorf("malformed status entry %q", entry)
		}
		entries[parts[fields-1]] = entry
	}
	return entries, nil
}

func changedPaths(before, after map[string]string) []string {
	var changed []string
	for path, entry := range after {
		if before[path] != entry {
			changed = append(changed, path)
		}
	}
	for path := range before {
		if _, ok := after[path]; !ok {
			changed = append(changed, path)
		}
	}
	slices.Sort(changed)
	return changed
}
