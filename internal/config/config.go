// Package config loads, saves, and interactively creates the dumb-factory
// configuration file (~/.config/dumb-factory/config.json).
package config

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// DefaultConfigPath is the canonical location of the config file.
const DefaultConfigPath = "~/.config/dumb-factory/config.json"

// DefaultLogDir is the default directory where per-run coder logs are saved.
const DefaultLogDir = "~/.local/state/dumb-factory/logs"

// DefaultPollInterval is the default number of seconds between polling cycles.
const DefaultPollInterval = 30

// DefaultSlots is the default number of parallel worker slots.
const DefaultSlots = 1

// DefaultArchiveSkill is the default relative path inside the repo to the
// skill file used to archive OpenSpec changes for a completed Milestone.
const DefaultArchiveSkill = ".agents/skills/archive-milestone/SKILL.md"

// Config holds all persistent settings for dumb-factory.
type Config struct {
	Repo          string `json:"repo"`                  // "owner/repo"
	Coder         string `json:"coder"`                 // e.g. "claude"
	WorkflowSkill string `json:"workflow_skill"`        // relative path inside repo to skill/prompt file
	PollInterval  int    `json:"poll_interval"`         // seconds between issue polls
	IssueLabel    string `json:"issue_label,omitempty"` // optional label filter (e.g. "agent:ready")
	LogDir        string `json:"log_dir,omitempty"`     // directory for per-run coder transcripts
	Slots         int    `json:"slots,omitempty"`       // number of parallel worker slots (default 1)

	// Opt-in lifecycle automation (all disabled by default).
	AutoCloseFeatures   bool   `json:"auto_close_features,omitempty"`   // close type:feature issues once all child tasks are closed
	AutoCloseMilestone  bool   `json:"auto_close_milestone,omitempty"`  // close completed release/* Milestones
	AutoArchiveOpenSpec bool   `json:"auto_archive_openspec,omitempty"` // archive active OpenSpec changes via PR before closing a Milestone
	ArchiveSkill        string `json:"archive_skill,omitempty"`         // relative path inside repo to the archive skill file
}

// EffectiveArchiveSkill returns the trimmed ArchiveSkill, or DefaultArchiveSkill when empty.
func (c *Config) EffectiveArchiveSkill() string {
	if s := strings.TrimSpace(c.ArchiveSkill); s != "" {
		return s
	}
	return DefaultArchiveSkill
}

// EffectivePollInterval returns PollInterval if positive, or DefaultPollInterval.
func (c *Config) EffectivePollInterval() int {
	if c.PollInterval <= 0 {
		return DefaultPollInterval
	}
	return c.PollInterval
}

// EffectiveSlots returns Slots if positive, or DefaultSlots.
func (c *Config) EffectiveSlots() int {
	if c.Slots <= 0 {
		return DefaultSlots
	}
	return c.Slots
}

// EffectiveLogDir returns the expanded log directory path, falling back to DefaultLogDir.
func (c *Config) EffectiveLogDir() string {
	dir := strings.TrimSpace(c.LogDir)
	if dir == "" {
		dir = DefaultLogDir
	}
	return ExpandHome(dir)
}

// Load reads and parses the config file at the given expanded path.
// Returns (nil, nil) when the file does not exist; the caller should
// then call RunSetup to create one.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return &cfg, nil
}

// Save writes cfg as indented JSON to path, creating parent directories as needed.
// The file is written with 0600 permissions (owner-read/write only).
func Save(path string, cfg *Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

// RunSetup walks the user through an interactive first-run configuration and
// saves the result to path.
func RunSetup(path string) (*Config, error) {
	fmt.Println("No config found. Let's set up dumb-factory.")
	r := bufio.NewReader(os.Stdin)

	cfg := Config{
		PollInterval: DefaultPollInterval,
		LogDir:       DefaultLogDir,
		Slots:        DefaultSlots,
	}

	cfg.Repo = readLine(r, "GitHub repo (owner/repo): ")
	cfg.Coder = readLine(r, "Coder binary (e.g. claude): ")
	cfg.WorkflowSkill = readLine(r, "Skill file path inside repo (e.g. .agents/skills/implement-issue/SKILL.md): ")
	cfg.IssueLabel = readLine(r, "Required issue label filter (optional, e.g. agent:ready): ")

	raw := readLine(r, fmt.Sprintf("Poll interval in seconds [%d]: ", cfg.PollInterval))
	if raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			return nil, fmt.Errorf("invalid poll interval %q", raw)
		}
		cfg.PollInterval = n
	}

	raw = readLine(r, fmt.Sprintf("Parallel worker slots [%d]: ", cfg.Slots))
	if raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			return nil, fmt.Errorf("invalid slots %q (must be an integer >= 1)", raw)
		}
		cfg.Slots = n
	}

	if err := Save(path, &cfg); err != nil {
		return nil, err
	}
	fmt.Printf("Config saved to %s\n", path)
	return &cfg, nil
}

// ExpandHome replaces a leading "~/" with the user's home directory.
func ExpandHome(path string) string {
	if !strings.HasPrefix(path, "~/") {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}
	return filepath.Join(home, path[2:])
}

// readLine prints question, reads one line from r, and returns the trimmed text.
func readLine(r *bufio.Reader, question string) string {
	fmt.Print(question)
	line, _ := r.ReadString('\n')
	return strings.TrimSpace(line)
}
