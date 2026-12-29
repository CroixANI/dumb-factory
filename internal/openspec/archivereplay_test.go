package openspec

import (
	"bytes"
	"crypto/sha1"
	"embed"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

//go:embed testdata/replay
var replayFixtures embed.FS

const (
	replayRoot          = "testdata/replay"
	replayBlobs         = replayRoot + "/blobs"
	maxReplayBytes      = 1 << 20
	replayKindHistory   = "history"
	replayKindSynthetic = "synthetic"
)

const (
	replayExact       = "exact"
	replayDifferences = "differences"
	replayRejected    = "rejected"
)

const (
	differenceMissing = "missing"
	differenceExtra   = "extra"
	differenceBefore  = "before"
	differenceMode    = "mode"
	differenceContent = "content"
)

var replayBatches = []string{
	"changed-checklist",
	"move-only",
	"ordinary-sync",
	"rewritten-requirements",
	"shared-capabilities",
	"synthetic-overlap",
	"synthetic-removed",
	"synthetic-renamed",
}

var commitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

type replayEntry struct {
	Name string `json:"name"`
	Mode Mode   `json:"mode"`
}

type replayTree struct {
	Path    string        `json:"path"`
	Absent  bool          `json:"absent"`
	Entries []replayEntry `json:"entries"`
}

type replayFile struct {
	Path string `json:"path"`
	Mode Mode   `json:"mode"`
	Blob string `json:"blob"`
}

type replayBlob struct {
	Mode Mode   `json:"mode"`
	Blob string `json:"blob"`
}

type replayEdit struct {
	Path   string      `json:"path"`
	Before *replayBlob `json:"before"`
	After  *replayBlob `json:"after"`
}

type replaySource struct {
	Kind        string `json:"kind"`
	PullRequest int    `json:"pullRequest"`
	Parent      string `json:"parent"`
	Archive     string `json:"archive"`
	Description string `json:"description"`
}

type replayDifference struct {
	Path   string `json:"path"`
	Kind   string `json:"kind"`
	Reason string `json:"reason"`
}

type replayDiagnostic struct {
	Class Class  `json:"class"`
	Code  Code   `json:"code"`
	Path  string `json:"path"`
	Line  int    `json:"line"`
}

type replayRevision struct {
	Path   string `json:"path"`
	Blob   string `json:"blob"`
	Reason string `json:"reason"`
}

type replayExpectation struct {
	Result             string             `json:"result"`
	Outcome            Outcome            `json:"outcome"`
	Reason             string             `json:"reason"`
	Differences        []replayDifference `json:"differences"`
	Notices            []replayDiagnostic `json:"notices"`
	Diagnostics        []replayDiagnostic `json:"diagnostics"`
	Revisions          []replayRevision   `json:"revisions"`
	RevisedDifferences []replayDifference `json:"revisedDifferences"`
}

type replayManifest struct {
	Batch         string            `json:"batch"`
	Source        replaySource      `json:"source"`
	Date          string            `json:"date"`
	Changes       []string          `json:"changes"`
	Trees         []replayTree      `json:"trees"`
	ParentFiles   []replayFile      `json:"parentFiles"`
	ArchiveEdits  []replayEdit      `json:"archiveEdits"`
	ExternalEdits []string          `json:"externalEdits"`
	Expected      replayExpectation `json:"expected"`
}

type replayFinding struct {
	Path string
	Kind string
}

func loadReplayManifest(t *testing.T, batch string) replayManifest {
	t.Helper()
	data, err := replayFixtures.ReadFile(replayRoot + "/" + batch + ".json")
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var manifest replayManifest
	if err := decoder.Decode(&manifest); err != nil {
		t.Fatalf("%s: %v", batch, err)
	}
	if manifest.Batch != batch {
		t.Fatalf("manifest %s names batch %q", batch, manifest.Batch)
	}
	return manifest
}

func readReplayBlob(t *testing.T, id string) []byte {
	t.Helper()
	data, err := replayFixtures.ReadFile(replayBlobs + "/" + id)
	if err != nil {
		t.Fatalf("blob %s: %v", id, err)
	}
	return data
}

func gitBlobID(content []byte) string {
	hash := sha1.New()
	hash.Write([]byte("blob " + strconv.Itoa(len(content)) + "\x00"))
	hash.Write(content)
	return hex.EncodeToString(hash.Sum(nil))
}

func (m replayManifest) revision() string {
	if m.Source.Kind == replayKindHistory {
		return m.Source.Parent
	}
	return replayKindSynthetic + "-" + m.Batch
}

func (m replayManifest) snapshotInput(t *testing.T) SnapshotInput {
	t.Helper()
	input := SnapshotInput{Revision: m.revision(), Date: m.Date, Changes: slices.Clone(m.Changes)}
	for _, recorded := range m.Trees {
		directory := Directory{Path: recorded.Path, Presence: PresencePresent}
		if recorded.Absent {
			directory.Presence = PresenceAbsent
		}
		for _, entry := range recorded.Entries {
			directory.Entries = append(directory.Entries, TreeEntry(entry))
		}
		input.Directories = append(input.Directories, directory)
	}
	for _, recorded := range m.ParentFiles {
		input.Files = append(input.Files, File{
			Path:     recorded.Path,
			Presence: PresencePresent,
			Mode:     recorded.Mode,
			Content:  readReplayBlob(t, recorded.Blob),
		})
	}
	return input
}

func (m replayManifest) historyEdits(t *testing.T) map[string]Edit {
	t.Helper()
	edits := map[string]Edit{}
	content := func(recorded *replayBlob) *Content {
		if recorded == nil {
			return nil
		}
		return &Content{Mode: recorded.Mode, Bytes: readReplayBlob(t, recorded.Blob)}
	}
	for _, recorded := range m.ArchiveEdits {
		if _, duplicate := edits[recorded.Path]; duplicate {
			t.Fatalf("%s: duplicate archive edit %s", m.Batch, recorded.Path)
		}
		edits[recorded.Path] = Edit{Path: recorded.Path, Before: content(recorded.Before), After: content(recorded.After)}
	}
	return edits
}

func compareReplay(plan Plan, history map[string]Edit) []replayFinding {
	planned := map[string]Edit{}
	var paths []string
	for _, edit := range plan.Edits() {
		planned[edit.Path] = edit
		paths = append(paths, edit.Path)
	}
	for path := range history {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	var findings []replayFinding
	for _, path := range slices.Compact(paths) {
		if kind := compareReplayEdit(planned[path], history[path]); kind != "" {
			findings = append(findings, replayFinding{Path: path, Kind: kind})
		}
	}
	return findings
}

func compareReplayEdit(planned, historical Edit) string {
	switch {
	case planned.Path == "":
		return differenceMissing
	case historical.Path == "":
		return differenceExtra
	case !sameContent(planned.Before, historical.Before, false):
		return differenceBefore
	case !sameContent(planned.After, historical.After, false):
		return differenceContent
	case !sameContent(planned.Before, historical.Before, true), !sameContent(planned.After, historical.After, true):
		return differenceMode
	}
	return ""
}

func sameContent(a, b *Content, compareMode bool) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	if compareMode && a.Mode != b.Mode {
		return false
	}
	return bytes.Equal(a.Bytes, b.Bytes)
}

func replayDiagnostics(diagnostics []Diagnostic) []replayDiagnostic {
	var recorded []replayDiagnostic
	for _, diagnostic := range diagnostics {
		recorded = append(recorded, replayDiagnostic{Class: diagnostic.Class, Code: diagnostic.Code, Path: diagnostic.Path, Line: diagnostic.Line})
	}
	return recorded
}

func reversedReplayInput(input SnapshotInput) SnapshotInput {
	reversed := SnapshotInput{Revision: input.Revision, Date: input.Date}
	reversed.Changes = slices.Clone(input.Changes)
	slices.Reverse(reversed.Changes)
	for _, directory := range input.Directories {
		directory.Entries = slices.Clone(directory.Entries)
		slices.Reverse(directory.Entries)
		reversed.Directories = append(reversed.Directories, directory)
	}
	slices.Reverse(reversed.Directories)
	reversed.Files = slices.Clone(input.Files)
	slices.Reverse(reversed.Files)
	return reversed
}

func TestReplayFixturesAreBoundedAndReproducible(t *testing.T) {
	var manifests []string
	total := 0
	stored := map[string]bool{}
	err := fs.WalkDir(replayFixtures, replayRoot, func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := replayFixtures.ReadFile(name)
		if err != nil {
			return err
		}
		total += len(data)
		switch path.Dir(name) {
		case replayRoot:
			batch, ok := strings.CutSuffix(path.Base(name), ".json")
			if !ok {
				t.Errorf("unexpected fixture %s", name)
			}
			manifests = append(manifests, batch)
		case replayBlobs:
			id := path.Base(name)
			if got := gitBlobID(data); got != id {
				t.Errorf("blob %s hashes to %s", id, got)
			}
			stored[id] = true
		default:
			t.Errorf("unexpected fixture %s", name)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if total > maxReplayBytes {
		t.Errorf("replay fixtures use %d bytes, limit %d", total, maxReplayBytes)
	}
	if !reflect.DeepEqual(manifests, replayBatches) {
		t.Fatalf("batches %v, want %v", manifests, replayBatches)
	}
	referenced := map[string]bool{}
	for _, batch := range replayBatches {
		manifest := loadReplayManifest(t, batch)
		for _, file := range manifest.ParentFiles {
			referenced[file.Blob] = true
		}
		for _, edit := range manifest.ArchiveEdits {
			for _, recorded := range []*replayBlob{edit.Before, edit.After} {
				if recorded != nil {
					referenced[recorded.Blob] = true
				}
			}
		}
		for _, revision := range manifest.Expected.Revisions {
			referenced[revision.Blob] = true
		}
	}
	if !reflect.DeepEqual(referenced, stored) {
		t.Errorf("referenced blobs %d, stored blobs %d", len(referenced), len(stored))
	}
}

func TestReplayFixtureProvenance(t *testing.T) {
	for _, batch := range replayBatches {
		t.Run(batch, func(t *testing.T) {
			manifest := loadReplayManifest(t, batch)
			source := manifest.Source
			switch source.Kind {
			case replayKindHistory:
				if !commitPattern.MatchString(source.Parent) || !commitPattern.MatchString(source.Archive) || source.PullRequest <= 0 {
					t.Errorf("history source %+v lacks commit or pull request provenance", source)
				}
			case replayKindSynthetic:
				if source.Description == "" || source.Parent != "" || source.Archive != "" || source.PullRequest != 0 {
					t.Errorf("synthetic source %+v must describe itself without commits", source)
				}
			default:
				t.Errorf("source kind %q", source.Kind)
			}
			parentBlobs := map[string]replayFile{}
			for _, file := range manifest.ParentFiles {
				parentBlobs[file.Path] = file
			}
			for _, edit := range manifest.ArchiveEdits {
				if !strings.HasPrefix(edit.Path, openspecPath+"/") {
					t.Errorf("archive edit %s is outside %s", edit.Path, openspecPath)
				}
				if edit.Before == nil {
					continue
				}
				parent, recorded := parentBlobs[edit.Path]
				if !recorded || parent.Blob != edit.Before.Blob || parent.Mode != edit.Before.Mode {
					t.Errorf("archive edit %s does not start from the recorded parent file", edit.Path)
				}
			}
			for _, external := range manifest.ExternalEdits {
				if strings.HasPrefix(external, openspecPath+"/") {
					t.Errorf("external edit %s is inside %s", external, openspecPath)
				}
			}
			if !slices.IsSorted(manifest.ExternalEdits) {
				t.Errorf("external edits are not sorted: %v", manifest.ExternalEdits)
			}
		})
	}
}

func TestReplayArchives(t *testing.T) {
	for _, batch := range replayBatches {
		t.Run(batch, func(t *testing.T) {
			manifest := loadReplayManifest(t, batch)
			expected := manifest.Expected
			if expected.Reason == "" {
				t.Errorf("expectation has no reason")
			}
			input := manifest.snapshotInput(t)
			result := PlanArchive(NewSnapshot(input))
			if reversed := PlanArchive(NewSnapshot(reversedReplayInput(input))); !reflect.DeepEqual(reversed, result) {
				t.Errorf("result depends on inventory order")
			}
			if result.Outcome() != expected.Outcome {
				t.Fatalf("outcome %q, want %q; diagnostics %v", result.Outcome(), expected.Outcome, result.Diagnostics())
			}
			plan, planned := result.Plan()
			switch expected.Result {
			case replayExact, replayDifferences:
				if !planned {
					t.Fatalf("result %q needs a plan", expected.Result)
				}
				if (expected.Result == replayExact) != (len(expected.Differences) == 0) {
					t.Errorf("result %q lists %d differences", expected.Result, len(expected.Differences))
				}
				checkReplayFindings(t, "replay", expected.Differences, compareReplay(plan, manifest.historyEdits(t)))
				if got := replayDiagnostics(plan.Notices()); !reflect.DeepEqual(got, expected.Notices) {
					t.Errorf("notices %+v, want %+v", got, expected.Notices)
				}
			case replayRejected:
				if planned {
					t.Fatalf("rejected replay returned a plan")
				}
				if len(expected.Diagnostics) == 0 {
					t.Errorf("rejected replay lists no diagnostics")
				}
				if got := replayDiagnostics(result.Diagnostics()); !reflect.DeepEqual(got, expected.Diagnostics) {
					t.Errorf("diagnostics %+v, want %+v", got, expected.Diagnostics)
				}
			default:
				t.Fatalf("expected result %q", expected.Result)
			}
			if len(expected.Revisions) > 0 {
				replayRevisedInputs(t, manifest)
			}
		})
	}
}

func TestCompareReplayReportsEachDifference(t *testing.T) {
	text := func(mode Mode, value string) *Content { return &Content{Mode: mode, Bytes: []byte(value)} }
	plan := NewPlan("revision", "2026-12-29", []Edit{
		{Path: "openspec/a", Before: text(ModeRegular, "a")},
		{Path: "openspec/b", Before: text(ModeRegular, "b"), After: text(ModeRegular, "planned")},
		{Path: "openspec/c", After: text(ModeRegular, "c")},
		{Path: "openspec/d", After: text(ModeRegular, "d")},
		{Path: "openspec/e", Before: text(ModeRegular, "planned")},
		{Path: "openspec/f", After: text(ModeRegular, "f")},
		{Path: "openspec/h", Before: text(ModeRegular, "h")},
		{Path: "openspec/i", Before: text(ModeRegular, "i"), After: text(ModeRegular, "next")},
	}, nil)
	history := map[string]Edit{
		"openspec/a": {Path: "openspec/a", Before: text(ModeRegular, "a")},
		"openspec/b": {Path: "openspec/b", Before: text(ModeRegular, "b"), After: text(ModeRegular, "history")},
		"openspec/c": {Path: "openspec/c", After: text(ModeExecutable, "c")},
		"openspec/e": {Path: "openspec/e", Before: text(ModeRegular, "history")},
		"openspec/f": {Path: "openspec/f", Before: text(ModeRegular, "f"), After: text(ModeRegular, "f")},
		"openspec/g": {Path: "openspec/g", Before: text(ModeRegular, "g")},
		"openspec/h": {Path: "openspec/h", Before: text(ModeExecutable, "h")},
		"openspec/i": {Path: "openspec/i", Before: text(ModeExecutable, "i"), After: text(ModeRegular, "next")},
	}
	want := []replayFinding{
		{Path: "openspec/b", Kind: differenceContent},
		{Path: "openspec/c", Kind: differenceMode},
		{Path: "openspec/d", Kind: differenceExtra},
		{Path: "openspec/e", Kind: differenceBefore},
		{Path: "openspec/f", Kind: differenceBefore},
		{Path: "openspec/g", Kind: differenceMissing},
		{Path: "openspec/h", Kind: differenceMode},
		{Path: "openspec/i", Kind: differenceMode},
	}
	if got := compareReplay(plan, history); !reflect.DeepEqual(got, want) {
		t.Fatalf("findings %+v, want %+v", got, want)
	}
}

func replayRevisedInputs(t *testing.T, manifest replayManifest) {
	t.Helper()
	input := manifest.snapshotInput(t)
	history := manifest.historyEdits(t)
	for _, revision := range manifest.Expected.Revisions {
		if revision.Reason == "" {
			t.Errorf("revision of %s has no reason", revision.Path)
		}
		content := readReplayBlob(t, revision.Blob)
		i := slices.IndexFunc(input.Files, func(file File) bool { return file.Path == revision.Path })
		removal, recorded := history[revision.Path]
		if i < 0 || !recorded || removal.Before == nil {
			t.Fatalf("revision of %s does not name a recorded parent file", revision.Path)
		}
		input.Files[i].Content = content
		removal.Before = &Content{Mode: removal.Before.Mode, Bytes: content}
		history[revision.Path] = removal
	}
	result := PlanArchive(NewSnapshot(input))
	plan, planned := result.Plan()
	if !planned {
		t.Fatalf("revised replay %q; diagnostics %v", result.Outcome(), result.Diagnostics())
	}
	checkReplayFindings(t, "revised replay", manifest.Expected.RevisedDifferences, compareReplay(plan, history))
}

func checkReplayFindings(t *testing.T, label string, differences []replayDifference, findings []replayFinding) {
	t.Helper()
	var want []replayFinding
	for _, difference := range differences {
		if difference.Reason == "" {
			t.Errorf("%s difference %s %s has no reason", label, difference.Kind, difference.Path)
		}
		want = append(want, replayFinding{Path: difference.Path, Kind: difference.Kind})
	}
	if !reflect.DeepEqual(findings, want) {
		t.Errorf("%s findings %+v, want %+v", label, findings, want)
	}
}
