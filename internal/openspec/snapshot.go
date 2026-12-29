package openspec

import (
	"cmp"
	"slices"
	"sort"
	"strings"
)

type Mode string

const (
	ModeRegular    Mode = "100644"
	ModeExecutable Mode = "100755"
	ModeTree       Mode = "040000"
	ModeSymlink    Mode = "120000"
	ModeGitlink    Mode = "160000"
)

type Presence int

const (
	PresenceUnavailable Presence = iota
	PresenceAbsent
	PresencePresent
)

type TreeEntry struct {
	Name string
	Mode Mode
}

type Directory struct {
	Path     string
	Presence Presence
	Entries  []TreeEntry
}

type File struct {
	Path     string
	Presence Presence
	Mode     Mode
	Content  []byte
}

type SnapshotInput struct {
	Revision    string
	Date        string
	Changes     []string
	Directories []Directory
	Files       []File
}

type Snapshot struct {
	revision    string
	date        string
	changes     []string
	directories []Directory
	files       []File
}

func NewSnapshot(input SnapshotInput) Snapshot {
	changes := slices.Clone(input.Changes)
	sort.Strings(changes)
	directories := make([]Directory, len(input.Directories))
	for i, directory := range input.Directories {
		directories[i] = cloneDirectory(directory)
		slices.SortStableFunc(directories[i].Entries, func(a, b TreeEntry) int { return cmp.Compare(a.Name, b.Name) })
	}
	slices.SortStableFunc(directories, func(a, b Directory) int { return cmp.Compare(a.Path, b.Path) })
	files := make([]File, len(input.Files))
	for i, file := range input.Files {
		files[i] = cloneFile(file)
	}
	slices.SortStableFunc(files, func(a, b File) int { return cmp.Compare(a.Path, b.Path) })
	return Snapshot{
		revision:    input.Revision,
		date:        input.Date,
		changes:     slices.Compact(changes),
		directories: directories,
		files:       files,
	}
}

func (s Snapshot) Revision() string {
	return s.revision
}

func (s Snapshot) Date() string {
	return s.date
}

func (s Snapshot) Changes() []string {
	return slices.Clone(s.changes)
}

func (s Snapshot) Directories() []Directory {
	directories := make([]Directory, len(s.directories))
	for i, directory := range s.directories {
		directories[i] = cloneDirectory(directory)
	}
	return directories
}

func (s Snapshot) Files() []File {
	files := make([]File, len(s.files))
	for i, file := range s.files {
		files[i] = cloneFile(file)
	}
	return files
}

func (s Snapshot) Directory(path string) (Directory, bool) {
	directory, found := s.lookupDirectory(path)
	return cloneDirectory(directory), found
}

func (s Snapshot) File(path string) (File, bool) {
	file, found := s.lookupFile(path)
	return cloneFile(file), found
}

func (s Snapshot) lookupDirectory(path string) (Directory, bool) {
	i, found := slices.BinarySearchFunc(s.directories, path, compareDirectoryPath)
	if !found {
		return Directory{Path: path}, false
	}
	return s.directories[i], true
}

func (s Snapshot) lookupFile(path string) (File, bool) {
	i, found := slices.BinarySearchFunc(s.files, path, compareFilePath)
	if !found {
		return File{Path: path}, false
	}
	return s.files[i], true
}

func (s Snapshot) presentRecordWithin(path string) (string, bool) {
	if directory, found := s.lookupDirectory(path); found && directory.Presence == PresencePresent {
		return path, true
	}
	if file, found := s.lookupFile(path); found && file.Presence == PresencePresent {
		return path, true
	}
	prefix := path + "/"
	start, _ := slices.BinarySearchFunc(s.directories, prefix, compareDirectoryPath)
	for _, directory := range s.directories[start:] {
		if !strings.HasPrefix(directory.Path, prefix) {
			break
		}
		if directory.Presence == PresencePresent {
			return directory.Path, true
		}
	}
	start, _ = slices.BinarySearchFunc(s.files, prefix, compareFilePath)
	for _, file := range s.files[start:] {
		if !strings.HasPrefix(file.Path, prefix) {
			break
		}
		if file.Presence == PresencePresent {
			return file.Path, true
		}
	}
	return "", false
}

func compareDirectoryPath(directory Directory, path string) int {
	return cmp.Compare(directory.Path, path)
}

func compareFilePath(file File, path string) int {
	return cmp.Compare(file.Path, path)
}

func cloneDirectory(directory Directory) Directory {
	directory.Entries = slices.Clone(directory.Entries)
	return directory
}

func cloneFile(file File) File {
	file.Content = slices.Clone(file.Content)
	return file
}
