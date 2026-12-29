package gitobject

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"

	"dumb-factory/internal/openspec"
)

var (
	ErrParentMismatch = errors.New("archive commit is not a direct child of the verified base")
	ErrPlanIdentity   = errors.New("archive plan does not belong to the verified base")
)

type ArchiveComparisonRequest struct {
	Base   string
	Commit string
	Plan   openspec.Plan
}

type ArchiveComparison struct {
	Differences int
	Missing     int
	Unexpected  int
	Content     int
	Mode        int
}

func (c ArchiveComparison) Match() bool {
	return c.Differences == 0
}

type treeChange struct {
	path   string
	before *Entry
	after  *Entry
}

type archiveComparer struct {
	objects    *Objects
	maxChanges int
	changes    []treeChange
	unsafe     int
}

func CompareArchivePlan(ctx context.Context, repository string, request ArchiveComparisonRequest) (ArchiveComparison, error) {
	return compareArchivePlan(ctx, repository, request, openspec.PlannerWorkLimits())
}

func compareArchivePlan(ctx context.Context, repository string, request ArchiveComparisonRequest, limits openspec.WorkLimits) (ArchiveComparison, error) {
	for _, id := range []string{request.Base, request.Commit} {
		if !IsObjectID(id) {
			return ArchiveComparison{}, fmt.Errorf("%w: %w: %q", ErrReadFailed, errObjectID, id)
		}
	}
	if request.Plan.Revision() != request.Base {
		return ArchiveComparison{}, fmt.Errorf("%w: plan revision %q, base %q", ErrPlanIdentity, request.Plan.Revision(), request.Base)
	}
	planned, err := plannedEdits(request.Plan, limits.EditPaths)
	if err != nil {
		return ArchiveComparison{}, err
	}
	comparer := &archiveComparer{maxChanges: limits.SnapshotRecords}
	var comparison ArchiveComparison
	err = Read(ctx, repository, readerLimits(limits), func(objects *Objects) error {
		comparer.objects = objects
		if err := comparer.diffCommit(request.Base, request.Commit); err != nil {
			return err
		}
		comparison, err = comparer.compare(planned)
		return err
	})
	if err != nil {
		return ArchiveComparison{}, err
	}
	return comparison, nil
}

func plannedEdits(plan openspec.Plan, maxEdits int) (map[string]openspec.Edit, error) {
	edits := plan.Edits()
	if len(edits) > maxEdits {
		return nil, fmt.Errorf("%w: %d planned edits exceed the limit of %d", ErrLimit, len(edits), maxEdits)
	}
	planned := make(map[string]openspec.Edit, len(edits))
	for _, edit := range edits {
		if _, duplicate := planned[edit.Path]; duplicate {
			return nil, fmt.Errorf("%w: duplicate planned edit %q", ErrPlanIdentity, edit.Path)
		}
		planned[edit.Path] = edit
	}
	return planned, nil
}

func (c *archiveComparer) diffCommit(baseID, commitID string) error {
	commit, err := c.objects.Commit(commitID)
	if err != nil {
		return fmt.Errorf("read archive commit: %w", err)
	}
	if len(commit.Parents) != 1 || commit.Parents[0] != baseID {
		return fmt.Errorf("%w: %d parents", ErrParentMismatch, len(commit.Parents))
	}
	base, err := c.objects.Commit(baseID)
	if err != nil {
		return fmt.Errorf("read base commit: %w", err)
	}
	return c.diffTrees("", base.Tree, commit.Tree)
}

func (c *archiveComparer) diffTrees(prefix, baseID, headID string) error {
	if baseID == headID {
		return nil
	}
	base, err := c.readTree(prefix, baseID)
	if err != nil {
		return err
	}
	head, err := c.readTree(prefix, headID)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(base)+len(head))
	for name := range base {
		names = append(names, name)
	}
	for name := range head {
		if _, found := base[name]; !found {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		before, after := base[name], head[name]
		if before != nil && after != nil && *before == *after {
			continue
		}
		if !traversable(name) {
			c.unsafe++
			continue
		}
		if err := c.diffEntry(joinPath(prefix, name), before, after); err != nil {
			return err
		}
	}
	return nil
}

func (c *archiveComparer) diffEntry(path string, before, after *Entry) error {
	beforeTree, afterTree := treeID(before), treeID(after)
	if beforeTree != "" || afterTree != "" {
		if err := c.diffTrees(path, beforeTree, afterTree); err != nil {
			return err
		}
	}
	if beforeTree != "" {
		before = nil
	}
	if afterTree != "" {
		after = nil
	}
	if before == nil && after == nil {
		return nil
	}
	if len(c.changes) == c.maxChanges {
		return fmt.Errorf("%w: changed paths exceed the limit of %d", ErrLimit, c.maxChanges)
	}
	c.changes = append(c.changes, treeChange{path: path, before: before, after: after})
	return nil
}

func (c *archiveComparer) readTree(path, id string) (map[string]*Entry, error) {
	if id == "" {
		return nil, nil
	}
	entries, err := c.objects.Tree(id)
	if err != nil {
		return nil, fmt.Errorf("read tree %q: %w", path, err)
	}
	byName := make(map[string]*Entry, len(entries))
	for i := range entries {
		if _, duplicate := byName[entries[i].Name]; duplicate {
			return nil, fmt.Errorf("%w: duplicate entry in tree %q", ErrUnavailable, path)
		}
		byName[entries[i].Name] = &entries[i]
	}
	return byName, nil
}

func (c *archiveComparer) compare(planned map[string]openspec.Edit) (ArchiveComparison, error) {
	comparison := ArchiveComparison{Differences: c.unsafe, Unexpected: c.unsafe}
	for _, change := range c.changes {
		edit, inPlan := planned[change.path]
		delete(planned, change.path)
		if !inPlan {
			comparison.Differences++
			comparison.Unexpected++
			continue
		}
		if err := c.compareContent(&comparison, edit.After, change.after); err != nil {
			return ArchiveComparison{}, fmt.Errorf("compare %q: %w", change.path, err)
		}
	}
	for _, edit := range planned {
		if !sameContent(edit.Before, edit.After) {
			comparison.Differences++
			comparison.Missing++
		}
	}
	return comparison, nil
}

func (c *archiveComparer) compareContent(comparison *ArchiveComparison, expected *openspec.Content, actual *Entry) error {
	switch {
	case expected == nil && actual == nil:
		return nil
	case actual == nil:
		comparison.Differences++
		comparison.Missing++
		return nil
	case expected == nil:
		comparison.Differences++
		comparison.Unexpected++
		return nil
	}
	modeDiffers := string(expected.Mode) != actual.Mode
	contentDiffers := true
	if blobMode(actual.Mode) {
		content, err := c.objects.Blob(actual.ID)
		if err != nil {
			return err
		}
		contentDiffers = !bytes.Equal(content, expected.Bytes)
	}
	if modeDiffers || contentDiffers {
		comparison.Differences++
	}
	if modeDiffers {
		comparison.Mode++
	}
	if contentDiffers {
		comparison.Content++
	}
	return nil
}

func sameContent(a, b *openspec.Content) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Mode == b.Mode && bytes.Equal(a.Bytes, b.Bytes)
}

func treeID(entry *Entry) string {
	if entry == nil || entry.Mode != treeMode {
		return ""
	}
	return entry.ID
}

func joinPath(prefix, name string) string {
	if prefix == "" {
		return name
	}
	return prefix + "/" + name
}
