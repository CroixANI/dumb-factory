package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	ControlRequestTimeout = ResumeRequestTimeout

	controlMailboxDir  = "control-mailbox"
	controlLockFile    = "owner.lock"
	controlVersion     = 1
	maxControlDetail   = 1000
	controlLockTimeout = 2 * time.Second
	controlLockRetry   = 5 * time.Millisecond
)

var (
	ErrControlUnavailable = errors.New("no running continuous factory accepts live changes")
	ErrControlUnconfirmed = errors.New("no confirmed reply from the running factory")

	errUnsafeControlPath  = errors.New("unsafe control mailbox path")
	errInvalidControlJSON = errors.New("invalid control mailbox JSON")
)

type ControlMailbox struct {
	lock *RepoLock
	dir  resumeDir

	mu          sync.Mutex
	file        *os.File
	owner       controlOwner
	unpublished bool
	now         func() time.Time
	lastNow     time.Time
	seen        map[string]time.Time
	closed      bool
}

type ControlHandler func(context.Context, ControlRequest) ControlResult

func (l *RepoLock) StartControlMailbox(agents ControlAgents) (*ControlMailbox, error) {
	done, err := l.hold()
	if err != nil {
		return nil, err
	}
	defer done()
	l.controlMu.Lock()
	defer l.controlMu.Unlock()
	if l.control != nil {
		return nil, errors.New("control mailbox already accepting")
	}
	m, err := l.openControlMailbox(agents)
	if err != nil {
		return nil, controlError(err)
	}
	l.control = m
	return m, nil
}

func (l *RepoLock) openControlMailbox(agents ControlAgents) (*ControlMailbox, error) {
	dir, err := openMailboxDir(filepath.Dir(l.path), controlMailboxDir, maxControlJSON, true)
	if err != nil {
		return nil, err
	}
	generation, err := newResumeToken()
	if err != nil {
		return nil, err
	}
	if err := l.checkPath(); err != nil {
		return nil, err
	}
	if err := dir.remove(resumeOwnerFile); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	file, err := dir.acquireControlLock()
	if err != nil {
		return nil, err
	}
	m := &ControlMailbox{
		lock: l, dir: dir, file: file, now: time.Now, seen: make(map[string]time.Time),
		owner: controlOwner{Version: controlVersion, Repository: l.repo, Generation: generation, ControlAgents: agents},
	}
	if err := m.publish(); err != nil {
		m.releaseLock()
		return nil, err
	}
	return m, nil
}

func (m *ControlMailbox) Poll(ctx context.Context, handle ControlHandler) error {
	done, err := m.lock.hold()
	if err != nil {
		return err
	}
	defer done()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return ErrControlUnavailable
	}
	if err := m.checkOwner(); err != nil {
		return controlError(err)
	}
	if m.unpublished {
		if err := m.publish(); err != nil {
			return controlError(err)
		}
	}
	return controlError(m.process(ctx, handle))
}

func (m *ControlMailbox) Close() error {
	done, err := m.lock.hold()
	if err != nil {
		return err
	}
	defer done()
	m.lock.controlMu.Lock()
	defer m.lock.controlMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil
	}
	m.closed = true
	m.lock.control = nil
	defer m.releaseLock()
	if err := m.checkOwner(); err != nil {
		return controlError(err)
	}
	if err := m.dir.remove(resumeOwnerFile); err != nil {
		return controlError(err)
	}
	return controlError(m.process(context.Background(), func(context.Context, ControlRequest) ControlResult {
		return ControlResult{Outcome: ControlRefused, Detail: "the factory is stopping"}
	}))
}

type pendingControl struct {
	id       string
	deadline time.Time
}

func (m *ControlMailbox) process(ctx context.Context, handle ControlHandler) error {
	pending, err := m.pending()
	if err != nil {
		return err
	}
	var failures []error
	for _, request := range pending {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		failures = append(failures, m.resolve(ctx, request, handle))
	}
	return errors.Join(failures...)
}

func (m *ControlMailbox) pending() ([]pendingControl, error) {
	now := m.clock()
	for id, deadline := range m.seen {
		if !now.Before(deadline) {
			delete(m.seen, id)
		}
	}
	f, err := m.dir.open()
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	entries, err := f.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	var pending []pendingControl
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		id, deadline, ok := m.dir.pendingRequest(entry, now)
		if _, seen := m.seen[id]; ok && !seen {
			pending = append(pending, pendingControl{id: id, deadline: deadline})
		}
	}
	slices.SortFunc(pending, func(a, b pendingControl) int {
		if order := a.deadline.Compare(b.deadline); order != 0 {
			return order
		}
		return strings.Compare(a.id, b.id)
	})
	return pending, nil
}

func (m *ControlMailbox) resolve(ctx context.Context, pending pendingControl, handle ControlHandler) error {
	now := m.clock()
	if !liveResumeDeadline(now, pending.deadline) {
		return nil
	}
	var req ControlRequest
	if err := m.dir.read("request-"+pending.id+".json", &req, controlRequestFields, "role", "change"); err != nil {
		return nil
	}
	if req.Version != controlVersion || req.Generation != m.owner.Generation || req.Repository != m.owner.Repository ||
		req.ID != pending.id || !req.Deadline.Equal(pending.deadline) {
		return nil
	}
	m.seen[req.ID] = req.Deadline
	handleCtx, cancel := context.WithTimeout(ctx, req.Deadline.Sub(now))
	defer cancel()
	result := handle(handleCtx, req)
	var publishErr error
	if result.Agents != nil {
		m.owner.ControlAgents = *result.Agents
		publishErr = m.publish()
	}
	reply := controlReply{
		Version: req.Version, Generation: req.Generation, ID: req.ID, Repository: req.Repository,
		Outcome: result.Outcome, Detail: boundControlDetail(result.Detail),
	}
	return errors.Join(publishErr, m.dir.write(context.Background(), "reply-"+req.ID+".json", reply, false))
}

func (m *ControlMailbox) publish() error {
	err := m.dir.write(context.Background(), resumeOwnerFile, m.owner, true)
	m.unpublished = err != nil
	return err
}

func (m *ControlMailbox) releaseLock() {
	if m.file == nil {
		return
	}
	_ = unlockFile(m.file)
	_ = m.file.Close()
	m.file = nil
}

func (m *ControlMailbox) clock() time.Time {
	if now := m.now().UTC(); now.After(m.lastNow) {
		m.lastNow = now
	}
	return m.lastNow
}

func (m *ControlMailbox) checkOwner() error {
	if err := m.lock.checkPath(); err != nil {
		return err
	}
	held, err := m.file.Stat()
	if err != nil {
		return err
	}
	info, err := privateResumeEntry(filepath.Join(m.dir.path, controlLockFile))
	if err != nil || !os.SameFile(held, info) {
		return errUnsafeResumePath
	}
	owner, err := m.dir.readControlOwner(m.owner.Repository)
	if err != nil {
		return err
	}
	if owner.Generation != m.owner.Generation {
		return ErrControlUnavailable
	}
	return nil
}

type ControlTicket struct {
	dir     resumeDir
	request ControlRequest
	expires time.Time
	now     func() time.Time
}

func SubmitControl(ctx context.Context, stateRoot, owner, repo string, command ControlCommand) (*ControlTicket, error) {
	ticket, err := submitControl(ctx, stateRoot, owner, repo, command, time.Now)
	return ticket, controlError(err)
}

func submitControl(ctx context.Context, stateRoot, owner, repo string, command ControlCommand, now func() time.Time) (*ControlTicket, error) {
	dir, advertised, err := liveControlOwner(stateRoot, owner, repo)
	if err != nil {
		return nil, err
	}
	token, err := newResumeToken()
	if err != nil {
		return nil, err
	}
	started := now()
	deadline := started.UTC().Add(ControlRequestTimeout).Truncate(time.Millisecond)
	req := ControlRequest{
		Version: controlVersion, Generation: advertised.Generation,
		ID:         token + "-" + strconv.FormatInt(deadline.UnixMilli(), 10),
		Repository: advertised.Repository, Deadline: deadline, ControlCommand: command,
	}
	if err := dir.write(ctx, "request-"+req.ID+".json", req, false); err != nil {
		return nil, fmt.Errorf("send the request: %w", err)
	}
	return &ControlTicket{dir: dir, request: req, expires: started.Add(deadline.Sub(started)), now: now}, nil
}

func (t *ControlTicket) Request() ControlRequest { return t.request }

func (t *ControlTicket) Wait(ctx context.Context) (ControlResult, error) {
	for {
		if _, err := t.remaining(ctx); err != nil {
			return ControlResult{}, err
		}
		var reply controlReply
		matched := t.dir.read("reply-"+t.request.ID+".json", &reply, controlReplyFields) == nil && t.matches(reply)
		remaining, err := t.remaining(ctx)
		if err != nil {
			return ControlResult{}, err
		}
		if matched {
			return ControlResult{Outcome: reply.Outcome, Detail: reply.Detail}, nil
		}
		timer := time.NewTimer(min(remaining, resumePollInterval))
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
}

func (t *ControlTicket) remaining(ctx context.Context) (time.Duration, error) {
	if err := ctx.Err(); err != nil {
		return 0, fmt.Errorf("%w: %w", ErrControlUnconfirmed, err)
	}
	now := t.now()
	remaining := min(t.expires.Sub(now), t.request.Deadline.Sub(now))
	if remaining <= 0 {
		return 0, fmt.Errorf("%w before the deadline", ErrControlUnconfirmed)
	}
	return remaining, nil
}

func (t *ControlTicket) matches(reply controlReply) bool {
	req := t.request
	return reply.Version == req.Version && reply.Generation == req.Generation && reply.ID == req.ID &&
		reply.Repository == req.Repository && reply.Outcome.valid()
}

func controlError(err error) error {
	switch {
	case errors.Is(err, errUnsafeResumePath):
		return errUnsafeControlPath
	case errors.Is(err, errInvalidResumeJSON):
		return errInvalidControlJSON
	}
	return err
}
