package git

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"dumb-factory/internal/hostcmd"
)

const (
	maxImplementationStatusBytes = 8 << 10
	maxImplementationPaths       = 64
)

type ImplementationPath struct {
	Status string
	Name   string
}

type ImplementationSnapshot struct {
	Branch, StartSHA, HeadSHA, AheadOf string
	Ahead                              int
	Paths                              []ImplementationPath
	Overflow, ProtectedOmitted         bool
}

func (s *EditSession) ImplementationSnapshot(ctx context.Context, dir string) (ImplementationSnapshot, error) {
	return s.retrySnapshot(ctx, dir, VerifiedCheckout{})
}

func (s *EditSession) ReviewFixSnapshot(ctx context.Context, dir, branch, publishedHead string) (ImplementationSnapshot, error) {
	if branch == "" || !IsCommitID(publishedHead) {
		return ImplementationSnapshot{}, errors.New("review fix lacks a verified branch or published head")
	}
	return s.retrySnapshot(ctx, dir, VerifiedCheckout{Branch: branch, HeadSHA: publishedHead})
}

func (s *EditSession) retrySnapshot(ctx context.Context, dir string, published VerifiedCheckout) (ImplementationSnapshot, error) {
	m := s.manager
	if err := m.lock(ctx); err != nil {
		return ImplementationSnapshot{}, err
	}
	defer m.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if s.dir == "" || dir != s.dir || checkEditDirWith(ctx, dir, s.private, implementationRead) != nil {
		return ImplementationSnapshot{}, errors.New("retained edit checkout registration changed")
	}
	root, err := NewChecker(implementationRead).VerifyRepository(ctx, dir, s.repo)
	if err != nil || !m.managedRoot(root, dir) {
		return ImplementationSnapshot{}, errors.New("retained edit checkout identity changed")
	}
	if err := s.verifyBaseWith(ctx, implementationRead); err != nil {
		return ImplementationSnapshot{}, err
	}

	snapshot := ImplementationSnapshot{Branch: s.checkout.Branch, StartSHA: s.BaseHead(), HeadSHA: s.BaseHead()}
	if published.HeadSHA != "" {
		if published.Branch != snapshot.Branch || !strings.EqualFold(published.HeadSHA, snapshot.HeadSHA) {
			return ImplementationSnapshot{}, errors.New("retained review fix checkout differs from the verified published head")
		}
		snapshot.AheadOf = "published PR head"
	} else if err := snapshot.countAhead(ctx, implementationRead, dir); err != nil {
		return ImplementationSnapshot{}, err
	}
	raw, overflow, err := implementationStatus(ctx, dir)
	if err != nil {
		return ImplementationSnapshot{}, err
	}
	if err := snapshot.readPaths(raw, overflow); err != nil {
		return ImplementationSnapshot{}, err
	}
	return snapshot, ctx.Err()
}

func (s *ImplementationSnapshot) countAhead(ctx context.Context, run Runner, dir string) error {
	base, err := run(ctx, dir, "rev-parse", "--verify", "--quiet", "--end-of-options", originMainRef+"^{commit}")
	if exitStatusOne(err) {
		s.AheadOf = "starting commit"
		return nil
	}
	if err != nil || !IsCommitID(base) {
		return errors.New("could not resolve local origin/main for edit retry")
	}
	s.AheadOf = "local origin/main"
	if base == s.HeadSHA {
		return nil
	}
	raw, err := run(ctx, dir, "rev-list", "--count", base+".."+s.HeadSHA, "--")
	count, parseErr := strconv.Atoi(raw)
	if err != nil || parseErr != nil || count < 0 {
		return errors.New("could not count commits ahead for edit retry")
	}
	s.Ahead = count
	return nil
}

type implementationStatusBuffer struct {
	buffer   bytes.Buffer
	overflow bool
}

func (b *implementationStatusBuffer) Write(p []byte) (int, error) {
	remaining := maxImplementationStatusBytes - b.buffer.Len()
	if len(p) > remaining {
		b.overflow = true
	}
	_, _ = b.buffer.Write(p[:min(len(p), remaining)])
	return len(p), nil
}

func implementationReadArgs(args ...string) []string {
	return append([]string{"--no-optional-locks", "--no-replace-objects", "-c", "core.fsmonitor=false"}, args...)
}

func implementationReadEnv() []string {
	return append(os.Environ(), "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=")
}

func implementationRead(ctx context.Context, dir string, args ...string) (string, error) {
	return hostcmd.Run(ctx, hostcmd.Options{Dir: dir, Env: implementationReadEnv()}, "git", implementationReadArgs(args...)...)
}

func implementationStatus(ctx context.Context, dir string) (string, bool, error) {
	args := implementationReadArgs("status", "--porcelain=v1", "-z", "--untracked-files=all", "--no-renames", "--ignore-submodules=none")
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = implementationReadEnv()
	cmd.WaitDelay = hostcmd.DefaultWaitDelay
	var output implementationStatusBuffer
	cmd.Stdout = &output
	if err := hostcmd.NewProcessTree(cmd).Run(); err != nil {
		if ctx.Err() != nil {
			return "", false, ctx.Err()
		}
		return "", false, errors.New("could not read edit worktree status")
	}
	return output.buffer.String(), output.overflow, nil
}

func (s *ImplementationSnapshot) readPaths(raw string, overflow bool) error {
	s.Overflow = overflow
	size := 0
	for raw != "" {
		entry, rest, terminated := strings.Cut(raw, "\x00")
		if overflow && !terminated {
			break
		}
		if !terminated || len(entry) < 4 || entry[2] != ' ' {
			return errors.New("invalid edit worktree status")
		}
		raw = rest
		status, name := entry[:2], entry[3:]
		if status != "??" && (status[0] != ' ' || !strings.ContainsRune("MDT", rune(status[1]))) {
			return errors.New("edit worktree status includes unexpected index changes")
		}
		if protectedImplementationPath(name) {
			s.ProtectedOmitted = true
			continue
		}
		size += len(strconv.QuoteToASCII(name))
		if len(s.Paths) == maxImplementationPaths || size > maxImplementationStatusBytes {
			s.Overflow = true
			continue
		}
		s.Paths = append(s.Paths, ImplementationPath{Status: status, Name: name})
	}
	return nil
}

func protectedImplementationPath(name string) bool {
	for _, part := range strings.Split(name, "/") {
		if ProtectedEditComponent(part) {
			return true
		}
	}
	return false
}
