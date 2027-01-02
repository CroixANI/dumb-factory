package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"dumb-factory/internal/runner"
)

const (
	turnStartMethod     = "turn/start"
	turnStartedMethod   = "turn/started"
	turnCompletedMethod = "turn/completed"
	turnInterruptMethod = "turn/interrupt"
	itemStartedMethod   = "item/started"
	itemCompletedMethod = "item/completed"
	textInput           = "text"
	inProgressStatus    = "inProgress"
	completedStatus     = "completed"
	failedStatus        = "failed"
	interruptedStatus   = "interrupted"
	maxEarlyEvents      = 32
	maxTurnItems        = 4096
	maxItemIDBytes      = 1 << 18
)

var (
	errTurn                = errors.New("unexpected Codex App Server turn event")
	errTurnIdentity        = errors.New("event from another Codex App Server thread or turn")
	errTurnFailed          = errors.New("failed Codex App Server turn")
	errTurnInterrupted     = errors.New("interrupted Codex App Server turn")
	errUnauthorizedRequest = errors.New("unauthorized Codex App Server request")
)

type Turn struct {
	ID         string
	Submission runner.Submission
}

type turnInput struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type turnStartParams struct {
	ThreadID string      `json:"threadId"`
	Input    []turnInput `json:"input"`
	Effort   string      `json:"effort,omitempty"`
}

type turnInterruptParams struct {
	ThreadID string `json:"threadId"`
	TurnID   string `json:"turnId"`
}

type turnInfo struct {
	Items     json.RawMessage `json:"items"`
	ID        string          `json:"id"`
	ItemsView string          `json:"itemsView"`
	Status    string          `json:"status"`
	Error     json.RawMessage `json:"error"`
}

func (t turnInfo) hasItemsArray() bool {
	return len(t.Items) > 0 && t.Items[0] == '['
}

type turnStartResult struct {
	Turn turnInfo `json:"turn"`
}

type eventScope struct {
	ThreadID *string `json:"threadId"`
	TurnID   *string `json:"turnId"`
}

type itemInfo struct {
	ID        string          `json:"id"`
	Type      string          `json:"type"`
	Server    string          `json:"server"`
	Tool      string          `json:"tool"`
	Status    string          `json:"status"`
	Command   json.RawMessage `json:"command"`
	Arguments json.RawMessage `json:"arguments"`
	Result    json.RawMessage `json:"result"`
	Error     json.RawMessage `json:"error"`
}

func (item itemInfo) hasIdentity() bool {
	return strings.TrimSpace(item.ID) != "" && strings.TrimSpace(item.Type) != ""
}

type errorDetails struct {
	Message *string `json:"message"`
}

type lifecycleEvent struct {
	ThreadID  string          `json:"threadId"`
	TurnID    string          `json:"turnId"`
	Turn      *turnInfo       `json:"turn"`
	Item      *itemInfo       `json:"item"`
	WillRetry *bool           `json:"willRetry"`
	Error     json.RawMessage `json:"error"`
}

type arrival struct {
	m  message
	at time.Time
}

type turnState struct {
	conn    *conn
	thread  string
	id      string
	early   []arrival
	started bool
	done    bool
	outcome error
	items   map[string]bool
	idBytes int
	gate    *submissionGate
	usage   *usageMeter
	rec     *recorder
}

func (s *session) runTurn(ctx context.Context, prompt string) (Turn, error) {
	t := &turnState{
		conn: s.server.conn, thread: s.thread.ID, items: make(map[string]bool),
		gate: newSubmissionGate(s.attempt), usage: s.usage, rec: s.rec,
	}
	s.server.watch(ctx)
	err := t.run(ctx, prompt, s.thread.Effort)
	if err == nil {
		s.server.finish()
		err = t.outcome
		if drainErr := t.conn.drain(ctx, t.handle); drainErr != nil {
			err = errors.Join(err, fmt.Errorf("finish Codex App Server turn: %w", drainErr))
		}
	}
	if ctx.Err() != nil {
		err = s.stopTurn(t, context.Cause(ctx))
	}
	if err == nil {
		s.rec.phase(phaseShutdown)
	}
	err = errors.Join(err, s.server.close())
	if err == nil && ctx.Err() != nil {
		err = errors.Join(fmt.Errorf("stop Codex App Server turn: %w", context.Cause(ctx)), s.revoke())
	}
	if err != nil {
		return Turn{}, errors.Join(err, cleanupAttempt(s.attempt))
	}
	s.rec.phase(phaseSubmission)
	submission, err := t.gate.consume()
	if ctx.Err() != nil {
		return Turn{}, errors.Join(fmt.Errorf("stop Codex App Server turn: %w", context.Cause(ctx)), err)
	}
	if err != nil {
		return Turn{}, err
	}
	return Turn{ID: t.id, Submission: submission}, nil
}

func (s *session) stopTurn(t *turnState, cause error) error {
	err := errors.Join(fmt.Errorf("stop Codex App Server turn: %w", cause), s.revoke())
	if t.id != "" && !t.done {
		_ = t.conn.sendUnanswered(turnInterruptMethod, turnInterruptParams{ThreadID: t.thread, TurnID: t.id})
	}
	s.server.abort()
	t.conn.drainAfterCancel(t.observeUsage)
	return err
}

func (s *session) revoke() error {
	if err := s.attempt.Revoke(); err != nil {
		return fmt.Errorf("revoke Codex submission: %w", err)
	}
	return nil
}

func (t *turnState) run(ctx context.Context, prompt, effort string) error {
	params := turnStartParams{ThreadID: t.thread, Input: []turnInput{{Type: textInput, Text: prompt}}, Effort: effort}
	var result turnStartResult
	if err := t.conn.call(ctx, turnStartMethod, params, &result, t.handle); err != nil {
		return fmt.Errorf("start Codex App Server turn: %w", err)
	}
	if !result.Turn.hasItemsArray() {
		return t.conn.fail(errMalformed)
	}
	if result.Turn.ID == "" || result.Turn.Status != inProgressStatus {
		return t.conn.fail(fmt.Errorf("%w: turn response", errTurn))
	}
	if err := t.begin(result.Turn.ID); err != nil {
		return t.conn.fail(err)
	}
	for !t.done {
		m, err := t.conn.receive(ctx)
		if err != nil {
			return fmt.Errorf("wait for Codex App Server turn: %w", err)
		}
		if err := t.handle(m); err != nil {
			return t.conn.fail(err)
		}
	}
	return nil
}

func (t *turnState) begin(id string) error {
	t.id = id
	t.rec.turnStarted(id)
	early := t.early
	t.early = nil
	for _, e := range early {
		if err := t.handleAt(e.m, e.at); err != nil {
			return err
		}
	}
	return nil
}

func (t *turnState) handle(m message) error {
	return t.handleAt(m, t.rec.now())
}

func (t *turnState) handleAt(m message, at time.Time) error {
	switch {
	case m.kind == serverRequest:
		return t.reject(m)
	case m.kind != notification || m.method == threadStartedMethod:
		return errUnexpectedTraffic
	}
	var scope eventScope
	if m.params != nil && json.Unmarshal(m.params, &scope) != nil {
		return t.rejectItem(m.method, nil, errMalformed)
	}
	lifecycle := isLifecycle(m.method)
	if !lifecycle && scope.ThreadID == nil && scope.TurnID == nil {
		return nil
	}
	if t.id == "" {
		if len(t.early) == maxEarlyEvents {
			return fmt.Errorf("%w: too many early events", errTurn)
		}
		t.early = append(t.early, arrival{m: m, at: at})
		return nil
	}
	if !lifecycle {
		if (scope.ThreadID != nil && *scope.ThreadID != t.thread) || (scope.TurnID != nil && *scope.TurnID != t.id) {
			return errTurnIdentity
		}
		t.observeUsage(m)
		return nil
	}
	return t.advance(m, at)
}

func (t *turnState) observeUsage(m message) {
	if t.id != "" && m.kind == notification && m.method == tokenUsageMethod && t.usage.observe(m.params, t.thread, t.id) {
		t.rec.publish()
	}
}

func (t *turnState) reject(m message) error {
	if !t.done {
		if err := t.conn.reject(m); err != nil {
			return err
		}
	}
	return errUnauthorizedRequest
}

func isLifecycle(method string) bool {
	switch method {
	case turnStartedMethod, turnCompletedMethod, itemStartedMethod, itemCompletedMethod, errorNotice:
		return true
	}
	return false
}

func (t *turnState) rejectItem(method string, item *itemInfo, err error) error {
	if method == itemStartedMethod || method == itemCompletedMethod {
		t.rec.rejectedItem(item)
	}
	return err
}

func (t *turnState) advance(m message, at time.Time) error {
	var e lifecycleEvent
	if m.params == nil || json.Unmarshal(m.params, &e) != nil {
		return t.rejectItem(m.method, nil, errMalformed)
	}
	turnEvent := m.method == turnStartedMethod || m.method == turnCompletedMethod
	turnID := e.TurnID
	if turnEvent && e.Turn != nil {
		if !e.Turn.hasItemsArray() {
			return errMalformed
		}
		turnID = e.Turn.ID
	}
	if e.ThreadID != t.thread || turnID != t.id || (turnEvent && e.Turn == nil) {
		return errTurnIdentity
	}
	if t.done {
		return t.rejectItem(m.method, e.Item, fmt.Errorf("%w: event after completion", errTurn))
	}
	switch m.method {
	case turnStartedMethod:
		return t.start(e.Turn)
	case turnCompletedMethod:
		return t.complete(e.Turn)
	case errorNotice:
		return turnError(e)
	}
	if !t.started || e.Item == nil {
		return t.rejectItem(m.method, e.Item, fmt.Errorf("%w: item outside the turn", errTurn))
	}
	if !e.Item.hasIdentity() {
		return t.rejectItem(m.method, e.Item, fmt.Errorf("%w: missing item ID or type", errTurn))
	}
	completed, known := t.items[e.Item.ID]
	if m.method == itemStartedMethod {
		if err := t.track(e.Item.ID, known); err != nil {
			return t.rejectItem(m.method, e.Item, err)
		}
		t.rec.itemStarted(*e.Item, at)
		return t.gate.start(*e.Item)
	}
	if !known || completed {
		return t.rejectItem(m.method, e.Item, fmt.Errorf("%w: unmatched item completion", errTurn))
	}
	t.items[e.Item.ID] = true
	t.rec.itemCompleted(*e.Item, at)
	return t.gate.complete(*e.Item)
}

func (t *turnState) track(id string, known bool) error {
	if known {
		return fmt.Errorf("%w: repeated item start", errTurn)
	}
	if len(t.items) == maxTurnItems || t.idBytes+len(id) > maxItemIDBytes {
		return fmt.Errorf("%w: too many items", errTurn)
	}
	t.items[id] = false
	t.idBytes += len(id)
	return nil
}

func turnError(e lifecycleEvent) error {
	var details errorDetails
	if e.WillRetry == nil || len(e.Error) == 0 || json.Unmarshal(e.Error, &details) != nil || details.Message == nil {
		return errMalformed
	}
	if !*e.WillRetry {
		return fmt.Errorf("%w: non-retryable error", errTurnFailed)
	}
	return nil
}

func (t *turnState) start(turn *turnInfo) error {
	if t.started || turn.Status != inProgressStatus {
		return fmt.Errorf("%w: turn start", errTurn)
	}
	t.started = true
	return nil
}

func (t *turnState) complete(turn *turnInfo) error {
	if !t.started {
		return fmt.Errorf("%w: completion before the turn start", errTurn)
	}
	failed := turn.Error != nil && string(turn.Error) != "null"
	switch {
	case turn.Status == completedStatus && !failed:
		t.outcome = t.gate.finish(*turn)
	case turn.Status == completedStatus || turn.Status == failedStatus:
		t.outcome = errTurnFailed
	case turn.Status == interruptedStatus:
		t.outcome = errTurnInterrupted
	default:
		return fmt.Errorf("%w: turn status", errTurn)
	}
	t.done = true
	return nil
}
