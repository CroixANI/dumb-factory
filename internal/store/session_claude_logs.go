package store

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"dumb-factory/internal/folderpath"
)

const (
	claudeConfigVariable   = "CLAUDE_CONFIG_DIR"
	claudeDefaultHome      = ".claude"
	claudeProjectsDir      = "projects"
	claudeSubagentsDir     = "subagents"
	claudeSubagentPrefix   = "agent-"
	claudeLogSuffix        = ".jsonl"
	claudeLogHeadEntries   = 8
	claudeRootLogDepth     = 2
	claudeSubagentLogDepth = 4
)

var (
	ErrRelativeClaudeHome  = errors.New(claudeConfigVariable + " must be an absolute path")
	errClaudeLogHead       = errors.New("first entries of the Claude Code log name no session and working folder")
	errClaudeSubagentOwner = errors.New("subagent log of Claude Code names another session")
)

type ClaudeLogs struct {
	Paths          []string
	UnreadableDirs int
}

type ClaudeSessionUsage struct {
	RootID string
	SessionLogUsage
}

func ClaudeHome(getenv func(string) string, userHome func() (string, error)) (string, error) {
	if home := getenv(claudeConfigVariable); home != "" {
		if !filepath.IsAbs(home) {
			return "", ErrRelativeClaudeHome
		}
		return filepath.Clean(home), nil
	}
	home, err := userHome()
	if err != nil {
		return "", fmt.Errorf("locate the Claude Code home: %w", err)
	}
	return filepath.Join(home, claudeDefaultHome), nil
}

func ListClaudeLogs(home string) (ClaudeLogs, error) {
	var logs ClaudeLogs
	root, err := filepath.EvalSymlinks(filepath.Join(home, claudeProjectsDir))
	if err == nil {
		err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			parts := claudeLogParts(root, path)
			switch {
			case err != nil && path == root:
				return err
			case err != nil:
				logs.UnreadableDirs++
				return fs.SkipDir
			case d.IsDir() && path != root && !claudeLogDir(parts):
				return fs.SkipDir
			case d.Type().IsRegular() && claudeLogFile(parts):
				logs.Paths = append(logs.Paths, path)
			}
			return nil
		})
	}
	if errors.Is(err, fs.ErrNotExist) {
		return ClaudeLogs{}, nil
	}
	if err != nil {
		return ClaudeLogs{}, fmt.Errorf("list Claude Code logs: %w", err)
	}
	slices.Sort(logs.Paths)
	return logs, nil
}

func claudeLogParts(root, path string) []string {
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == "." {
		return nil
	}
	return strings.Split(filepath.ToSlash(rel), "/")
}

func claudeLogDir(parts []string) bool {
	switch len(parts) {
	case 1:
		return true
	case 2:
		return ValidSessionID(parts[1])
	case 3:
		return parts[2] == claudeSubagentsDir
	}
	return false
}

func claudeLogFile(parts []string) bool {
	if len(parts) != claudeRootLogDepth && len(parts) != claudeSubagentLogDepth {
		return false
	}
	if len(parts) == claudeSubagentLogDepth && (!claudeLogDir(parts[:3]) || !strings.HasPrefix(parts[3], claudeSubagentPrefix)) {
		return false
	}
	return claudeLogID(parts[len(parts)-1]) != ""
}

func claudeLogID(path string) string {
	id, ok := strings.CutSuffix(filepath.Base(path), claudeLogSuffix)
	if !ok || !ValidSessionID(id) {
		return ""
	}
	return id
}

func claudeSubagentOwner(path string) (string, bool) {
	dir := filepath.Dir(path)
	if filepath.Base(dir) != claudeSubagentsDir || !strings.HasPrefix(filepath.Base(path), claudeSubagentPrefix) {
		return "", false
	}
	return filepath.Base(filepath.Dir(dir)), true
}

type claudeLogHead struct {
	SessionID string `json:"sessionId"`
	AgentID   string `json:"agentId"`
	Cwd       string `json:"cwd"`
}

func ReadClaudeLogMeta(path string) (SessionLogMeta, error) {
	head, err := readClaudeLogHead(path)
	if err != nil {
		return SessionLogMeta{}, err
	}
	owner, subagent := claudeSubagentOwner(path)
	if !subagent {
		return SessionLogMeta{ID: head.SessionID, Folder: head.Cwd}, nil
	}
	if head.SessionID != owner {
		return SessionLogMeta{}, errClaudeSubagentOwner
	}
	id := claudeLogID(path)
	if head.AgentID != "" {
		id = claudeSubagentPrefix + head.AgentID
	}
	return SessionLogMeta{ID: id, ParentID: owner, Folder: head.Cwd}, nil
}

func readClaudeLogHead(path string) (claudeLogHead, error) {
	f, err := openResumeFile(path)
	if err != nil {
		return claudeLogHead{}, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return claudeLogHead{}, err
	}
	if !info.Mode().IsRegular() {
		return claudeLogHead{}, fmt.Errorf("%s: not a regular file", path)
	}
	lines := bufio.NewReaderSize(f, sessionLogHeadBuffer)
	for entry := 0; entry < claudeLogHeadEntries; entry++ {
		line, err := firstLine(lines, maxSessionLogHead)
		if err != nil {
			return claudeLogHead{}, err
		}
		var head claudeLogHead
		if json.Unmarshal(line, &head) != nil || head.Cwd == "" {
			continue
		}
		if !ValidSessionID(head.SessionID) {
			return claudeLogHead{}, errClaudeLogHead
		}
		return head, nil
	}
	return claudeLogHead{}, errClaudeLogHead
}

func ClaudeRootSessionsInFolder(logs ClaudeLogs, folder string) ([]string, int) {
	var ids []string
	unreadable := 0
	selected := resolvedSessionFolder(folder)
	for _, path := range logs.Paths {
		if _, subagent := claudeSubagentOwner(path); subagent {
			continue
		}
		meta, err := ReadClaudeLogMeta(path)
		switch {
		case err != nil:
			unreadable++
		case meta.ID == claudeLogID(path) && resolvedSessionFolder(meta.Folder) == selected:
			ids = append(ids, meta.ID)
		}
	}
	slices.Sort(ids)
	return ids, unreadable
}

func resolvedSessionFolder(folder string) string {
	if resolved, err := folderpath.Resolve(folder); err == nil {
		return resolved
	}
	return filepath.Clean(folder)
}

func ReadClaudeSessionTreeUsage(home, sessionID string, checkFolder func(string) error) (ClaudeSessionUsage, error) {
	tree, err := ResolveClaudeSessionTree(home, sessionID, checkFolder)
	if err != nil {
		return ClaudeSessionUsage{}, err
	}
	return ReadClaudeTreeUsage(tree)
}

func ResolveClaudeSessionTree(home, sessionID string, checkFolder func(string) error) (SessionTree, error) {
	logs, err := ListClaudeLogs(home)
	if err != nil {
		return SessionTree{}, err
	}
	return ResolveSessionTree(SessionLogIndex{
		Paths:       logs.Paths,
		NamedID:     claudeLogID,
		ReadMeta:    ReadClaudeLogMeta,
		CheckFolder: checkFolder,
	}, sessionID)
}

func ReadClaudeTreeUsage(tree SessionTree) (ClaudeSessionUsage, error) {
	reader := newClaudeTotalsReader()
	if err := readClaudeLogFile(reader, tree.Root); err != nil {
		return ClaudeSessionUsage{}, err
	}
	if reader.totals == 0 {
		for index, child := range tree.Descendants {
			reader.logIndex = index + 1
			_ = readClaudeLogFile(reader, child)
		}
	}
	usage, err := reader.usage()
	if err != nil {
		return ClaudeSessionUsage{}, err
	}
	return ClaudeSessionUsage{RootID: tree.Root.ID, SessionLogUsage: usage}, nil
}

func readClaudeLogFile(reader *claudeTotalsReader, log SessionLog) error {
	f, err := openResumeFile(log.Path)
	if err != nil {
		return fmt.Errorf("open Claude Code log of %s: %w", log.ID, err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("open Claude Code log of %s: %w", log.ID, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("log of Claude Code session %s is not a regular file", log.ID)
	}
	return reader.read(f)
}
