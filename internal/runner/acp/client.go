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
	Dir, MergeBase, Head, Assignment string
	Paths                            map[string]bool
	Server                           MCPServer
	Model, Effort, SkillDigest       string
}

// Sandbox prepares an unstarted, isolated command for the supplied agy arguments.
// Implementations must verify read-only mounts, tool/network and private-data
// isolation, disable inherited servers and helpers, and contain descendants for
// the lifetime of the peer. An unqualified platform must return an error.
// Run owns session cancellation and the shutdown deadline. The command should
// let Run send session/cancel before terminating the peer on context cancellation.
type Sandbox func(context.Context, Attempt, ...string) (*exec.Cmd, error)

// Run completes only the transport turn. A caller must separately validate the
// submission, inspection and revisions before using any verdict.
func Run(parent context.Context, a Attempt, sandbox Sandbox) error {
	return run(parent, a, sandbox, nil, &Report{})
}

func run(parent context.Context, a Attempt, sandbox Sandbox, gate *reviewGate, report *Report) error {
	if sandbox == nil {
		return errors.New("ACP read-only isolation unavailable")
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
	cmd, err := sandbox(ctx, a, "acp", "--sandbox")
	if err != nil {
		return fmt.Errorf("prepare ACP isolation: %w", err)
	}
	if cmd == nil {
		return errors.New("missing isolated ACP process")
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
	ctx     context.Context
	input   io.Writer
	frames  chan frame
	next    int
	session string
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
	if p.Update.SessionUpdate == "usage_update" && c.report.Attempt.FailurePhase == "session/prompt" {
		c.report.usage(p.Update.Usage)
		c.report.cost(p.Update.Cost)
	}
	if p.Update.SessionUpdate == "tool_call_update" {
		switch p.Update.Status {
		case "completed":
			c.report.Attempt.ToolsCompleted++
		case "failed":
			c.report.Attempt.ToolsFailed++
		}
	}
	if c.gate != nil && p.Update.SessionUpdate == "tool_call_update" {
		return c.gate.update(c.ctx, p.Update)
	}
	switch p.Update.SessionUpdate {
	case "agent_message_chunk", "agent_thought_chunk", "tool_call", "tool_call_update", "plan", "usage_update":
		return nil
	default:
		return errors.New("unexpected ACP session update")
	}
}

type configOption struct{ ID, CurrentValue string }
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
	want := []configOption{{"mode", "plan"}, {"model", c.Model}, {"effort", c.Effort}}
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
	for _, o := range want {
		if o.CurrentValue != "" && effective.value(o.ID) != o.CurrentValue {
			return errors.New("ACP effective settings mismatch")
		}
	}
	c.report.Model = metricLabel(effective.value("model"))
	c.report.Attempt.Effort = metricLabel(effective.value("effort"))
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
