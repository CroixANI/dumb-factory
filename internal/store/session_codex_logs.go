package store

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	codexHomeVariable     = "CODEX_HOME"
	codexDefaultHome      = ".codex"
	codexActiveLogsDir    = "sessions"
	codexArchivedLogsDir  = "archived_sessions"
	codexLogPrefix        = "rollout-"
	codexLogSuffix        = ".jsonl"
	codexCompressedSuffix = ".zst"
	codexLogTimeLayout    = "2006-01-02T15-04-05"
	codexSessionMetaEntry = "session_meta"
)

var (
	ErrRelativeCodexHome  = errors.New(codexHomeVariable + " must be an absolute path")
	ErrCompressedCodexLog = errors.New("codex log is compressed and cannot be read")
	errCodexSessionMeta   = errors.New("first entry of the codex log is not a readable session_meta")
	errCodexSpawnParent   = errors.New("codex subagent log has no valid parent thread")
	errCodexForkOrigin    = errors.New("codex forked log has no valid original thread")
)

type CodexLogs struct {
	Paths          []string
	Compressed     []string
	UnreadableDirs int
}

type CodexSessionUsage struct {
	RootID string
	SessionLogUsage
}

func CodexHome(getenv func(string) string, userHome func() (string, error)) (string, error) {
	if home := getenv(codexHomeVariable); home != "" {
		if !filepath.IsAbs(home) {
			return "", ErrRelativeCodexHome
		}
		return filepath.Clean(home), nil
	}
	home, err := userHome()
	if err != nil {
		return "", fmt.Errorf("locate the codex home: %w", err)
	}
	return filepath.Join(home, codexDefaultHome), nil
}

func ListCodexLogs(home string) (CodexLogs, error) {
	var logs CodexLogs
	for _, dir := range []string{codexActiveLogsDir, codexArchivedLogsDir} {
		if err := logs.collect(filepath.Join(home, dir)); err != nil {
			return CodexLogs{}, err
		}
	}
	logs.preferPlainCopies()
	return logs, nil
}

func (l *CodexLogs) preferPlainCopies() {
	plain := map[string]bool{}
	for _, path := range l.Paths {
		if !compressedCodexLog(path) {
			plain[codexLogID(path)] = true
		}
	}
	var paths, compressed []string
	for _, path := range l.Paths {
		switch {
		case !compressedCodexLog(path):
			paths = append(paths, path)
		case !plain[codexLogID(path)]:
			compressed = append(compressed, path)
		}
	}
	slices.Sort(paths)
	slices.Sort(compressed)
	l.Paths, l.Compressed = paths, compressed
}

func compressedCodexLog(path string) bool {
	return strings.HasSuffix(filepath.Base(path), codexLogSuffix+codexCompressedSuffix)
}

func (l *CodexLogs) collect(dir string) error {
	root, err := filepath.EvalSymlinks(dir)
	if err == nil {
		err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			switch {
			case err != nil && path == root:
				return err
			case err != nil:
				l.UnreadableDirs++
				return fs.SkipDir
			case d.Type().IsRegular() && codexLogID(path) != "":
				l.Paths = append(l.Paths, path)
			}
			return nil
		})
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("list codex logs: %w", err)
	}
	return nil
}

func codexLogName(path string) (time.Time, string, bool) {
	name, ok := strings.CutPrefix(filepath.Base(path), codexLogPrefix)
	if !ok {
		return time.Time{}, "", false
	}
	name = strings.TrimSuffix(name, codexCompressedSuffix)
	if name, ok = strings.CutSuffix(name, codexLogSuffix); !ok || len(name) < len(codexLogTimeLayout)+2 {
		return time.Time{}, "", false
	}
	stamp, rest := name[:len(codexLogTimeLayout)], name[len(codexLogTimeLayout):]
	started, err := time.Parse(codexLogTimeLayout, stamp)
	id, ok := strings.CutPrefix(rest, "-")
	if err != nil || !ok || !ValidSessionID(id) {
		return time.Time{}, "", false
	}
	return started, id, true
}

func codexLogID(path string) string {
	_, id, _ := codexLogName(path)
	return id
}

type codexSessionMeta struct {
	Type    string `json:"type"`
	Payload struct {
		ID           string          `json:"id"`
		ForkedFromID string          `json:"forked_from_id"`
		Cwd          string          `json:"cwd"`
		Source       json.RawMessage `json:"source"`
	} `json:"payload"`
}

type codexSessionSource struct {
	Subagent json.RawMessage `json:"subagent"`
}

type codexSubagentSource struct {
	ThreadSpawn json.RawMessage `json:"thread_spawn"`
}

type codexThreadSpawn struct {
	ParentThreadID string `json:"parent_thread_id"`
}

func ReadCodexLogMeta(path string) (SessionLogMeta, error) {
	if compressedCodexLog(path) {
		return SessionLogMeta{}, ErrCompressedCodexLog
	}
	head, err := ReadSessionLogHead(path)
	if err != nil {
		return SessionLogMeta{}, err
	}
	var entry codexSessionMeta
	if json.Unmarshal(head, &entry) != nil || entry.Type != codexSessionMetaEntry || entry.Payload.ID == "" {
		return SessionLogMeta{}, errCodexSessionMeta
	}
	parent, err := codexSpawnParent(entry.Payload.Source)
	if err != nil {
		return SessionLogMeta{}, err
	}
	if fork := entry.Payload.ForkedFromID; fork != "" && !ValidSessionID(fork) {
		return SessionLogMeta{}, errCodexForkOrigin
	}
	return SessionLogMeta{
		ID:         entry.Payload.ID,
		ParentID:   parent,
		ForkedFrom: entry.Payload.ForkedFromID,
		Folder:     entry.Payload.Cwd,
	}, nil
}

func codexSpawnParent(raw json.RawMessage) (string, error) {
	var source codexSessionSource
	if json.Unmarshal(raw, &source) != nil {
		return "", nil
	}
	var subagent codexSubagentSource
	if json.Unmarshal(source.Subagent, &subagent) != nil || subagent.ThreadSpawn == nil {
		return "", nil
	}
	var spawn codexThreadSpawn
	if json.Unmarshal(subagent.ThreadSpawn, &spawn) != nil || !ValidSessionID(spawn.ParentThreadID) {
		return "", errCodexSpawnParent
	}
	return spawn.ParentThreadID, nil
}

type CodexSessionTree struct {
	SessionTree
	logsMissing bool
}

func ReadCodexSessionUsage(home, sessionID string, checkFolder func(string) error) (CodexSessionUsage, error) {
	tree, err := ResolveCodexSessionTree(home, sessionID, checkFolder)
	if err != nil {
		return CodexSessionUsage{}, err
	}
	return ReadCodexTreeUsage(tree)
}

func ResolveCodexSessionTree(home, sessionID string, checkFolder func(string) error) (CodexSessionTree, error) {
	logs, err := ListCodexLogs(home)
	if err != nil {
		return CodexSessionTree{}, err
	}
	unreadable := map[string]bool{}
	index := SessionLogIndex{
		Paths:   append(slices.Clip(logs.Paths), logs.Compressed...),
		NamedID: codexLogID,
		ReadMeta: func(path string) (SessionLogMeta, error) {
			meta, err := ReadCodexLogMeta(path)
			if err != nil {
				unreadable[path] = true
			}
			return meta, err
		},
		CheckFolder: checkFolder,
	}
	tree, err := ResolveSessionTree(index, sessionID)
	if err != nil {
		return CodexSessionTree{}, err
	}
	return CodexSessionTree{
		SessionTree: tree,
		logsMissing: logs.UnreadableDirs > 0 || unreadableAfter(unreadable, tree.Root.Path),
	}, nil
}

func ReadCodexTreeUsage(tree CodexSessionTree) (CodexSessionUsage, error) {
	counter := NewCodexUsageCounter()
	if err := addCodexLogFile(counter, tree.Root); err != nil {
		return CodexSessionUsage{}, err
	}
	partial := tree.logsMissing
	for _, log := range codexDescendantOrder(tree.SessionTree) {
		if addCodexLogFile(counter, log) != nil {
			partial = true
		}
	}
	return CodexSessionUsage{
		RootID: tree.Root.ID,
		SessionLogUsage: SessionLogUsage{
			Usage:   counter.Usage(),
			Partial: partial || counter.Partial(),
		},
	}, nil
}

func addCodexLogFile(counter *CodexUsageCounter, log SessionLog) error {
	f, err := openResumeFile(log.Path)
	if err != nil {
		return fmt.Errorf("open codex log of %s: %w", log.ID, err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("open codex log of %s: %w", log.ID, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("codex log of %s is not a regular file", log.ID)
	}
	return counter.AddLog(f, log.SessionLogMeta)
}

func unreadableAfter(unreadable map[string]bool, rootPath string) bool {
	rootStarted, _, _ := codexLogName(rootPath)
	for path := range unreadable {
		if started, _, ok := codexLogName(path); !ok || !started.Before(rootStarted) {
			return true
		}
	}
	return false
}

func codexDescendantOrder(tree SessionTree) []SessionLog {
	depth := map[string]int{tree.Root.ID: 0}
	ordered := slices.Clone(tree.Descendants)
	for pending := true; pending; {
		pending = false
		for _, log := range ordered {
			parentDepth, ok := depth[log.ParentID]
			if _, done := depth[log.ID]; ok && !done {
				depth[log.ID] = parentDepth + 1
				pending = true
			}
		}
	}
	slices.SortStableFunc(ordered, func(a, b SessionLog) int { return cmp.Compare(depth[a.ID], depth[b.ID]) })
	return ordered
}
