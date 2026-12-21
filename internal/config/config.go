// Package config loads, saves, and interactively creates the dumb-factory
// configuration file (~/.config/dumb-factory/config.json).
package config

import (
	"bufio"
	"bytes"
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

// DefaultReviewSkill is the default relative path inside the repo to the
// skill file used by the automated PR reviewer.
const DefaultReviewSkill = ".agents/skills/review-pr/SKILL.md"

// DefaultMaxReviewRounds is the default maximum number of review/fix rounds.
const DefaultMaxReviewRounds = 3

// Canonical harness provider names returned by AgentConfig.EffectiveProvider.
const (
	ProviderClaude      = "claude"
	ProviderAntigravity = "antigravity"
	ProviderCodex       = "codex"
)

// AgentConfig describes a headless coding-agent harness (coder or reviewer).
//
// In config.json it may be written either as a legacy JSON string holding the
// executable name (e.g. "claude") or as a JSON object with the fields below.
type AgentConfig struct {
	Provider string `json:"provider,omitempty"` // "claude" | "antigravity" | "agy" | "codex"
	Binary   string `json:"binary,omitempty"`   // optional executable name or path override
	Model    string `json:"model,omitempty"`    // optional model passed to the harness
	Effort   string `json:"effort,omitempty"`   // optional reasoning effort passed to the harness
	Skill    string `json:"skill,omitempty"`    // optional relative path inside repo to a skill file
}

// agentConfigFromString builds an AgentConfig from a legacy string value such
// as "claude" or "/usr/local/bin/claude". The value becomes Binary, and
// Provider is set when the executable name matches a known provider.
func agentConfigFromString(s string) AgentConfig {
	s = strings.TrimSpace(s)
	if s == "" {
		return AgentConfig{}
	}
	a := AgentConfig{Binary: s}
	a.Provider = a.EffectiveProvider()
	return a
}

func normalizeProvider(name string) string {
	return canonicalProvider(strings.ToLower(strings.TrimSpace(name)))
}

func canonicalProvider(name string) string {
	if name == "agy" {
		return ProviderAntigravity
	}
	return name
}

// IsSupportedProvider reports whether provider is a canonical harness name.
func IsSupportedProvider(provider string) bool {
	switch provider {
	case ProviderClaude, ProviderAntigravity, ProviderCodex:
		return true
	}
	return false
}

// isJSONString reports whether the raw JSON value is a string literal.
func isJSONString(data []byte) bool {
	trimmed := bytes.TrimSpace(data)
	return len(trimmed) > 0 && trimmed[0] == '"'
}

// UnmarshalJSON decodes either a legacy JSON string ("claude") or a JSON object.
func (a *AgentConfig) UnmarshalJSON(data []byte) error {
	if isJSONString(data) {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return fmt.Errorf("decode agent string: %w", err)
		}
		*a = agentConfigFromString(s)
		return nil
	}
	type plain AgentConfig // drops methods to avoid recursion
	var p struct {
		plain
		Transport string `json:"transport"`
	}
	if err := json.Unmarshal(data, &p); err != nil {
		return fmt.Errorf("decode agent object: %w", err)
	}
	if p.Transport != "" && p.Transport != "headless" {
		return fmt.Errorf("unsupported coder transport %q", p.Transport)
	}
	*a = AgentConfig(p.plain)
	return nil
}

// IsZero reports whether neither Provider nor Binary is configured.
func (a AgentConfig) IsZero() bool {
	return strings.TrimSpace(a.Provider) == "" && strings.TrimSpace(a.Binary) == ""
}

// EffectiveProvider returns the canonical provider name. "agy" is normalized
// to "antigravity". When Provider is empty, the provider is inferred from the
// base name of Binary (empty if it is not a known harness). Unknown explicit
// providers are returned lower-cased.
func (a AgentConfig) EffectiveProvider() string {
	if p := normalizeProvider(a.Provider); p != "" {
		return p
	}
	if p := providerFromBinary(strings.TrimSpace(a.Binary)); IsSupportedProvider(p) {
		return p
	}
	return ""
}

func providerFromBinary(binary string) string {
	if binary == "" {
		return ""
	}
	name := strings.ToLower(filepath.Base(binary))
	if stem, ok := strings.CutSuffix(name, ".exe"); ok {
		return canonicalProvider(stem)
	}
	// Legacy configurations allowed padding around known names without .exe.
	if provider := canonicalProvider(strings.TrimSpace(name)); IsSupportedProvider(provider) {
		return provider
	}
	return name
}

// EffectiveBinary returns the explicit Binary override when set, otherwise the
// default executable for the provider: claude -> "claude",
// antigravity/agy -> "agy", codex -> "codex". Unknown provider names retain
// their original spelling.
func (a AgentConfig) EffectiveBinary() string {
	return a.binaryFor(a.EffectiveProvider())
}

func (a AgentConfig) binaryFor(provider string) string {
	if b := strings.TrimSpace(a.Binary); b != "" {
		return b
	}
	if provider == ProviderAntigravity {
		return "agy"
	}
	if IsSupportedProvider(provider) {
		return provider
	}
	return strings.TrimSpace(a.Provider)
}

// ResolvedCoder applies the Claude fallback for legacy custom coder binaries.
func (a AgentConfig) ResolvedCoder() AgentConfig {
	return a.resolved(a.EffectiveProvider())
}

// ResolvedReviewer retains unknown executable names for the reviewer to
// reject. Custom reviewer binaries require an explicit supported provider.
func (a AgentConfig) ResolvedReviewer() AgentConfig {
	p := normalizeProvider(a.Provider)
	if p == "" {
		p = providerFromBinary(strings.TrimSpace(a.Binary))
	}
	return a.resolved(p)
}

func (a AgentConfig) resolved(provider string) AgentConfig {
	if provider == "" {
		provider = ProviderClaude
	}
	a.Binary = a.binaryFor(provider)
	a.Provider = provider
	return a
}

// ReviewerConfig configures the optional automated PR reviewer agent.
type ReviewerConfig struct {
	AgentConfig
	Transport string `json:"transport,omitempty"`
	MaxRounds int    `json:"max_rounds,omitempty"` // maximum review/fix rounds (default 3)
}

// UnmarshalJSON decodes either a legacy JSON string or a JSON object. It is
// required because the embedded AgentConfig.UnmarshalJSON would otherwise be
// promoted and silently drop max_rounds.
func (r *ReviewerConfig) UnmarshalJSON(data []byte) error {
	if isJSONString(data) {
		var a AgentConfig
		if err := a.UnmarshalJSON(data); err != nil {
			return err
		}
		*r = ReviewerConfig{AgentConfig: a}
		return nil
	}
	var p struct {
		Provider  string `json:"provider"`
		Binary    string `json:"binary"`
		Model     string `json:"model"`
		Effort    string `json:"effort"`
		Skill     string `json:"skill"`
		Transport string `json:"transport"`
		MaxRounds int    `json:"max_rounds"`
	}
	if err := json.Unmarshal(data, &p); err != nil {
		return fmt.Errorf("decode reviewer object: %w", err)
	}
	*r = ReviewerConfig{
		AgentConfig: AgentConfig{
			Provider: p.Provider,
			Binary:   p.Binary,
			Model:    p.Model,
			Effort:   p.Effort,
			Skill:    p.Skill,
		},
		Transport: p.Transport,
		MaxRounds: p.MaxRounds,
	}
	switch r.EffectiveTransport() {
	case "headless":
		return nil
	case "acp":
		if r.EffectiveProvider() == ProviderAntigravity {
			return nil
		}
	}
	return fmt.Errorf("unsupported reviewer transport %q for provider %q", r.Transport, r.EffectiveProvider())
}

// EffectiveTransport selects headless review unless explicitly configured.
func (r *ReviewerConfig) EffectiveTransport() string {
	if r == nil || r.Transport == "" {
		return "headless"
	}
	return r.Transport
}

// Enabled reports whether automated review is configured: r is non-nil and
// has a non-empty provider or binary.
func (r *ReviewerConfig) Enabled() bool {
	return r != nil && !r.IsZero()
}

// EffectiveSkill returns the trimmed Skill, or DefaultReviewSkill when empty.
func (r *ReviewerConfig) EffectiveSkill() string {
	if r != nil {
		if s := strings.TrimSpace(r.Skill); s != "" {
			return s
		}
	}
	return DefaultReviewSkill
}

// EffectiveMaxRounds returns MaxRounds if positive, or DefaultMaxReviewRounds.
func (r *ReviewerConfig) EffectiveMaxRounds() int {
	if r == nil || r.MaxRounds <= 0 {
		return DefaultMaxReviewRounds
	}
	return r.MaxRounds
}

// Config holds all persistent settings for dumb-factory.
type Config struct {
	Repo          string          `json:"repo"`                  // "owner/repo"
	Coder         AgentConfig     `json:"coder"`                 // e.g. "claude" or {"provider": "claude", ...}
	Reviewer      *ReviewerConfig `json:"reviewer,omitempty"`    // optional automated PR reviewer
	WorkflowSkill string          `json:"workflow_skill"`        // relative path inside repo to skill/prompt file
	PollInterval  int             `json:"poll_interval"`         // seconds between issue polls
	IssueLabel    string          `json:"issue_label,omitempty"` // optional label filter (e.g. "agent:ready")
	LogDir        string          `json:"log_dir,omitempty"`     // directory for per-run coder transcripts
	Slots         int             `json:"slots,omitempty"`       // number of parallel worker slots (default 1)

	// Opt-in sandboxed delivery.
	CodexHostCommit  bool `json:"codex_host_commit,omitempty"`
	HoldFailedIssues bool `json:"hold_failed_issues,omitempty"`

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
	cfg.Coder = agentConfigFromString(readLine(r, "Coder binary (e.g. claude): "))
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
