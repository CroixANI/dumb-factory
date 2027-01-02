package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"dumb-factory/internal/store"
)

const (
	threadStartMethod   = "thread/start"
	threadStartedMethod = "thread/started"
	approvalNever       = "never"
	readOnlySandbox     = "read-only"
	readOnlyPolicy      = "readOnly"
	effortConfig        = "model_reasoning_effort"
	idleStatus          = "idle"
	errorNotice         = "error"
)

var (
	errThread            = errors.New("unverified Codex App Server thread")
	startupEventPrefixes = []string{"thread/", "turn/", "item/", "rawResponseItem/"}
)

type Settings struct {
	Model  string
	Effort string
}

type Thread struct {
	ID     string
	Model  string
	Effort string
}

type session struct {
	server  *server
	attempt *store.Attempt
	thread  Thread
	usage   *usageMeter
	rec     *recorder
}

type threadStartParams struct {
	Cwd            string            `json:"cwd"`
	Ephemeral      bool              `json:"ephemeral"`
	ApprovalPolicy string            `json:"approvalPolicy"`
	Sandbox        string            `json:"sandbox"`
	Model          string            `json:"model,omitempty"`
	Config         map[string]string `json:"config,omitempty"`
}

type threadInfo struct {
	ID         string            `json:"id"`
	Cwd        string            `json:"cwd"`
	Ephemeral  bool              `json:"ephemeral"`
	CLIVersion string            `json:"cliVersion"`
	Turns      []json.RawMessage `json:"turns"`
	Status     threadStatus      `json:"status"`
}

type threadStatus struct {
	Type string `json:"type"`
}

type sandboxPolicy struct {
	Type          string `json:"type"`
	NetworkAccess *bool  `json:"networkAccess"`
}

type threadStartResult struct {
	ApprovalPolicy  json.RawMessage `json:"approvalPolicy"`
	Cwd             string          `json:"cwd"`
	Model           string          `json:"model"`
	ReasoningEffort *string         `json:"reasoningEffort"`
	Sandbox         sandboxPolicy   `json:"sandbox"`
	Thread          threadInfo      `json:"thread"`
}

type threadStarted struct {
	Thread threadInfo `json:"thread"`
}

func openSession(ctx context.Context, a Attempt) (*session, error) {
	return openRecordedSession(ctx, a, newRecorder(a, ""))
}

func openRecordedSession(ctx context.Context, a Attempt, rec *recorder) (*session, error) {
	s, attempt, err := startAttempt(ctx, a)
	if err != nil {
		return nil, err
	}
	rec.launched(attempt.ID(), s.version)
	rec.phase(phaseThread)
	thread, err := s.startThread(ctx, a.Dir, a.Settings)
	if err == nil {
		rec.threadStarted(thread)
		rec.phase(phaseInventory)
		err = s.verifyInventory(ctx, thread.ID, serverName(attempt), attempt.Tool())
	}
	if err == nil && a.BeforeTurn != nil {
		err = a.BeforeTurn(ctx)
	}
	if err == nil {
		rec.phase(phaseTurn)
		rec.usage = newUsageMeter(true)
		return &session{server: s, attempt: attempt, thread: thread, usage: rec.usage, rec: rec}, nil
	}
	if closeErr := s.close(); closeErr != nil {
		err = errors.Join(err, closeErr)
	}
	return nil, errors.Join(err, cleanupAttempt(attempt))
}

func (s *server) startThread(ctx context.Context, dir string, want Settings) (Thread, error) {
	params := threadStartParams{Cwd: dir, Ephemeral: true, ApprovalPolicy: approvalNever, Sandbox: readOnlySandbox, Model: want.Model}
	if want.Effort != "" {
		params.Config = map[string]string{effortConfig: want.Effort}
	}
	var started *threadInfo
	handle := func(m message) error { return acceptThreadNotice(m, &started) }
	var result threadStartResult
	if err := s.conn.call(ctx, threadStartMethod, params, &result, handle); err != nil {
		return Thread{}, fmt.Errorf("start Codex App Server thread: %w", err)
	}
	thread, err := verifyThread(dir, s.version, want, result)
	if err != nil {
		return Thread{}, s.conn.fail(err)
	}
	for started == nil {
		m, err := s.conn.receive(ctx)
		if err != nil {
			return Thread{}, fmt.Errorf("start Codex App Server thread: %w", err)
		}
		if err := handle(m); err != nil {
			return Thread{}, s.conn.fail(err)
		}
	}
	if started.ID != thread.ID || !started.fresh(s.version) || !sameDir(dir, started.Cwd) {
		return Thread{}, s.conn.fail(fmt.Errorf("%w: started thread", errThread))
	}
	return thread, nil
}

func (t threadInfo) fresh(version string) bool {
	return t.ID != "" && t.Ephemeral && t.Turns != nil && len(t.Turns) == 0 && t.Status.Type == idleStatus && t.CLIVersion == version
}

func acceptThreadNotice(m message, started **threadInfo) error {
	if m.kind != notification {
		return errUnexpectedTraffic
	}
	if m.method != threadStartedMethod {
		return rejectStartupEvent(m.method)
	}
	if *started != nil {
		return errUnexpectedTraffic
	}
	var notice threadStarted
	if json.Unmarshal(m.params, &notice) != nil {
		return errMalformed
	}
	*started = &notice.Thread
	return nil
}

func rejectStartupEvent(method string) error {
	if method == errorNotice {
		return errUnexpectedTraffic
	}
	for _, prefix := range startupEventPrefixes {
		if strings.HasPrefix(method, prefix) {
			return errUnexpectedTraffic
		}
	}
	return nil
}

func verifyThread(dir, version string, want Settings, r threadStartResult) (Thread, error) {
	var policy string
	effort := ""
	if r.ReasoningEffort != nil {
		effort = *r.ReasoningEffort
	}
	checks := []struct {
		step string
		ok   bool
	}{
		{"thread", r.Thread.fresh(version)},
		{"working directory", sameDir(dir, r.Cwd) && sameDir(dir, r.Thread.Cwd)},
		{"approval policy", json.Unmarshal(r.ApprovalPolicy, &policy) == nil && policy == approvalNever},
		{"sandbox", r.Sandbox.Type == readOnlyPolicy && r.Sandbox.NetworkAccess != nil && !*r.Sandbox.NetworkAccess},
		{"model", r.Model != "" && (want.Model == "" || r.Model == want.Model)},
		{"effort", want.Effort == "" || effort == want.Effort},
	}
	for _, check := range checks {
		if !check.ok {
			return Thread{}, fmt.Errorf("%w: %s", errThread, check.step)
		}
	}
	return Thread{ID: r.Thread.ID, Model: r.Model, Effort: effort}, nil
}

func sameDir(dir, path string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	want, errWant := os.Stat(dir)
	got, errGot := os.Stat(path)
	return errWant == nil && errGot == nil && os.SameFile(want, got)
}
