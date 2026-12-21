package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// ResumeRequestTimeout is the lifetime of a request to a running owner.
	ResumeRequestTimeout = 30 * time.Second

	resumeMailboxDir   = "resume-mailbox"
	resumeOwnerFile    = "owner.json"
	resumeVersion      = 1
	resumeGrace        = time.Minute
	resumePollInterval = 100 * time.Millisecond
	resumeScanBatch    = 32
)

var (
	// ErrResumeUnavailable means no accepting owner was available before publication.
	ErrResumeUnavailable = errors.New("resume mailbox owner unavailable")
	// ErrResumeUnconfirmed means a published request had no verified reply in time.
	// An accepted worker may already be running.
	ErrResumeUnconfirmed = errors.New("resume admission unconfirmed")
	// ErrResumeExpired means a request reached the admission boundary too late.
	ErrResumeExpired = errors.New("resume request expired")
)

var errUnsafeResumePath = errors.New("unsafe resume mailbox path")

// ResumeDisposition describes admission by the repository owner.
type ResumeDisposition string

// Valid owner acknowledgements.
const (
	ResumeAccepted ResumeDisposition = "accepted" // a worker slot and claims were reserved
	ResumeBusy     ResumeDisposition = "busy"     // capacity or a claim was occupied
	ResumeRefused  ResumeDisposition = "refused"  // the owner declined admission
)

// ResumeRequest identifies one explicit review resume attempt.
type ResumeRequest struct {
	Version     int       `json:"version"`
	Generation  string    `json:"generation"`
	ID          string    `json:"id"`
	Repository  string    `json:"repository"`
	PR          int       `json:"pr"`
	ObservedSHA string    `json:"observed_sha"`
	Deadline    time.Time `json:"deadline"`
}

type resumeOwner struct {
	Version    int    `json:"version"`
	Repository string `json:"repository"`
	Generation string `json:"generation"`
}

type resumeReply struct {
	ResumeRequest
	Disposition ResumeDisposition `json:"disposition"`
}

const (
	resumeOwnerFields   = "version repository generation"
	resumeRequestFields = resumeOwnerFields + " id pr observed_sha deadline"
	resumeReplyFields   = resumeRequestFields + " disposition"
)

// ResumeMailbox is the accepting side of the mailbox. Call Scan from the
// scheduler's admission poll and Close when it stops accepting. It belongs to
// one RepoLock and starts no background work.
type ResumeMailbox struct {
	lock  *RepoLock
	dir   resumeDir
	owner resumeOwner

	mu      sync.Mutex
	now     func() time.Time
	lastNow time.Time
	seen    map[string]*resumeReceipt
	closed  atomic.Bool
}

type resumeReceipt struct {
	deadline time.Time
	resolved bool
}

// StartResumeMailbox publishes a fresh generation under a held repository lock.
// Only a continuous owner ready to admit requests should call it.
func (l *RepoLock) StartResumeMailbox() (*ResumeMailbox, error) {
	done, err := l.hold()
	if err != nil {
		return nil, err
	}
	defer done()
	l.resumeMu.Lock()
	defer l.resumeMu.Unlock()
	if l.resume != nil {
		return nil, errors.New("resume mailbox already accepting")
	}

	dir, err := openResumeDir(filepath.Dir(l.path), true)
	if err != nil {
		return nil, err
	}
	generation, err := newResumeToken()
	if err != nil {
		return nil, err
	}
	m := &ResumeMailbox{
		lock: l, dir: dir, owner: resumeOwner{resumeVersion, l.repo, generation},
		now: time.Now, seen: make(map[string]*resumeReceipt),
	}
	if err := m.checkLock(); err != nil {
		return nil, err
	}
	if err := dir.write(context.Background(), resumeOwnerFile, m.owner, true); err != nil {
		return nil, err
	}
	l.resume = m
	return m, nil
}

// Close stops admission and withdraws the generation without waiting for
// clients or removing their replies. Call it before releasing ownership.
// A later start can publish a fresh generation even if withdrawal failed.
func (m *ResumeMailbox) Close() error {
	m.closed.Store(true)
	done, err := m.lock.hold()
	if err != nil {
		return err
	}
	defer done()
	m.lock.resumeMu.Lock()
	defer m.lock.resumeMu.Unlock()
	if m.lock.resume != m {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lock.resume = nil
	if err := m.checkOwner(); err != nil {
		return err
	}
	return m.dir.remove(resumeOwnerFile)
}

// ResumeAdmission is a one-shot claim on a request read by the owner. It is
// used once, after any preflight reads, at the local reservation boundary.
type ResumeAdmission struct {
	mailbox *ResumeMailbox
	request ResumeRequest
	receipt *resumeReceipt
}

// Request returns the validated request.
func (a *ResumeAdmission) Request() ResumeRequest { return a.request }

// Scan collects a bounded batch of unseen requests and reaps aged protocol
// files. Invalid requests are ignored. A failed scan claims no requests.
func (m *ResumeMailbox) Scan(ctx context.Context) ([]*ResumeAdmission, error) {
	done, err := m.lock.hold()
	if err != nil {
		return nil, err
	}
	defer done()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed.Load() {
		return nil, ErrResumeUnavailable
	}
	if err := m.checkOwner(); err != nil {
		return nil, err
	}
	now := m.clock()
	for id, receipt := range m.seen {
		if !now.Before(receipt.deadline) {
			delete(m.seen, id)
		}
	}
	requests, err := m.scan(ctx)
	if err != nil {
		return nil, err
	}
	for _, request := range requests {
		m.seen[request.request.ID] = request.receipt
	}
	return requests, nil
}

func (m *ResumeMailbox) scan(ctx context.Context) ([]*ResumeAdmission, error) {
	f, err := m.dir.open()
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var requests []*ResumeAdmission
	ids := make(map[string]bool, resumeScanBatch)
	for {
		if m.closed.Load() {
			return nil, ErrResumeUnavailable
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		entries, err := f.ReadDir(resumeScanBatch)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		for _, entry := range entries {
			if request, ok := m.inspect(entry); ok && !ids[request.ID] {
				ids[request.ID] = true
				receipt := &resumeReceipt{deadline: request.Deadline}
				requests = append(requests, &ResumeAdmission{mailbox: m, request: request, receipt: receipt})
				if len(requests) == resumeScanBatch {
					return requests, nil
				}
			}
		}
		if errors.Is(err, io.EOF) {
			return requests, nil
		}
	}
}

func (m *ResumeMailbox) inspect(entry os.DirEntry) (ResumeRequest, bool) {
	var req ResumeRequest
	name := entry.Name()
	if !entry.Type().IsRegular() {
		return req, false
	}
	// A client can publish during enumeration. Sample after observing the
	// entry so a newly published request is not mistaken for a future one.
	now := m.clock()
	kind, id, deadline, ok := resumeFileName(name)
	if !ok {
		// Temporary atomic writes and malformed protocol entries may be left
		// behind after a crash. Never clean unrelated files or follow links.
		if isResumeArtifact(name) {
			if info, err := entry.Info(); err == nil && now.Sub(info.ModTime()) >= ResumeRequestTimeout+resumeGrace {
				_ = m.dir.remove(name)
			}
		}
		return req, false
	}
	if !now.Before(deadline.Add(resumeGrace)) {
		_ = m.dir.remove(name)
		return req, false
	}
	if kind == "request" && deadline.After(now.Add(ResumeRequestTimeout)) {
		_ = m.dir.remove(name)
		return req, false
	}
	if kind != "request" || !liveResumeDeadline(now, deadline) {
		return req, false
	}
	if _, ok := m.seen[id]; ok {
		return req, false
	}
	if err := m.dir.read(name, &req, resumeRequestFields); err != nil {
		return req, false
	}
	valid := req.Version == resumeVersion && req.Generation == m.owner.Generation &&
		req.Repository == m.owner.Repository && req.ID == id && req.Deadline.Equal(deadline) &&
		checkReviewPR(req.PR) == nil && validReviewSHA(req.ObservedSHA)
	return req, valid
}

// Resolve rechecks ownership, cancellation and expiration, then calls reserve
// once. Call it at the actual reservation boundary, with any scheduler locks
// already held. reserve must be a short local operation. It returns Accepted
// only after reserving the issue, PR and slot. The disposition still reports
// the result of reserve if writing the reply fails. Never retry a reservation
// on a reply write error.
func (a *ResumeAdmission) Resolve(ctx context.Context, reserve func() ResumeDisposition) (ResumeDisposition, error) {
	m := a.mailbox
	done, err := m.lock.hold()
	if err != nil {
		return "", err
	}
	defer done()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed.Load() {
		return "", ErrResumeUnavailable
	}
	// A scan may already have pruned the receipt. Check the admission's own
	// deadline before looking up or consuming a receipt for its ID.
	if !liveResumeDeadline(m.clock(), a.request.Deadline) {
		return "", ErrResumeExpired
	}
	receipt := m.seen[a.request.ID]
	if receipt == nil || receipt != a.receipt || receipt.resolved {
		return "", errors.New("resume request no longer pending")
	}
	receipt.resolved = true
	if err := m.checkOwner(); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if m.closed.Load() {
		return "", ErrResumeUnavailable
	}
	if !liveResumeDeadline(m.clock(), a.request.Deadline) {
		return "", ErrResumeExpired
	}
	disposition := reserve()
	if !validResumeDisposition(disposition) {
		return "", errors.New("invalid resume disposition")
	}
	reply := resumeReply{ResumeRequest: a.request, Disposition: disposition}
	return disposition, m.dir.write(context.Background(), "reply-"+a.request.ID+".json", reply, false)
}

func (m *ResumeMailbox) clock() time.Time {
	// A local clock correction must never make an expired ID admissible again.
	if now := m.now().UTC(); now.After(m.lastNow) {
		m.lastNow = now
	}
	return m.lastNow
}

func (m *ResumeMailbox) checkLock() error {
	info, err := m.lock.f.Stat()
	if err != nil {
		return err
	}
	pathInfo, err := privateResumeEntry(m.lock.path, false)
	if err != nil || !os.SameFile(info, pathInfo) {
		return errUnsafeResumePath
	}
	return nil
}

func (m *ResumeMailbox) checkOwner() error {
	if err := m.checkLock(); err != nil {
		return err
	}
	var owner resumeOwner
	if err := m.dir.read(resumeOwnerFile, &owner, resumeOwnerFields); err != nil {
		return err
	}
	if owner != m.owner {
		return ErrResumeUnavailable
	}
	return nil
}

// ResumeTicket is a published client request. Waiting never republishes it.
type ResumeTicket struct {
	dir     resumeDir
	request ResumeRequest
	expires time.Time // retains the client's monotonic clock reading
	now     func() time.Time
}

// SubmitResume publishes one request to the advertised owner. Use it after
// repository lock contention. It starts no worker and never acquires the lock.
func SubmitResume(ctx context.Context, stateRoot, owner, repo string, pr int, observedSHA string) (*ResumeTicket, error) {
	return submitResume(ctx, stateRoot, owner, repo, pr, observedSHA, time.Now)
}

func submitResume(ctx context.Context, stateRoot, owner, repo string, pr int, observedSHA string, now func() time.Time) (*ResumeTicket, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if checkReviewPR(pr) != nil || !validReviewSHA(observedSHA) {
		return nil, errors.New("invalid resume target")
	}
	path, err := RepoDir(stateRoot, owner, repo)
	if err != nil {
		return nil, err
	}
	dir, err := openResumeDir(path, false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrResumeUnavailable
		}
		return nil, err
	}
	var advertised resumeOwner
	if err := dir.read(resumeOwnerFile, &advertised, resumeOwnerFields); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrResumeUnavailable
		}
		return nil, fmt.Errorf("read resume owner: %w", err)
	}
	if advertised.Version != resumeVersion || advertised.Repository != normalizedRepository(owner, repo) ||
		!validResumeToken(advertised.Generation) {
		return nil, fmt.Errorf("read resume owner: %w", errInvalidResumeJSON)
	}
	token, err := newResumeToken()
	if err != nil {
		return nil, err
	}
	started := now()
	deadline := started.UTC().Add(ResumeRequestTimeout).Truncate(time.Millisecond)
	req := ResumeRequest{
		Version: resumeVersion, Generation: advertised.Generation,
		ID:         token + "-" + strconv.FormatInt(deadline.UnixMilli(), 10),
		Repository: advertised.Repository, PR: pr, ObservedSHA: observedSHA, Deadline: deadline,
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := dir.write(ctx, "request-"+req.ID+".json", req, false); err != nil {
		return nil, err
	}
	return &ResumeTicket{dir: dir, request: req, expires: started.Add(deadline.Sub(started)), now: now}, nil
}

// Request returns the identity to report even if admission is unconfirmed.
func (t *ResumeTicket) Request() ResumeRequest { return t.request }

// Wait returns only a verified disposition. Deadline or cancellation while
// waiting leaves admission unconfirmed and does not retract the request.
func (t *ResumeTicket) Wait(ctx context.Context) (ResumeDisposition, error) {
	for {
		if _, err := t.checkWait(ctx); err != nil {
			return "", err
		}
		var reply resumeReply
		matched := t.dir.read("reply-"+t.request.ID+".json", &reply, resumeReplyFields) == nil && t.matches(reply)
		remaining, err := t.checkWait(ctx)
		if err != nil {
			return "", err
		}
		if matched {
			return reply.Disposition, nil
		}
		timer := time.NewTimer(min(remaining, resumePollInterval))
		select {
		case <-ctx.Done():
			timer.Stop()
			return "", fmt.Errorf("%w: %w", ErrResumeUnconfirmed, ctx.Err())
		case <-timer.C:
		}
	}
}

func (t *ResumeTicket) checkWait(ctx context.Context) (time.Duration, error) {
	if err := ctx.Err(); err != nil {
		return 0, fmt.Errorf("%w: %w", ErrResumeUnconfirmed, err)
	}
	now := t.now()
	remaining := min(t.expires.Sub(now), t.request.Deadline.Sub(now))
	if remaining <= 0 {
		return 0, fmt.Errorf("%w: %w", ErrResumeUnconfirmed, ErrResumeExpired)
	}
	return remaining, nil
}

func (t *ResumeTicket) matches(reply resumeReply) bool {
	req := t.request
	return reply.Version == req.Version && reply.Repository == req.Repository &&
		reply.Generation == req.Generation && reply.ID == req.ID && reply.PR == req.PR &&
		reply.ObservedSHA == req.ObservedSHA && reply.Deadline.Equal(req.Deadline) &&
		validResumeDisposition(reply.Disposition)
}

func validResumeDisposition(d ResumeDisposition) bool {
	return d == ResumeAccepted || d == ResumeBusy || d == ResumeRefused
}

func newResumeToken() (string, error) {
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return "", fmt.Errorf("generate resume token: %w", err)
	}
	return hex.EncodeToString(token[:]), nil
}

func validResumeToken(s string) bool {
	if len(s) != 32 || s != strings.ToLower(s) {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// The deadline is part of the ID. Once its replay receipt is reaped, the same
// ID can never become live again by changing the JSON deadline.
func resumeFileName(name string) (kind, id string, deadline time.Time, ok bool) {
	base, hasSuffix := strings.CutSuffix(name, ".json")
	kind, id, hasKind := strings.Cut(base, "-")
	token, stamp, hasStamp := strings.Cut(id, "-")
	if !hasSuffix || !hasKind || !hasStamp || (kind != "request" && kind != "reply") || !validResumeToken(token) {
		return "", "", time.Time{}, false
	}
	ms, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil || strconv.FormatInt(ms, 10) != stamp {
		return "", "", time.Time{}, false
	}
	return kind, id, time.UnixMilli(ms).UTC(), true
}

func liveResumeDeadline(now, deadline time.Time) bool {
	return now.Before(deadline) && !deadline.After(now.Add(ResumeRequestTimeout))
}

func isResumeArtifact(name string) bool {
	return strings.HasPrefix(name, "request-") || strings.HasPrefix(name, "reply-") ||
		strings.HasPrefix(name, ".request-") || strings.HasPrefix(name, ".reply-") ||
		strings.HasPrefix(name, "."+resumeOwnerFile+".tmp-")
}
