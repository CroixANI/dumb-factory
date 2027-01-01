package store

import (
	"bufio"
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"slices"
)

const maxSessionLogHead = 4 << 20

const sessionLogHeadBuffer = 64 << 10

var (
	ErrSessionLogNotFound      = errors.New("session log not found")
	ErrSessionParentMissing    = errors.New("parent session log not found")
	ErrSessionIdentityMismatch = errors.New("session log identifies a different session")
	ErrAmbiguousSession        = errors.New("session has more than one log")
	ErrSessionCycle            = errors.New("session parents form a cycle")
	ErrIncompleteSessionEntry  = errors.New("first session log entry is incomplete")
)

type SessionLogMeta struct {
	ID         string
	ParentID   string
	ForkedFrom string
	Folder     string
}

type SessionLog struct {
	Path string
	SessionLogMeta
}

type SessionLogIndex struct {
	Paths       []string
	NamedID     func(path string) string
	ReadMeta    func(path string) (SessionLogMeta, error)
	CheckFolder func(folder string) error
}

type SessionTree struct {
	Root        SessionLog
	Descendants []SessionLog
	Unresolved  int
}

func ReadSessionLogHead(path string) ([]byte, error) {
	f, err := openResumeFile(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: not a regular file", path)
	}
	return firstLine(bufio.NewReaderSize(f, sessionLogHeadBuffer), maxSessionLogHead)
}

func firstLine(r *bufio.Reader, limit int) ([]byte, error) {
	var line []byte
	for {
		chunk, err := r.ReadSlice('\n')
		line = append(line, chunk...)
		if len(line) > limit {
			return nil, ErrSharedFileTooLarge
		}
		switch {
		case err == nil:
			line = bytes.TrimRight(line, "\r\n")
			if len(bytes.TrimSpace(line)) == 0 {
				return nil, ErrIncompleteSessionEntry
			}
			return line, nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF):
			return nil, ErrIncompleteSessionEntry
		default:
			return nil, err
		}
	}
}

type sessionTreeResolver struct {
	index SessionLogIndex
	named map[string][]string
	metas map[string]SessionLogMeta
	fails map[string]error
}

func ResolveSessionTree(index SessionLogIndex, sessionID string) (SessionTree, error) {
	if index.NamedID == nil || index.ReadMeta == nil || index.CheckFolder == nil {
		return SessionTree{}, errors.New("session log index is incomplete")
	}
	if !ValidSessionID(sessionID) {
		return SessionTree{}, fmt.Errorf("invalid session ID %q", sessionID)
	}
	r := &sessionTreeResolver{
		index: index,
		named: map[string][]string{},
		metas: map[string]SessionLogMeta{},
		fails: map[string]error{},
	}
	for _, path := range index.Paths {
		if id := index.NamedID(path); ValidSessionID(id) {
			r.named[id] = append(r.named[id], path)
		}
	}
	start, err := r.session(sessionID)
	if err != nil {
		return SessionTree{}, err
	}
	if err := index.CheckFolder(start.Folder); err != nil {
		return SessionTree{}, err
	}
	root, err := r.root(start)
	if err != nil {
		return SessionTree{}, err
	}
	if root.Path != start.Path {
		if err := index.CheckFolder(root.Folder); err != nil {
			return SessionTree{}, err
		}
	}
	return r.tree(root)
}

func (r *sessionTreeResolver) read(path string) (SessionLogMeta, error) {
	if meta, ok := r.metas[path]; ok {
		return meta, nil
	}
	if err, ok := r.fails[path]; ok {
		return SessionLogMeta{}, err
	}
	meta, err := r.index.ReadMeta(path)
	if err != nil {
		r.fails[path] = err
		return SessionLogMeta{}, err
	}
	r.metas[path] = meta
	return meta, nil
}

func (r *sessionTreeResolver) session(id string) (SessionLog, error) {
	paths := r.named[id]
	switch len(paths) {
	case 0:
		return SessionLog{}, fmt.Errorf("%w: %s", ErrSessionLogNotFound, id)
	case 1:
	default:
		return SessionLog{}, fmt.Errorf("%w: %s", ErrAmbiguousSession, id)
	}
	meta, err := r.read(paths[0])
	if err != nil {
		return SessionLog{}, fmt.Errorf("read first entry of session %s: %w", id, err)
	}
	if meta.ID != id {
		return SessionLog{}, fmt.Errorf("%w: %s", ErrSessionIdentityMismatch, id)
	}
	return SessionLog{Path: paths[0], SessionLogMeta: meta}, nil
}

func (r *sessionTreeResolver) root(start SessionLog) (SessionLog, error) {
	seen := map[string]bool{start.ID: true}
	current := start
	for current.ParentID != "" {
		parentID := current.ParentID
		switch {
		case !ValidSessionID(parentID):
			return SessionLog{}, fmt.Errorf("%w: invalid parent of %s", ErrSessionIdentityMismatch, current.ID)
		case seen[parentID]:
			return SessionLog{}, fmt.Errorf("%w at %s", ErrSessionCycle, parentID)
		}
		parent, err := r.session(parentID)
		if errors.Is(err, ErrSessionLogNotFound) {
			return SessionLog{}, fmt.Errorf("%w: %s", ErrSessionParentMissing, parentID)
		}
		if err != nil {
			return SessionLog{}, err
		}
		seen[parentID] = true
		current = parent
	}
	return current, nil
}

func (r *sessionTreeResolver) tree(root SessionLog) (SessionTree, error) {
	tree := SessionTree{Root: root}
	children := map[string][]SessionLog{}
	for _, path := range r.index.Paths {
		if path == root.Path || r.isForkOriginal(root, path) {
			continue
		}
		meta, err := r.read(path)
		if err != nil {
			tree.Unresolved++
			continue
		}
		if meta.ParentID != "" {
			children[meta.ParentID] = append(children[meta.ParentID], SessionLog{Path: path, SessionLogMeta: meta})
		}
	}
	members := map[string]string{root.ID: root.Path}
	for queue := []string{root.ID}; len(queue) > 0; queue = queue[1:] {
		for _, child := range children[queue[0]] {
			if !ValidSessionID(child.ID) {
				return SessionTree{}, fmt.Errorf("%w: invalid descendant of %s", ErrSessionIdentityMismatch, queue[0])
			}
			if r.index.NamedID(child.Path) != child.ID {
				return SessionTree{}, fmt.Errorf("%w: %s", ErrSessionIdentityMismatch, child.ID)
			}
			if _, dup := members[child.ID]; dup {
				return SessionTree{}, fmt.Errorf("%w: %s", ErrAmbiguousSession, child.ID)
			}
			members[child.ID] = child.Path
			tree.Descendants = append(tree.Descendants, child)
			queue = append(queue, child.ID)
		}
	}
	if err := r.rejectDuplicates(members); err != nil {
		return SessionTree{}, err
	}
	slices.SortFunc(tree.Descendants, func(a, b SessionLog) int { return cmp.Compare(a.ID, b.ID) })
	return tree, nil
}

func (r *sessionTreeResolver) isForkOriginal(root SessionLog, path string) bool {
	return root.ForkedFrom != "" && root.ForkedFrom != root.ID && r.index.NamedID(path) == root.ForkedFrom
}

func (r *sessionTreeResolver) rejectDuplicates(members map[string]string) error {
	for _, path := range r.index.Paths {
		ids := []string{r.index.NamedID(path)}
		if meta, ok := r.metas[path]; ok {
			ids = append(ids, meta.ID)
		}
		for _, id := range ids {
			if member, ok := members[id]; ok && member != path {
				return fmt.Errorf("%w: %s", ErrAmbiguousSession, id)
			}
		}
	}
	return nil
}
