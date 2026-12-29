package gitobject

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"dumb-factory/internal/openspec"
)

const (
	openspecName       = "openspec"
	changesName        = "changes"
	archiveName        = "archive"
	specsName          = "specs"
	specFileName       = "spec.md"
	maxTreeEntryBytes  = 320
	changesPath        = openspecName + "/" + changesName
	specsPath          = openspecName + "/" + specsName
	changeSpecsSegment = "/" + specsName
)

type ArchiveSnapshotRequest struct {
	Commit  string
	Date    string
	Changes []string
}

type snapshotCollector struct {
	objects *Objects
	limits  openspec.WorkLimits
	input   openspec.SnapshotInput
}

func CollectArchiveSnapshot(ctx context.Context, repository string, request ArchiveSnapshotRequest) (openspec.Snapshot, error) {
	return collectArchiveSnapshot(ctx, repository, request, openspec.PlannerWorkLimits())
}

func collectArchiveSnapshot(ctx context.Context, repository string, request ArchiveSnapshotRequest, limits openspec.WorkLimits) (openspec.Snapshot, error) {
	if !IsObjectID(request.Commit) {
		return openspec.Snapshot{}, fmt.Errorf("%w: %w: %q", ErrReadFailed, errObjectID, request.Commit)
	}
	changes := slices.Clone(request.Changes)
	slices.Sort(changes)
	changes = slices.Compact(changes)
	if len(changes) > limits.SelectedChanges {
		return openspec.Snapshot{}, fmt.Errorf("%w: %d selected changes exceed the limit of %d", ErrLimit, len(changes), limits.SelectedChanges)
	}
	collector := &snapshotCollector{
		limits: limits,
		input:  openspec.SnapshotInput{Revision: request.Commit, Date: request.Date, Changes: changes},
	}
	err := Read(ctx, repository, readerLimits(limits), func(objects *Objects) error {
		collector.objects = objects
		return collector.collect(request.Commit)
	})
	if err != nil {
		return openspec.Snapshot{}, err
	}
	return openspec.NewSnapshot(collector.input), nil
}

func readerLimits(limits openspec.WorkLimits) Limits {
	return Limits{
		TreeEntries:    limits.DirectoryEntries,
		TreeBytes:      limits.DirectoryEntries * maxTreeEntryBytes,
		TotalTreeBytes: limits.SnapshotRecords * maxTreeEntryBytes,
		BlobBytes:      limits.FileBytes,
		TotalBlobBytes: limits.SnapshotBytes,
	}
}

func (c *snapshotCollector) collect(commitID string) error {
	commit, err := c.objects.Commit(commitID)
	if err != nil {
		return fmt.Errorf("read pinned commit: %w", err)
	}
	root, err := c.objects.Tree(commit.Tree)
	if err != nil {
		return fmt.Errorf("read pinned root tree: %w", err)
	}
	entry, presence := rootEntry(root)
	if presence != openspec.PresencePresent {
		return c.addDirectory(openspec.Directory{Path: openspecName, Presence: presence})
	}
	openspecDir, present, err := c.readDirectory(openspecName, entry.ID)
	if err != nil || !present {
		return err
	}
	changes, err := c.childDirectory(changesPath, openspecDir, changesName)
	if err != nil || changes == nil {
		return err
	}
	if _, err := c.childDirectory(changesPath+"/"+archiveName, changes, archiveName); err != nil {
		return err
	}
	var capabilities []string
	for _, name := range c.input.Changes {
		if !openspec.ValidChangeName(name) {
			continue
		}
		found, err := c.changeTree(changes, name)
		if err != nil {
			return err
		}
		capabilities = append(capabilities, found...)
	}
	if len(capabilities) == 0 {
		return nil
	}
	slices.Sort(capabilities)
	return c.mainSpecs(openspecDir, slices.Compact(capabilities))
}

func (c *snapshotCollector) changeTree(changes []Entry, name string) ([]string, error) {
	path := changesPath + "/" + name
	entry, found := findEntry(changes, name)
	if !found || entry.Mode != treeMode {
		return nil, nil
	}
	if err := c.walk(path, entry.ID); err != nil {
		return nil, err
	}
	specs, found := c.recordedDirectory(path + changeSpecsSegment)
	if !found {
		return nil, nil
	}
	var capabilities []string
	for _, capability := range specs.Entries {
		if capability.Mode == treeMode && traversable(capability.Name) {
			capabilities = append(capabilities, capability.Name)
		}
	}
	return capabilities, nil
}

func (c *snapshotCollector) mainSpecs(openspecDir []Entry, capabilities []string) error {
	specs, err := c.childDirectory(specsPath, openspecDir, specsName)
	if err != nil || specs == nil {
		return err
	}
	for _, capability := range capabilities {
		path := specsPath + "/" + capability
		entries, err := c.childDirectory(path, specs, capability)
		if err != nil {
			return err
		}
		if entry, found := findEntry(entries, specFileName); found && blobMode(entry.Mode) {
			if err := c.readFile(path+"/"+specFileName, entry); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *snapshotCollector) childDirectory(path string, parent []Entry, name string) ([]Entry, error) {
	entry, found := findEntry(parent, name)
	if !found || entry.Mode != treeMode {
		return nil, nil
	}
	entries, present, err := c.readDirectory(path, entry.ID)
	if err != nil || !present {
		return nil, err
	}
	return entries, nil
}

func (c *snapshotCollector) walk(path, id string) error {
	entries, present, err := c.readDirectory(path, id)
	if err != nil || !present {
		return err
	}
	for _, entry := range entries {
		if !traversable(entry.Name) {
			continue
		}
		child := path + "/" + entry.Name
		switch {
		case entry.Mode == treeMode:
			err = c.walk(child, entry.ID)
		case blobMode(entry.Mode):
			err = c.readFile(child, entry)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (c *snapshotCollector) readDirectory(path, id string) ([]Entry, bool, error) {
	if err := c.reserveRecord(); err != nil {
		return nil, false, err
	}
	entries, err := c.objects.Tree(id)
	if errors.Is(err, ErrUnavailable) {
		return nil, false, c.addDirectory(openspec.Directory{Path: path, Presence: openspec.PresenceUnavailable})
	}
	if err != nil {
		return nil, false, fmt.Errorf("read tree %q: %w", path, err)
	}
	directory := openspec.Directory{Path: path, Presence: openspec.PresencePresent, Entries: make([]openspec.TreeEntry, len(entries))}
	for i, entry := range entries {
		directory.Entries[i] = openspec.TreeEntry{Name: entry.Name, Mode: openspec.Mode(entry.Mode)}
	}
	return entries, true, c.addDirectory(directory)
}

func (c *snapshotCollector) readFile(path string, entry Entry) error {
	if err := c.reserveRecord(); err != nil {
		return err
	}
	content, err := c.objects.Blob(entry.ID)
	file := openspec.File{Path: path, Presence: openspec.PresencePresent, Mode: openspec.Mode(entry.Mode), Content: content}
	if errors.Is(err, ErrUnavailable) {
		file = openspec.File{Path: path, Presence: openspec.PresenceUnavailable, Mode: openspec.Mode(entry.Mode)}
	} else if err != nil {
		return fmt.Errorf("read blob %q: %w", path, err)
	}
	c.input.Files = append(c.input.Files, file)
	return nil
}

func (c *snapshotCollector) addDirectory(directory openspec.Directory) error {
	if err := c.reserveRecord(); err != nil {
		return err
	}
	c.input.Directories = append(c.input.Directories, directory)
	return nil
}

func (c *snapshotCollector) reserveRecord() error {
	if count := len(c.input.Directories) + len(c.input.Files); count >= c.limits.SnapshotRecords {
		return fmt.Errorf("%w: snapshot records exceed the limit of %d", ErrLimit, c.limits.SnapshotRecords)
	}
	return nil
}

func (c *snapshotCollector) recordedDirectory(path string) (openspec.Directory, bool) {
	for _, directory := range c.input.Directories {
		if directory.Path == path && directory.Presence == openspec.PresencePresent {
			return directory, true
		}
	}
	return openspec.Directory{}, false
}

func rootEntry(root []Entry) (Entry, openspec.Presence) {
	var matches []Entry
	for _, entry := range root {
		if strings.EqualFold(entry.Name, openspecName) {
			matches = append(matches, entry)
		}
	}
	switch {
	case len(matches) == 0:
		return Entry{}, openspec.PresenceAbsent
	case len(matches) == 1 && matches[0].Name == openspecName && matches[0].Mode == treeMode:
		return matches[0], openspec.PresencePresent
	}
	return Entry{}, openspec.PresenceUnavailable
}

func findEntry(entries []Entry, name string) (Entry, bool) {
	for _, entry := range entries {
		if entry.Name == name {
			return entry, true
		}
	}
	return Entry{}, false
}

func traversable(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\x00")
}

func blobMode(mode string) bool {
	switch openspec.Mode(mode) {
	case openspec.ModeRegular, openspec.ModeExecutable, openspec.ModeSymlink:
		return true
	}
	return false
}
