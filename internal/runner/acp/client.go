// Package acp runs one bounded Agent Client Protocol review turn over stdio.
package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"dumb-factory/internal/git"
	"dumb-factory/internal/jsonwire"
	"dumb-factory/internal/runner"
)

const (
	maxFrame = 1 << 20
	shutdown = 2 * time.Second
)

type object = map[string]any

// MCPServer describes the trusted host's single per-attempt stdio submission child.
type MCPServer struct {
	Name    string   `json:"name"`
	Command string   `json:"command"`
	Args    []string `json:"args"`
	Env     []EnvVar `json:"env"`
}

// EnvVar is an explicit ACP stdio server environment entry.
type EnvVar struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Attempt is prepared by the host for one verified checkout. Paths are literal,
// inventory-verified regular files (including paths deleted since MergeBase).
type Attempt struct {
	Dir, MergeBase, Head, Assignment   string
	Paths                              map[string]bool
	Server                             MCPServer
	Binary, Model, Effort, SkillDigest string
}

// Launcher prepares a process without starting it. Run owns cancellation so the
// peer receives session/cancel before the shutdown deadline.
type Launcher func(context.Context, Attempt, ...string) (*exec.Cmd, error)

// NativeCommand uses the configured Antigravity installation and its own sandbox.
func NativeCommand(ctx context.Context, a Attempt, args ...string) (*exec.Cmd, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if a.Binary == "" || !filepath.IsAbs(a.Dir) {
		return nil, errors.New("invalid ACP executable or working directory")
	}
	cmd := exec.Command(a.Binary, append(args, "--include-default-customizations=false")...)
	cmd.Dir = a.Dir
	return cmd, nil
}

// Run completes only the transport turn. A caller must separately validate the
// submission, inspection and revisions before using any verdict.
func Run(parent context.Context, a Attempt, launch Launcher) error {
	return run(parent, a, launch, nil, &Report{})
}

func run(parent context.Context, a Attempt, launch Launcher, gate *reviewGate, report *Report) error {
	if launch == nil {
		return errors.New("missing ACP launcher")
	}
	if !filepath.IsAbs(a.Dir) || !git.IsCommitID(a.Head) || !git.IsCommitID(a.MergeBase) {
		return errors.New("invalid ACP checkout")
	}
	if a.Assignment == "" || len(a.Assignment) > 16<<10 || !utf8.ValidString(a.Assignment) {
		return errors.New("invalid ACP assignment")
	}
	if a.Server.Name == "" || !filepath.IsAbs(a.Server.Command) {
		return errors.New("invalid ACP submission server")
	}
	if a.Server.Args == nil {
		a.Server.Args = []string{}
	}
	if a.Server.Env == nil {
		a.Server.Env = []EnvVar{}
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Minute)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	report.Attempt.FailurePhase = "launch"
	cmd, err := launch(ctx, a, "acp", "--sandbox")
	if err != nil {
		return fmt.Errorf("prepare ACP command: %w", err)
	}
	if cmd == nil {
		return errors.New("missing ACP process")
	}
	input, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	defer func() { _ = input.Close() }()
	output, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	defer func() { _ = output.Close() }()
	// A nil Stderr connects directly to the null device, independent of stdout.
	cmd.Stderr = nil
	if err = cmd.Start(); err != nil {
		return fmt.Errorf("start ACP: %w", err)
	}
	c := client{report: report, Attempt: a, gate: gate, input: input, frames: make(chan frame), ctx: ctx}
	stopped := make(chan struct{})
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		readFrames(output, c.frames, stopped)
	}()
	// The supervisor also bounds writes if a peer stops consuming its stdin.
	kill := func() {
		_ = cmd.Process.Kill()
		_ = input.Close()
		_ = output.Close()
	}
	stopWatch := context.AfterFunc(ctx, func() {
		timer := time.NewTimer(shutdown)
		defer timer.Stop()
		select {
		case <-stopped:
		case <-timer.C:
			kill()
		}
	})
	defer stopWatch()
	turnErr := c.turn()
	if turnErr == nil {
		report.Attempt.FailurePhase = "shutdown"
	}
	timer := time.AfterFunc(shutdown, kill)
	defer timer.Stop()
	if turnErr != nil && c.session != "" {
		err := c.send(object{"method": "session/cancel", "params": object{"sessionId": c.session}})
		if err == nil && errors.Is(turnErr, errDenied) {
			// A concurrent request may already be on the wire. Answer it by ID
			// while the peer acknowledges cancellation. The denial stays terminal.
			c.finishPermissions()
		}
	}
	_ = input.Close()
	if turnErr == nil {
		// Any frame after the final response makes the turn ambiguous.
		f := <-c.frames
		if !errors.Is(f.err, io.EOF) {
			turnErr = errors.New("unexpected ACP output after end_turn")
		}
	}
	close(stopped)
	_ = output.Close()
	<-readerDone
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if turnErr != nil {
		return turnErr
	}
	if waitErr != nil {
		return fmt.Errorf("ACP shutdown: %w", waitErr)
	}
	return nil
}

type frame struct {
	JSONRPC               string
	ID                    json.RawMessage
	Method                string
	Params, Result, Error json.RawMessage
	err                   error
}

func readFrames(r io.Reader, frames chan<- frame, stopped <-chan struct{}) {
	reader := bufio.NewReaderSize(r, maxFrame+1)
	for {
		line, err := reader.ReadSlice('\n')
		var f frame
		switch {
		case errors.Is(err, io.EOF) && len(line) > 0:
			f.err = io.ErrUnexpectedEOF
		case err != nil:
			f.err = err
		default:
			d := json.NewDecoder(bytes.NewReader(line))
			d.UseNumber()
			if !utf8.Valid(line) || json.Unmarshal(line, &f) != nil || f.JSONRPC != "2.0" || !jsonwire.UniqueKeys(d, true) {
				f.err = errors.New("malformed ACP frame")
			}
		}
		select {
		case frames <- f:
		case <-stopped:
			return
		}
		if f.err != nil {
			return
		}
	}
}

type client struct {
	report *Report
	gate   *reviewGate
	Attempt
	ctx      context.Context
	input    io.Writer
	frames   chan frame
	next     int
	session  string
	expected []configOption
}

func (c *client) finishPermissions() {
	for {
		select {
		case <-c.ctx.Done():
			return
		case f := <-c.frames:
			if f.err != nil {
				return
			}
			if f.Method == "session/update" && c.validateUpdate(f) == nil {
				continue
			}
			if f.Method != "session/request_permission" || f.Result != nil || f.Error != nil {
				return
			}
			if err := c.permission(f); err != nil && !errors.Is(err, errDenied) {
				return
			}
		}
	}
}

func (c *client) send(msg object) error {
	msg["jsonrpc"] = "2.0"
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	if len(data) >= maxFrame {
		return errors.New("oversized ACP request")
	}
	_, err = c.input.Write(append(data, '\n'))
	return err
}

func (c *client) call(method string, params object, result any) error {
	c.report.Attempt.FailurePhase = method
	c.next++
	if err := c.send(object{"id": c.next, "method": method, "params": params}); err != nil {
		return err
	}
	for {
		select {
		case <-c.ctx.Done():
			return c.ctx.Err()
		case f := <-c.frames:
			if f.err != nil {
				return fmt.Errorf("read ACP %s: %w", method, f.err)
			}
			switch {
			case f.Method == "":
				if string(f.ID) != strconv.Itoa(c.next) || f.Params != nil {
					return errors.New("invalid ACP response")
				}
				if method == "session/prompt" && f.Result == nil && f.Error != nil {
					var failure struct {
						Data struct {
							Usage usage
							Cost  cost
						}
					}
					if json.Unmarshal(f.Error, &failure) == nil {
						c.report.usage(failure.Data.Usage)
						c.report.cost(failure.Data.Cost)
					}
					if providerQuota(f.Error) {
						return &runner.QuotaError{Provider: runner.ProviderAntigravity, Role: "reviewer", Reason: runner.QuotaReasonUsageLimit, ObservedAt: time.Now()}
					}
				}
				if f.Error != nil || len(f.Result) == 0 || f.Result[0] != '{' {
					return errors.New("invalid ACP response")
				}
				return json.Unmarshal(f.Result, result)
			case f.Method == "session/request_permission" && method == "session/prompt" && f.Result == nil && f.Error == nil:
				if err := c.permission(f); err != nil {
					return err
				}
			case f.Method == "session/update":
				if err := c.validateUpdate(f); err != nil {
					return err
				}
			default:
				return errors.New("unexpected ACP method")
			}
		}
	}
}

// Require an explicit upstream Google RPC quota violation in the correlated
// prompt error. Resource exhaustion or a process exit alone is ambiguous.
func providerQuota(raw json.RawMessage) bool {
	var rpc struct {
		Code    *int
		Message string
		Data    struct {
			Error struct {
				Code    int
				Status  string
				Details []struct {
					Type       string `json:"@type"`
					Violations []struct{ Subject string }
				}
			}
		}
	}
	if len(raw) == 0 || json.Unmarshal(raw, &rpc) != nil || rpc.Code == nil || rpc.Message == "" ||
		rpc.Data.Error.Code != 429 || rpc.Data.Error.Status != "RESOURCE_EXHAUSTED" {
		return false
	}
	for _, d := range rpc.Data.Error.Details {
		if d.Type == "type.googleapis.com/google.rpc.QuotaFailure" {
			for _, v := range d.Violations {
				if v.Subject != "" {
					return true
				}
			}
		}
	}
	return false
}

func (c *client) validateUpdate(f frame) error {
	var p struct {
		SessionID string
		Update    toolUpdate
	}
	if f.ID != nil || f.Result != nil || f.Error != nil || json.Unmarshal(f.Params, &p) != nil || c.session == "" || p.SessionID != c.session {
		return errors.New("invalid ACP update")
	}
	switch p.Update.SessionUpdate {
	case "current_mode_update":
		if p.Update.CurrentModeID != "plan" {
			return errors.New("ACP left plan mode")
		}
	case "config_option_update":
		if len(c.expected) > 0 && !p.Update.matches(c.expected) {
			return errors.New("ACP settings changed during review")
		}
	case "available_commands_update", "session_info_update":
		// UI metadata carries no permission or inspection evidence.
	case "usage_update":
		if c.report.Attempt.FailurePhase == "session/prompt" {
			c.report.usage(p.Update.Usage)
			c.report.cost(p.Update.Cost)
		}
	case "tool_call_update":
		if c.gate != nil {
			if err := c.gate.update(c.ctx, p.Update); err != nil {
				return err
			}
		}
		if c.report.Attempt.FailurePhase == "session/prompt" {
			switch p.Update.Status {
			case "completed":
				c.report.Attempt.ToolsCompleted++
			case "failed":
				c.report.Attempt.ToolsFailed++
			}
		}
	case "agent_message_chunk", "agent_thought_chunk", "tool_call", "plan":
	default:
		return errors.New("unexpected ACP session update")
	}
	return nil
}

type configOption struct {
	ID, CurrentValue string
	Options          []struct{ Value string }
}
type settings struct{ ConfigOptions []configOption }

func (s settings) value(id string) string {
	value := ""
	found := false
	for _, o := range s.ConfigOptions {
		if o.ID == id {
			if found {
				return ""
			}
			found = true
			value = o.CurrentValue
		}
	}
	return value
}

// Antigravity 1.6.1 advertises a model family and a separate thought_level.
// Accept a combined CLI name only when both advertised values agree.
func (s settings) targets(model, effort string) ([]configOption, error) {
	level := "effort"
	seen := make(map[string]bool)
	var models, levels map[string]bool
	for _, o := range s.ConfigOptions {
		if o.ID != "effort" && o.ID != "thought_level" && o.ID != "model" && o.ID != "mode" {
			continue
		}
		if seen[o.ID] {
			return nil, errors.New("duplicate ACP setting")
		}
		seen[o.ID] = true
		values := make(map[string]bool)
		for _, opt := range o.Options {
			values[opt.Value] = true
		}
		switch o.ID {
		case "model":
			models = values
		case "thought_level":
			level, levels = o.ID, values
		}
	}
	if seen["effort"] && seen["thought_level"] {
		return nil, errors.New("ambiguous ACP effort")
	}
	if model != "" && len(models) > 0 && !models[model] && level == "thought_level" {
		var family, suffix string
		if i := strings.LastIndexByte(model, '-'); i > 0 {
			family, suffix = model[:i], model[i+1:]
		}
		if !models[family] || !levels[suffix] || (effort != "" && effort != suffix) {
			return nil, errors.New("unsupported ACP model or effort")
		}
		model, effort = family, suffix
	}
	return []configOption{{ID: "mode", CurrentValue: "plan"}, {ID: "model", CurrentValue: model}, {ID: level, CurrentValue: effort}}, nil
}

func (s settings) matches(want []configOption) bool {
	for _, o := range want {
		if o.CurrentValue != "" && s.value(o.ID) != o.CurrentValue {
			return false
		}
	}
	return true
}

func (c *client) turn() error {
	var init struct {
		ProtocolVersion int
		AgentInfo       struct{ Version string }
	}
	if err := c.call("initialize", object{"protocolVersion": 1, "clientCapabilities": object{}}, &init); err != nil {
		return err
	}
	c.report.Attempt.Version = metricLabel(init.AgentInfo.Version)
	if init.ProtocolVersion != 1 {
		return errors.New("unsupported ACP protocol")
	}
	var session struct {
		SessionID string
		settings
	}
	if err := c.call("session/new", object{"cwd": c.Dir, "mcpServers": []MCPServer{c.Server}}, &session); err != nil {
		return err
	}
	if session.SessionID == "" {
		return errors.New("missing ACP session")
	}
	c.session = session.SessionID
	c.report.Attempt.SessionID = correlationID(c.session)
	want, err := session.targets(c.Model, c.Effort)
	if err != nil {
		return err
	}
	effective := session.settings
	for _, o := range want {
		if o.CurrentValue == "" || effective.value(o.ID) == o.CurrentValue {
			continue
		}
		effective = settings{}
		if err := c.call("session/set_config_option", object{"sessionId": c.session, "configId": o.ID, "value": o.CurrentValue}, &effective); err != nil {
			return err
		}
	}
	if !effective.matches(want) {
		return errors.New("ACP effective settings mismatch")
	}
	c.expected = want
	c.report.Model = metricLabel(effective.value("model"))
	c.report.Attempt.Effort = metricLabel(effective.value(want[2].ID))
	var result struct {
		StopReason, TurnID string
		Usage              usage
		Cost               cost
	}
	if err := c.call("session/prompt", object{"sessionId": c.session, "prompt": []object{{"type": "text", "text": c.Assignment}}}, &result); err != nil {
		return err
	}
	c.report.usage(result.Usage)
	c.report.cost(result.Cost)
	c.report.Attempt.TurnID = correlationID(result.TurnID)
	if result.StopReason != "end_turn" {
		return errors.New("incomplete ACP turn")
	}
	if c.gate != nil {
		c.report.Attempt.FailurePhase = "submission"
		return c.gate.endTurn()
	}
	return nil
}
