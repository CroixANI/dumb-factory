package store

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"dumb-factory/internal/folderpath"
)

var errEmptySessionFolder = errors.New("session folder is empty")

type FolderSessions struct {
	RootIDs        []string
	Unidentified   int
	UnreadableDirs int
}

func (s FolderSessions) MayMissSessions() bool {
	return s.Unidentified > 0 || s.UnreadableDirs > 0
}

type folderSessionLogs struct {
	paths []string
	found FolderSessions
}

type folderSessionSource struct {
	list     func(home string) (folderSessionLogs, error)
	namedID  func(path string) string
	readMeta func(path string) (SessionLogMeta, error)
}

var folderSessionSources = map[string]folderSessionSource{
	SessionProviderClaude: {list: listClaudeRootLogs, namedID: claudeLogID, readMeta: ReadClaudeLogMeta},
	SessionProviderCodex:  {list: listCodexFolderLogs, namedID: codexLogID, readMeta: ReadCodexLogMeta},
}

func SelectFolderSessions(provider, home, folder string, checkFolder func(string) error) (FolderSessions, error) {
	source, ok := folderSessionSources[provider]
	if !ok {
		return FolderSessions{}, fmt.Errorf("unknown session provider %q", provider)
	}
	return selectFolderSessions(source, home, folder, checkFolder)
}

func selectFolderSessions(source folderSessionSource, home, folder string, checkFolder func(string) error) (FolderSessions, error) {
	if strings.TrimSpace(folder) == "" {
		return FolderSessions{}, errEmptySessionFolder
	}
	if err := checkFolder(folder); err != nil {
		return FolderSessions{}, err
	}
	selected, err := folderpath.Resolve(folder)
	if err != nil {
		return FolderSessions{}, fmt.Errorf("resolve links in session folder: %w", err)
	}
	logs, err := source.list(home)
	if err != nil {
		return FolderSessions{}, err
	}
	found := logs.found
	for _, path := range logs.paths {
		meta, err := source.readMeta(path)
		switch {
		case err != nil || meta.ID != source.namedID(path):
			found.Unidentified++
		case meta.ParentID != "":
		case meta.Folder == "":
			found.Unidentified++
		case resolvedSessionFolder(meta.Folder) == selected:
			found.RootIDs = append(found.RootIDs, meta.ID)
		}
	}
	slices.Sort(found.RootIDs)
	found.RootIDs = slices.Compact(found.RootIDs)
	return found, nil
}

func resolvedSessionFolder(folder string) string {
	if resolved, err := folderpath.Resolve(folder); err == nil {
		return resolved
	}
	return filepath.Clean(folder)
}
