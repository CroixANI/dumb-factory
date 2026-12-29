package gitobject

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"dumb-factory/internal/openspec"
)

const archiveDateLayout = "2006-01-02"

var ErrScopeInput = errors.New("archive scope input does not match the verified base")

type ArchiveScopeRequest struct {
	Base    string
	Commit  string
	Date    string
	Changes []string
}

type ArchiveScope struct {
	Unexpected []string
	Unsafe     int
}

func (s ArchiveScope) Allowed() bool {
	return len(s.Unexpected) == 0 && s.Unsafe == 0
}

type archiveAllowlist struct {
	sources      map[string]bool
	destinations map[string]bool
	specs        map[string]bool
}

func (a archiveAllowlist) allows(change treeChange) bool {
	switch {
	case change.after == nil:
		return a.sources[change.path]
	case change.before == nil:
		return a.destinations[change.path] || a.specs[change.path]
	}
	return a.specs[change.path]
}

func CheckArchiveScope(ctx context.Context, repository string, request ArchiveScopeRequest) (ArchiveScope, error) {
	return checkArchiveScope(ctx, repository, request, openspec.PlannerWorkLimits())
}

func checkArchiveScope(ctx context.Context, repository string, request ArchiveScopeRequest, limits openspec.WorkLimits) (ArchiveScope, error) {
	for _, id := range []string{request.Base, request.Commit} {
		if !IsObjectID(id) {
			return ArchiveScope{}, fmt.Errorf("%w: %w: %q", ErrReadFailed, errObjectID, id)
		}
	}
	if parsed, err := time.Parse(archiveDateLayout, request.Date); err != nil || parsed.Format(archiveDateLayout) != request.Date {
		return ArchiveScope{}, fmt.Errorf("%w: archive date %q", ErrScopeInput, request.Date)
	}
	changes := slices.Clone(request.Changes)
	slices.Sort(changes)
	changes = slices.Compact(changes)
	if len(changes) == 0 {
		return ArchiveScope{}, fmt.Errorf("%w: no selected changes", ErrScopeInput)
	}
	for _, name := range changes {
		if !openspec.ValidChangeName(name) {
			return ArchiveScope{}, fmt.Errorf("%w: invalid change name %q", ErrScopeInput, name)
		}
	}
	snapshot, err := collectArchiveSnapshot(ctx, repository, ArchiveSnapshotRequest{Commit: request.Base, Date: request.Date, Changes: changes}, limits)
	if err != nil {
		return ArchiveScope{}, err
	}
	allowlist, err := archiveScopeAllowlist(snapshot, request.Date, changes)
	if err != nil {
		return ArchiveScope{}, err
	}
	comparer := &archiveComparer{maxChanges: limits.SnapshotRecords}
	err = Read(ctx, repository, readerLimits(limits), func(objects *Objects) error {
		comparer.objects = objects
		return comparer.diffCommit(request.Base, request.Commit)
	})
	if err != nil {
		return ArchiveScope{}, err
	}
	scope := ArchiveScope{Unsafe: comparer.unsafe}
	for _, change := range comparer.changes {
		if !allowlist.allows(change) {
			scope.Unexpected = append(scope.Unexpected, change.path)
		}
	}
	slices.Sort(scope.Unexpected)
	return scope, nil
}

func archiveScopeAllowlist(snapshot openspec.Snapshot, date string, changes []string) (archiveAllowlist, error) {
	allowlist := archiveAllowlist{sources: map[string]bool{}, destinations: map[string]bool{}, specs: map[string]bool{}}
	directories, files := snapshot.Directories(), snapshot.Files()
	for _, name := range changes {
		root := changesPath + "/" + name
		for _, directory := range directories {
			if (directory.Path == root || strings.HasPrefix(directory.Path, root+"/")) && directory.Presence != openspec.PresencePresent {
				return archiveAllowlist{}, fmt.Errorf("%w: %s is not readable at the base", ErrScopeInput, directory.Path)
			}
		}
		if directory, found := snapshot.Directory(root); !found || directory.Presence != openspec.PresencePresent {
			return archiveAllowlist{}, fmt.Errorf("%w: %s is not present at the base", ErrScopeInput, root)
		}
		destination := changesPath + "/" + archiveName + "/" + date + "-" + name
		for _, file := range files {
			relative, inside := strings.CutPrefix(file.Path, root+"/")
			if !inside {
				continue
			}
			if file.Presence != openspec.PresencePresent {
				return archiveAllowlist{}, fmt.Errorf("%w: %s is not readable at the base", ErrScopeInput, file.Path)
			}
			allowlist.sources[file.Path] = true
			allowlist.destinations[destination+"/"+relative] = true
		}
		specs, found := snapshot.Directory(root + changeSpecsSegment)
		if !found || specs.Presence != openspec.PresencePresent {
			continue
		}
		for _, capability := range specs.Entries {
			if capability.Mode == openspec.ModeTree && traversable(capability.Name) {
				allowlist.specs[specsPath+"/"+capability.Name+"/"+specFileName] = true
			}
		}
	}
	return allowlist, nil
}
