package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"dumb-factory/internal/jsonwire"
	"dumb-factory/internal/launch"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/shutdown"
)

const (
	maxFrame      = 1 << 20
	shutdownGrace = 2 * time.Second
)

type object = map[string]any

type MCPServer struct {
	Name    string   `json:"name"`
	Command string   `json:"command"`
	Args    []string `json:"args"`
	Env     []EnvVar `json:"env"`
}

type EnvVar struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type Attempt struct {
	verifiedDir                        os.FileInfo
	HostChecks                         bool
	Dir, MergeBase, Head, Assignment   string
	Paths                              map[string]bool
	Server                             MCPServer
	Binary, Model, Effort, SkillDigest string
}

type Launcher func(context.Context, Attempt, ...string) (*exec.Cmd, error)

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

func Run(parent context.Context, a Attempt, launch Launcher) error {
	return run(parent, a, reviewPolicy, launch, nil, &Report{})
}

func run(parent context.Context, a Attempt, policy sessionPolicy, launch Launcher, gate turnGate, report *Report) error {
	if err := policy.validateAssignment(a.Assignment); err != nil {
		return err
	}
	if err := shutdown.Admit(parent); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(parent, operationTimeout)
	defer cancel()
	s, err := openSession(ctx, a, policy, launch, report)
	if err != nil {
		return err
	}
	if err := s.prompt(ctx, a.Assignment, gate, report); err != nil {
		_ = s.close()
		return err
	}
	report.Attempt.FailurePhase = "shutdown"
	err = s.close()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func (p sessionPolicy) validateAssignment(assignment string) error {
	limit := 16 << 10
	if p == coderPolicy {
		limit = maxFrame
	}
	if assignment == "" || len(assignment) > limit || !utf8.ValidString(assignment) {
		return errors.New("invalid ACP assignment")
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
	gate   turnGate
	Attempt
	ctx         context.Context
	input       io.Writer
	frames      chan frame
	next        int
	session     string
	model       string
	expected    []configOption
	policy      sessionPolicy
	checkout    os.FileInfo
	editsActive bool
	usage       sessionUsage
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

func encodeFrame(msg object) ([]byte, error) {
	msg["jsonrpc"] = "2.0"
	data, err := json.Marshal(msg)
	if err != nil {
		return nil, err
	}
	if len(data) >= maxFrame {
		return nil, errors.New("oversized ACP request")
	}
	return append(data, '\n'), nil
}

func (c *client) send(msg object) error {
	data, err := encodeFrame(msg)
	if err != nil {
		return err
	}
	_, err = c.input.Write(data)
	return err
}

func (c *client) submitPrompt(msg object) error {
	data, err := encodeFrame(msg)
	if err != nil {
		return err
	}
	if err := launch.Admit(c.ctx, func() error { return nil }); err != nil {
		return err
	}
	if _, err := c.input.Write(data); err != nil {
		return err
	}
	launch.Called(c.ctx)
	return nil
}

func (c *client) call(method string, params object, result any) error {
	c.report.Attempt.FailurePhase = method
	c.next++
	send := c.send
	if method == "session/prompt" {
		send = c.submitPrompt
	}
	if err := send(object{"id": c.next, "method": method, "params": params}); err != nil {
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
						c.report.usage(failure.Data.Usage, failure.Data.Cost)
					}
					if providerQuota(f.Error) {
						return &runner.QuotaError{Provider: runner.ProviderAntigravity, Role: c.policy.role(), Model: c.model, Reason: runner.QuotaReasonUsageLimit, ObservedAt: time.Now()}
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
		if p.Update.CurrentModeID != c.policy.modeID() {
			return errors.New("ACP session mode changed")
		}
	case "config_option_update":
		if len(c.expected) > 0 && !c.effectiveSettings(p.Update.settings) {
			return errors.New("ACP effective settings changed")
		}
		c.useModel(p.Update.settings)
	case "available_commands_update", "session_info_update":
	case "usage_update":
		if c.report.Attempt.FailurePhase == "session/prompt" {
			c.report.observe(c.usage.observe(newReading(p.Update.Usage, p.Update.Cost)))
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

func (o configOption) offers(value string) bool {
	for _, opt := range o.Options {
		if opt.Value == value {
			return true
		}
	}
	return false
}

func (s settings) targets(policy sessionPolicy, model, effort string) ([]configOption, error) {
	options := make(map[string]configOption)
	for _, o := range s.ConfigOptions {
		switch o.ID {
		case "mode", "model", "effort", "thought_level":
			if _, seen := options[o.ID]; seen {
				return nil, errors.New("duplicate ACP setting")
			}
			options[o.ID] = o
		}
	}
	level := "effort"
	if _, ok := options["thought_level"]; ok {
		if _, ambiguous := options["effort"]; ambiguous {
			return nil, errors.New("ambiguous ACP effort")
		}
		level = "thought_level"
	}
	models := options["model"]
	if model != "" && len(models.Options) > 0 && !models.offers(model) && level == "thought_level" {
		var family, suffix string
		if i := strings.LastIndexByte(model, '-'); i > 0 {
			family, suffix = model[:i], model[i+1:]
		}
		if !models.offers(family) || !options[level].offers(suffix) || (effort != "" && effort != suffix) {
			return nil, errors.New("unsupported ACP model or effort")
		}
		model, effort = family, suffix
	}
	want := []configOption{{ID: "mode", CurrentValue: policy.modeID()}, {ID: "model", CurrentValue: model}, {ID: level, CurrentValue: effort}}
	if policy == coderPolicy {
		for _, target := range want {
			option, ok := options[target.ID]
			if !ok || (target.CurrentValue != "" && len(option.Options) > 0 && !option.offers(target.CurrentValue)) {
				return nil, errors.New("unsupported ACP coder setting")
			}
		}
	}
	return want, nil
}

func (s settings) matches(want []configOption) bool {
	for _, o := range want {
		if o.CurrentValue != "" && s.value(o.ID) != o.CurrentValue {
			return false
		}
	}
	return true
}

func (c *client) effectiveSettings(s settings) bool {
	if c.policy == coderPolicy {
		if _, err := s.targets(coderPolicy, s.value("model"), s.value(c.expected[2].ID)); err != nil {
			return false
		}
	}
	return s.matches(c.expected)
}

func (c *client) useModel(s settings) {
	if model := s.value("model"); model != "" {
		c.model = model
	}
}

func (c *client) handshake() error {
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
	want, err := session.targets(c.policy, c.Model, c.Effort)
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
	if c.policy == coderPolicy {
		for i, o := range want {
			if o.CurrentValue == "" {
				want[i].CurrentValue = effective.value(o.ID)
				if want[i].CurrentValue == "" {
					return errors.New("missing effective ACP coder setting")
				}
			}
		}
	}
	c.expected = want
	if !c.effectiveSettings(effective) {
		return errors.New("ACP effective settings mismatch")
	}
	c.useModel(effective)
	c.report.Model = metricLabel(c.model)
	c.report.Attempt.Effort = metricLabel(effective.value(want[2].ID))
	return nil
}

func (c *client) turn(assignment string) (err error) {
	c.usage.startTurn()
	if c.gate != nil {
		defer func() { err = c.gate.finish(err) }()
	}
	var result struct {
		StopReason, TurnID string
		Usage              usage
		Cost               cost
	}
	if c.policy == coderPolicy {
		if !c.sameCheckout() {
			return errors.New("ACP coder checkout changed")
		}
		c.editsActive = true
		defer func() { c.editsActive = false }()
	}
	if err := c.call("session/prompt", object{"sessionId": c.session, "prompt": []object{{"type": "text", "text": assignment}}}, &result); err != nil {
		return err
	}
	c.report.usage(result.Usage, result.Cost)
	c.report.Attempt.TurnID = correlationID(result.TurnID)
	if result.StopReason != "end_turn" {
		return errors.New("incomplete ACP turn")
	}
	if c.gate != nil {
		c.report.Attempt.FailurePhase = "submission"
	}
	return nil
}
