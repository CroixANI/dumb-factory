package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

var ErrCommandSourceInLinkedWorktree = errors.New("configuration with repository commands is inside a linked worktree")

const DefaultCheckTimeout = 600 * time.Second

const maxCheckTimeoutSeconds = 86400

const forbiddenCheckProgramRunes = ",()*"

type RepositoryConfig struct {
	SetupCommands [][]string `json:"setup_commands,omitempty"`
	Checks        []Check    `json:"checks,omitempty"`
	CheckTimeout  int        `json:"check_timeout,omitempty"`
}

type Check struct {
	Name string   `json:"name"`
	Run  []string `json:"run"`
}

func (r *RepositoryConfig) UnmarshalJSON(data []byte) error {
	var raw struct {
		SetupCommands [][]string      `json:"setup_commands"`
		Checks        []Check         `json:"checks"`
		CheckTimeout  json.RawMessage `json:"check_timeout"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("decode repository: %w", err)
	}
	timeout, err := parseCheckTimeout(raw.CheckTimeout)
	if err != nil {
		return err
	}
	*r = RepositoryConfig{SetupCommands: raw.SetupCommands, Checks: raw.Checks, CheckTimeout: timeout}
	return nil
}

func parseCheckTimeout(raw json.RawMessage) (int, error) {
	text := string(bytes.TrimSpace(raw))
	if text == "" || text == "null" {
		return 0, nil
	}
	seconds, err := strconv.Atoi(text)
	if err != nil || seconds < 0 || seconds > maxCheckTimeoutSeconds {
		return 0, fmt.Errorf("repository.check_timeout must be a whole number of seconds from 1 through %d, or 0 for the default, got %s", maxCheckTimeoutSeconds, text)
	}
	return seconds, nil
}

func (r *RepositoryConfig) EffectiveCheckTimeout() time.Duration {
	if r == nil || r.CheckTimeout <= 0 {
		return DefaultCheckTimeout
	}
	return time.Duration(r.CheckTimeout) * time.Second
}

func (r *RepositoryConfig) DeclaresCommands() bool {
	return r != nil && (len(r.SetupCommands) > 0 || len(r.Checks) > 0)
}

func (r *RepositoryConfig) DeclaredSetupCommands() [][]string {
	if r == nil {
		return nil
	}
	return r.SetupCommands
}

func (r *RepositoryConfig) DeclaredChecks() []Check {
	if r == nil {
		return nil
	}
	return r.Checks
}

func (r *RepositoryConfig) CheckPrograms() []string {
	var programs []string
	for _, check := range r.DeclaredChecks() {
		if len(check.Run) > 0 && !slices.Contains(programs, check.Run[0]) {
			programs = append(programs, check.Run[0])
		}
	}
	return programs
}

func (r *RepositoryConfig) validate() error {
	if r == nil {
		return nil
	}
	for i, args := range r.SetupCommands {
		if err := validateArgs(fmt.Sprintf("repository.setup_commands[%d]", i), args); err != nil {
			return err
		}
	}
	names := make(map[string]int, len(r.Checks))
	for i, check := range r.Checks {
		field := fmt.Sprintf("repository.checks[%d]", i)
		if strings.TrimSpace(check.Name) == "" {
			return fmt.Errorf("%s.name must not be empty", field)
		}
		if first, ok := names[check.Name]; ok {
			return fmt.Errorf("%s.name %q duplicates repository.checks[%d].name", field, check.Name, first)
		}
		names[check.Name] = i
		if err := validateArgs(field+".run", check.Run); err != nil {
			return err
		}
		if err := validateCheckProgram(field+".run[0]", check.Run[0]); err != nil {
			return err
		}
	}
	return nil
}

func validateArgs(field string, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("%s must be a non-empty argument array", field)
	}
	if strings.TrimSpace(args[0]) == "" {
		return fmt.Errorf("%s[0] must name a program", field)
	}
	return nil
}

func validateCheckProgram(field, program string) error {
	for _, r := range program {
		if unicode.IsSpace(r) || unicode.IsControl(r) || strings.ContainsRune(forbiddenCheckProgramRunes, r) {
			return fmt.Errorf("%s %q contains %q and cannot form one exact permission rule", field, program, r)
		}
	}
	name := strings.ToLower(program[strings.LastIndexAny(program, `/\`)+1:])
	switch strings.TrimSuffix(name, ".exe") {
	case "git", "gh":
		return fmt.Errorf("%s %q is refused: a check cannot run git or gh", field, program)
	}
	return nil
}

func CheckCommandSource(path string, linkedWorktrees []string) error {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return fmt.Errorf("resolve configuration path %s: %w", path, err)
	}
	if resolved, err = filepath.Abs(resolved); err != nil {
		return fmt.Errorf("resolve configuration path %s: %w", path, err)
	}
	ancestors := directoryAncestors(filepath.Dir(resolved))
	for _, worktree := range linkedWorktrees {
		info, err := os.Stat(worktree)
		if err != nil {
			continue
		}
		for _, ancestor := range ancestors {
			if os.SameFile(ancestor, info) {
				return fmt.Errorf("%w: %s resolves to %s inside linked worktree %s; keep a configuration that declares commands in the main checkout or outside the repository",
					ErrCommandSourceInLinkedWorktree, path, resolved, worktree)
			}
		}
	}
	return nil
}

func directoryAncestors(dir string) []os.FileInfo {
	var out []os.FileInfo
	for {
		if info, err := os.Stat(dir); err == nil {
			out = append(out, info)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return out
		}
		dir = parent
	}
}
