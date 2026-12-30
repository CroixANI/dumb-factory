package config

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"dumb-factory/internal/atomicfile"
	"dumb-factory/internal/repoid"
)

const DefaultConfigPath = "~/.config/dumb-factory/config.json"

const DefaultLogDir = "~/.local/state/dumb-factory/logs"

const DefaultPollInterval = 30

const DefaultSlots = 1

const MaxSlots = 64

const DefaultWorkflowSkill = ".agents/skills/implement-issue/SKILL.md"

const DefaultArchiveSkill = ".agents/skills/archive-milestone/SKILL.md"

const DefaultReviewSkill = ".agents/skills/review-pr/SKILL.md"

const DefaultMaxReviewRounds = 3

const (
	ProviderClaude      = "claude"
	ProviderAntigravity = "antigravity"
	ProviderCodex       = "codex"
)

type AgentConfig struct {
	Transport string `json:"transport,omitempty"`
	Provider  string `json:"provider,omitempty"`
	Binary    string `json:"binary,omitempty"`
	Model     string `json:"model,omitempty"`
	Effort    string `json:"effort,omitempty"`
	Skill     string `json:"skill,omitempty"`
}

type agentFields AgentConfig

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

func IsSupportedProvider(provider string) bool {
	switch provider {
	case ProviderClaude, ProviderAntigravity, ProviderCodex:
		return true
	}
	return false
}

func isJSONString(data []byte) bool {
	trimmed := bytes.TrimSpace(data)
	return len(trimmed) > 0 && trimmed[0] == '"'
}

func (a *AgentConfig) UnmarshalJSON(data []byte) error {
	if isJSONString(data) {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return fmt.Errorf("decode agent string: %w", err)
		}
		*a = agentConfigFromString(s)
		return nil
	}
	var p agentFields
	if err := json.Unmarshal(data, &p); err != nil {
		return fmt.Errorf("decode agent object: %w", err)
	}
	*a = AgentConfig(p)
	return a.validateTransport("coder")
}

func (a AgentConfig) EffectiveTransport() string {
	if a.Transport == "" {
		return "headless"
	}
	return a.Transport
}

func (a AgentConfig) validateTransport(role string) error {
	switch a.EffectiveTransport() {
	case "headless":
		return nil
	case "acp":
		if a.EffectiveProvider() == ProviderAntigravity {
			return nil
		}
	}
	return fmt.Errorf("unsupported %s transport %q for provider %q", role, a.Transport, a.EffectiveProvider())
}

func (a AgentConfig) IsZero() bool {
	return strings.TrimSpace(a.Provider) == "" && strings.TrimSpace(a.Binary) == ""
}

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
	if provider := canonicalProvider(strings.TrimSpace(name)); IsSupportedProvider(provider) {
		return provider
	}
	return name
}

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

func (a AgentConfig) ResolvedCoder() AgentConfig {
	return a.resolved(a.EffectiveProvider())
}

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

type ReviewerConfig struct {
	AgentConfig
	MaxRounds int `json:"max_rounds,omitempty"`
}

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
		agentFields
		MaxRounds int `json:"max_rounds"`
	}
	if err := json.Unmarshal(data, &p); err != nil {
		return fmt.Errorf("decode reviewer object: %w", err)
	}
	*r = ReviewerConfig{
		AgentConfig: AgentConfig(p.agentFields),
		MaxRounds:   p.MaxRounds,
	}
	return r.validateTransport("reviewer")
}

func (r *ReviewerConfig) EffectiveTransport() string {
	if r == nil {
		return "headless"
	}
	return r.AgentConfig.EffectiveTransport()
}

func (r *ReviewerConfig) Enabled() bool {
	return r != nil && !r.IsZero()
}

func (r *ReviewerConfig) EffectiveSkill() string {
	return r.skillRef().LegacyPath()
}

func (r *ReviewerConfig) EffectiveMaxRounds() int {
	if r == nil || r.MaxRounds <= 0 {
		return DefaultMaxReviewRounds
	}
	return r.MaxRounds
}

type Config struct {
	Repo            string          `json:"repo"`
	Coder           AgentConfig     `json:"coder"`
	Reviewer        *ReviewerConfig `json:"reviewer,omitempty"`
	WorkflowSkill   string          `json:"workflow_skill,omitempty"`
	PollInterval    int             `json:"poll_interval"`
	IssueLabel      string          `json:"issue_label,omitempty"`
	LogDir          string          `json:"log_dir,omitempty"`
	Slots           int             `json:"slots,omitempty"`
	MaxOpenIssuePRs int             `json:"max_open_issue_prs,omitempty"`
	CoderTimeout    int             `json:"coder_timeout,omitempty"`

	HoldFailedIssues bool `json:"hold_failed_issues,omitempty"`

	AutoCloseFeatures   bool   `json:"auto_close_features,omitempty"`
	AutoCloseMilestone  bool   `json:"auto_close_milestone,omitempty"`
	AutoArchiveOpenSpec bool   `json:"auto_archive_openspec,omitempty"`
	ArchiveSkill        string `json:"archive_skill,omitempty"`
	CompareArchivePlans bool   `json:"compare_archive_plans,omitempty"`

	HumanReviewLogins []string `json:"human_review_logins,omitempty"`

	ProviderLimits *ProviderLimitsConfig `json:"provider_limits,omitempty"`

	Repository *RepositoryConfig `json:"repository,omitempty"`

	CoderLabelPairs []CoderPair `json:"coder_label_pairs,omitempty"`
}

func (c *Config) EffectiveWorkflowSkill() string {
	return newSkillRef(SkillImplementIssue, c.WorkflowSkill).LegacyPath()
}

func (c *Config) EffectiveArchiveSkill() string {
	return newSkillRef(SkillArchiveMilestone, c.ArchiveSkill).LegacyPath()
}

func (c *Config) EffectivePollInterval() int {
	if c.PollInterval <= 0 {
		return DefaultPollInterval
	}
	return c.PollInterval
}

func (c *Config) EffectiveSlots() int {
	if c.Slots <= 0 {
		return DefaultSlots
	}
	return c.Slots
}

func ValidateSlots(n int) error {
	if n < 1 || n > MaxSlots {
		return fmt.Errorf("slots must be between 1 and %d, got %d", MaxSlots, n)
	}
	return nil
}

func (c *Config) EffectiveLogDir() string {
	dir := strings.TrimSpace(c.LogDir)
	if dir == "" {
		dir = DefaultLogDir
	}
	return ExpandHome(dir)
}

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
	if cfg.MaxOpenIssuePRs < 0 {
		return nil, fmt.Errorf("max_open_issue_prs must be nonnegative, got %d", cfg.MaxOpenIssuePRs)
	}
	if cfg.CoderTimeout < 0 || cfg.CoderTimeout > maxCoderTimeoutMinutes {
		return nil, fmt.Errorf("coder_timeout must be between 0 and %d minutes, got %d", maxCoderTimeoutMinutes, cfg.CoderTimeout)
	}
	if err := validateHumanReviewLogins(cfg.HumanReviewLogins); err != nil {
		return nil, err
	}
	if err := cfg.ProviderLimits.validate(); err != nil {
		return nil, err
	}
	if err := cfg.Repository.validate(); err != nil {
		return nil, err
	}
	if err := validateCoderLabelPairs(cfg.CoderLabelPairs); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func Save(path string, cfg *Config) error {
	return save(path, cfg, os.Rename)
}

func Create(path string, cfg *Config) error {
	return save(path, cfg, atomicfile.PublishNew)
}

func save(path string, cfg *Config, publish func(string, string) error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(path, data, publish)
}

func RunSetup(path string) (*Config, error) {
	return runSetup(path, os.Stdin)
}

func runSetup(path string, input io.Reader) (*Config, error) {
	fmt.Println("No config found. Let's set up dumb-factory.")
	r := bufio.NewReader(input)

	cfg := Config{
		PollInterval: DefaultPollInterval,
		LogDir:       DefaultLogDir,
		Slots:        DefaultSlots,
	}

	repo, err := readLine(r, "GitHub repo (owner/repo)")
	if err != nil {
		return nil, err
	}
	if !repoid.Valid(repo) {
		return nil, errors.New("invalid GitHub repository, expected owner/repo")
	}
	cfg.Repo = repo

	coder, err := readLine(r, "Coder binary (e.g. claude)")
	if err != nil {
		return nil, err
	}
	if coder == "" {
		return nil, errors.New("coder binary is required")
	}
	cfg.Coder = agentConfigFromString(coder)

	cfg.WorkflowSkill, err = readLine(r, "Skill file path inside repo (optional, leave empty for the default implement-issue skill)")
	if err != nil {
		return nil, err
	}
	cfg.IssueLabel, err = readLine(r, "Required issue label filter (optional, e.g. agent:ready)")
	if err != nil {
		return nil, err
	}

	raw, err := readLine(r, fmt.Sprintf("Poll interval in seconds [%d]", cfg.PollInterval))
	if err != nil {
		return nil, err
	}
	if raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || !validPollInterval(n) {
			return nil, fmt.Errorf("invalid poll interval %q", raw)
		}
		cfg.PollInterval = n
	}

	raw, err = readLine(r, fmt.Sprintf("Parallel worker slots [%d]", cfg.Slots))
	if err != nil {
		return nil, err
	}
	if raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid slots %q (must be an integer between 1 and %d)", raw, MaxSlots)
		}
		if err := ValidateSlots(n); err != nil {
			return nil, err
		}
		cfg.Slots = n
	}

	if err := Create(path, &cfg); err != nil {
		return nil, err
	}
	fmt.Printf("Config saved to %s\n", path)
	return &cfg, nil
}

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

func readLine(r *bufio.Reader, question string) (string, error) {
	fmt.Print(question, ": ")
	line, err := r.ReadString('\n')
	if err != nil {
		return "", fmt.Errorf("read %s: %w", question, err)
	}
	return strings.TrimSpace(line), nil
}
