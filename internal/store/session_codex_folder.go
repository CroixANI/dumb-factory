package store

func listCodexFolderLogs(home string) (folderSessionLogs, error) {
	logs, err := ListCodexLogs(home)
	if err != nil {
		return folderSessionLogs{}, err
	}
	return folderSessionLogs{
		paths: logs.Paths,
		found: FolderSessions{Unidentified: len(logs.Compressed), UnreadableDirs: logs.UnreadableDirs},
	}, nil
}
