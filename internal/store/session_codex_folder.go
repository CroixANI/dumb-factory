package store

import "slices"

type CodexFolderSessions struct {
	RootIDs        []string
	Unidentified   int
	UnreadableDirs int
}

func (s CodexFolderSessions) MayMissSessions() bool {
	return s.Unidentified > 0 || s.UnreadableDirs > 0
}

func ListCodexFolderSessions(home string, inFolder func(folder string) bool) (CodexFolderSessions, error) {
	logs, err := ListCodexLogs(home)
	if err != nil {
		return CodexFolderSessions{}, err
	}
	found := CodexFolderSessions{Unidentified: len(logs.Compressed), UnreadableDirs: logs.UnreadableDirs}
	for _, path := range logs.Paths {
		meta, err := ReadCodexLogMeta(path)
		switch {
		case err != nil || meta.ID != codexLogID(path):
			found.Unidentified++
		case meta.ParentID != "":
		case meta.Folder == "":
			found.Unidentified++
		case inFolder(meta.Folder):
			found.RootIDs = append(found.RootIDs, meta.ID)
		}
	}
	slices.Sort(found.RootIDs)
	found.RootIDs = slices.Compact(found.RootIDs)
	return found, nil
}
