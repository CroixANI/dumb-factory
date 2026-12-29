package gitobject

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"dumb-factory/internal/hostcmd"
)

const (
	MaxReadDuration = 10 * time.Second
	maxHeaderBytes  = 256
	maxCommitBytes  = 1 << 20
	treeModeRaw     = "40000"
	treeMode        = "040000"
	commitType      = "commit"
	treeType        = "tree"
	blobType        = "blob"
)

var (
	ErrUnavailable = errors.New("git object is unavailable")
	ErrReadFailed  = errors.New("git object read failed")
	ErrLimit       = errors.New("git object work limit exceeded")
	errObjectID    = errors.New("invalid git object ID")
)

var readArgs = []string{"--no-replace-objects", "--literal-pathspecs", "--no-optional-locks", "cat-file", "--batch"}

var repositoryEnv = []string{
	"GIT_DIR",
	"GIT_WORK_TREE",
	"GIT_COMMON_DIR",
	"GIT_INDEX_FILE",
	"GIT_OBJECT_DIRECTORY",
	"GIT_ALTERNATE_OBJECT_DIRECTORIES",
	"GIT_NAMESPACE",
	"GIT_REPLACE_REF_BASE",
	"GIT_NO_LAZY_FETCH",
	"GIT_ALLOW_PROTOCOL",
	"GIT_NO_REPLACE_OBJECTS",
	"GIT_TERMINAL_PROMPT",
}

var readEnv = []string{"GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=", "GIT_NO_REPLACE_OBJECTS=1", "GIT_TERMINAL_PROMPT=0"}

type Limits struct {
	TreeEntries    int
	TreeBytes      int
	TotalTreeBytes int
	BlobBytes      int
	TotalBlobBytes int
}

type Commit struct {
	Tree    string
	Parents []string
}

type Entry struct {
	Name string
	Mode string
	ID   string
}

type Objects struct {
	ctx       context.Context
	in        io.Writer
	out       *bufio.Reader
	limits    Limits
	treeBytes int
	blobBytes int
	failure   error
}

func IsObjectID(id string) bool {
	if len(id) != 40 && len(id) != 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		if !strings.ContainsRune("0123456789abcdef", rune(id[i])) {
			return false
		}
	}
	return true
}

func Read(ctx context.Context, repository string, limits Limits, read func(*Objects) error) error {
	if repository == "" {
		return fmt.Errorf("%w: repository root is required", ErrReadFailed)
	}
	ctx, cancel := context.WithTimeout(ctx, MaxReadDuration)
	defer cancel()
	opts := hostcmd.Options{Dir: repository, Env: localEnv(os.Environ()), Timeout: MaxReadDuration, WaitDelay: time.Second}
	err := hostcmd.Converse(ctx, opts, func(in io.Writer, out io.Reader) error {
		objects := &Objects{ctx: ctx, in: in, out: bufio.NewReaderSize(out, maxHeaderBytes), limits: limits}
		return read(objects)
	}, "git", readArgs...)
	if err != nil && ctx.Err() != nil && !errors.Is(err, ctx.Err()) {
		err = fmt.Errorf("%w: %w", ctx.Err(), err)
	}
	return readError(err)
}

func readError(err error) error {
	for _, known := range []error{ErrUnavailable, ErrReadFailed, ErrLimit, context.Canceled, context.DeadlineExceeded} {
		if err == nil || errors.Is(err, known) {
			return err
		}
	}
	return fmt.Errorf("%w: %w", ErrReadFailed, err)
}

func localEnv(environ []string) []string {
	env := make([]string, 0, len(environ)+len(readEnv))
	for _, entry := range environ {
		key, _, _ := strings.Cut(entry, "=")
		if !inheritedRepositoryKey(key) {
			env = append(env, entry)
		}
	}
	return append(env, readEnv...)
}

func inheritedRepositoryKey(key string) bool {
	for _, name := range repositoryEnv {
		if strings.EqualFold(key, name) {
			return true
		}
	}
	return false
}

func (o *Objects) Commit(id string) (Commit, error) {
	data, err := o.object(id, commitType, maxCommitBytes)
	if err != nil {
		return Commit{}, err
	}
	commit, ok := parseCommit(data, len(id))
	if !ok {
		return Commit{}, fmt.Errorf("%w: malformed commit %s", ErrUnavailable, id)
	}
	return commit, nil
}

func (o *Objects) Tree(id string) ([]Entry, error) {
	data, err := o.object(id, treeType, o.limits.TreeBytes)
	if err != nil {
		return nil, err
	}
	entries, err := parseTree(data, len(id)/2, o.limits.TreeEntries)
	if err != nil {
		return nil, fmt.Errorf("%w: tree %s", err, id)
	}
	return entries, nil
}

func (o *Objects) Blob(id string) ([]byte, error) {
	return o.object(id, blobType, o.limits.BlobBytes)
}

func (o *Objects) object(id, kind string, limit int) ([]byte, error) {
	if o.failure != nil {
		return nil, o.failure
	}
	if err := o.ctx.Err(); err != nil {
		return nil, o.fail(fmt.Errorf("%w: %w", ErrReadFailed, err))
	}
	if !IsObjectID(id) {
		return nil, fmt.Errorf("%w: %w: %q", ErrReadFailed, errObjectID, id)
	}
	if _, err := io.WriteString(o.in, id+"\n"); err != nil {
		return nil, o.fail(fmt.Errorf("%w: request %s: %w", ErrReadFailed, id, err))
	}
	header, err := o.out.ReadSlice('\n')
	if err != nil {
		return nil, o.fail(fmt.Errorf("%w: header for %s: %w", ErrReadFailed, id, err))
	}
	fields := strings.Split(strings.TrimSuffix(string(header), "\n"), " ")
	switch {
	case len(fields) == 2 && fields[0] == id && fields[1] == "missing":
		return nil, fmt.Errorf("%w: %s is missing", ErrUnavailable, id)
	case len(fields) != 3 || fields[0] != id:
		return nil, o.fail(fmt.Errorf("%w: unexpected header for %s", ErrReadFailed, id))
	}
	size, err := strconv.Atoi(fields[2])
	if err != nil || size < 0 || fields[2] != strconv.Itoa(size) {
		return nil, o.fail(fmt.Errorf("%w: unexpected size for %s", ErrReadFailed, id))
	}
	if err := o.reserve(kind, size, limit); err != nil {
		return nil, o.fail(fmt.Errorf("%w: %s %s: %w", ErrLimit, kind, id, err))
	}
	if fields[1] != kind {
		if err := o.discard(size); err != nil {
			return nil, o.fail(fmt.Errorf("%w: body of %s: %w", ErrReadFailed, id, err))
		}
		return nil, fmt.Errorf("%w: %s is a %s, not a %s", ErrUnavailable, id, fields[1], kind)
	}
	data := make([]byte, size+1)
	if _, err := io.ReadFull(o.out, data); err != nil || data[size] != '\n' {
		return nil, o.fail(fmt.Errorf("%w: body of %s", ErrReadFailed, id))
	}
	return data[:size], nil
}

func (o *Objects) discard(size int) error {
	if _, err := io.CopyN(io.Discard, o.out, int64(size)); err != nil {
		return err
	}
	terminator, err := o.out.ReadByte()
	if err != nil {
		return err
	}
	if terminator != '\n' {
		return errors.New("missing object terminator")
	}
	return nil
}

func (o *Objects) reserve(kind string, size, limit int) error {
	if size > limit {
		return fmt.Errorf("%d bytes exceed the object limit of %d", size, limit)
	}
	switch kind {
	case treeType:
		if o.treeBytes+size > o.limits.TotalTreeBytes {
			return fmt.Errorf("tree bytes exceed the total limit of %d", o.limits.TotalTreeBytes)
		}
		o.treeBytes += size
	case blobType:
		if o.blobBytes+size > o.limits.TotalBlobBytes {
			return fmt.Errorf("blob bytes exceed the total limit of %d", o.limits.TotalBlobBytes)
		}
		o.blobBytes += size
	}
	return nil
}

func (o *Objects) fail(err error) error {
	o.failure = err
	return err
}

func parseCommit(data []byte, idLength int) (Commit, bool) {
	var commit Commit
	headers, _, _ := bytes.Cut(data, []byte("\n\n"))
	for i, line := range strings.Split(string(headers), "\n") {
		key, value, _ := strings.Cut(line, " ")
		switch {
		case i == 0 && key == treeType:
			commit.Tree = value
		case i == 0:
			return Commit{}, false
		case key == "parent" && len(commit.Parents) == i-1:
			commit.Parents = append(commit.Parents, value)
		default:
			continue
		}
		if len(value) != idLength || !IsObjectID(value) {
			return Commit{}, false
		}
	}
	return commit, commit.Tree != ""
}

func parseTree(data []byte, hashBytes, maxEntries int) ([]Entry, error) {
	var entries []Entry
	for len(data) > 0 {
		if len(entries) == maxEntries {
			return nil, fmt.Errorf("%w: more than %d entries", ErrLimit, maxEntries)
		}
		mode, rest, found := bytes.Cut(data, []byte(" "))
		if !found || !octalMode(mode) {
			return nil, fmt.Errorf("%w: malformed entry mode", ErrUnavailable)
		}
		name, rest, found := bytes.Cut(rest, []byte{0})
		if !found || len(rest) < hashBytes {
			return nil, fmt.Errorf("%w: malformed entry", ErrUnavailable)
		}
		entry := Entry{Name: string(name), Mode: string(mode), ID: hex.EncodeToString(rest[:hashBytes])}
		if entry.Mode == treeModeRaw {
			entry.Mode = treeMode
		}
		entries = append(entries, entry)
		data = rest[hashBytes:]
	}
	return entries, nil
}

func octalMode(mode []byte) bool {
	if len(mode) == 0 || len(mode) > 6 {
		return false
	}
	for _, digit := range mode {
		if digit < '0' || digit > '7' {
			return false
		}
	}
	return true
}
