// Package runner contains the logic for running the coder subprocess and
// watching a pull request until it merges or closes.
package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// CoderTimeout is the maximum wall-clock time a single coder run may take.
// Raise this constant if your tasks reliably need more time.
const CoderTimeout = 30 * time.Minute

// coderJSONSchema is passed inline to the coder so it returns structured output.
const coderJSONSchema = `{"type":"object","properties":{"status":{"type":"string","enum":["success","failed"]},"prUrl":{"type":["string","null"]},"branch":{"type":["string","null"]},"summary":{"type":"string"}},"required":["status","prUrl","summary"]}`

// CoderResult is what we expect back from the coder's JSON output.
type CoderResult struct {
	Status  string  `json:"status"` // "success" | "failed"
	PRUrl   *string `json:"prUrl"`
	Branch  *string `json:"branch"`
	Summary string  `json:"summary"`
}

// Coder runs a task and returns a result. The default implementation spawns
// a subprocess (e.g. claude -p). Future implementations could call an API directly.
type Coder interface {
	Run(ctx context.Context, prompt string, workDir string) (*CoderResult, error)
}

// SubprocessCoder invokes an external binary (e.g. "claude") as a subprocess.
// It satisfies the Coder interface.
type SubprocessCoder struct {
	// Binary is the path or name of the coder executable (e.g. "claude").
	Binary string
}

// Run invokes the coder binary with the prompt on stdin and returns its parsed
// JSON response. It enforces CoderTimeout via a context deadline.
func (s *SubprocessCoder) Run(ctx context.Context, prompt string, workDir string) (*CoderResult, error) {
	ctx, cancel := context.WithTimeout(ctx, CoderTimeout)
	defer cancel()

	args := []string{
		"-p",
		"--output-format", "json",
		"--json-schema", coderJSONSchema,
		"--permission-mode", "acceptEdits",
		"--allowedTools", "Read,Edit,Write,Bash(git *),Bash(gh *)",
		"--max-turns", "200",
	}
	cmd := exec.CommandContext(ctx, s.Binary, args...)
	cmd.Stdin = strings.NewReader(prompt)
	cmd.Dir = workDir
	cmd.Stderr = os.Stderr // let the coder's own logs flow through

	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s exited: %w", s.Binary, err)
	}

	// The coder may emit extra lines before the JSON object; find the first '{'.
	idx := strings.Index(string(out), "{")
	if idx < 0 {
		return nil, fmt.Errorf("no JSON object in coder output: %s", string(out))
	}
	// Use json.Decoder so it stops at the end of the first valid JSON value
	// regardless of any trailing bytes or log lines after the closing '}'.
	dec := json.NewDecoder(strings.NewReader(string(out)[idx:]))

	var resp CoderResult
	if err := dec.Decode(&resp); err != nil {
		return nil, fmt.Errorf("parse coder JSON: %w\nraw: %s", err, string(out))
	}
	return &resp, nil
}

// --- v2: Parallel workers ---
// To run multiple issues in parallel, replace the sequential loop in main.go
// with a worker pool. Each worker calls runner.RunCoder on its own issue.
// If using git worktrees, create one per slot: runner.PrepareWorktree(repoRoot, branchName)
// and pass the worktree path as the working directory to RunCoder.
// Config.Slots (default 1) controls the pool size.
// See SubprocessCoder.Run for the coder's signature.
