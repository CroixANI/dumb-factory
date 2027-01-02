package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"dumb-factory/internal/git"
)

var folderTestProviders = []string{SessionProviderClaude, SessionProviderCodex}

type folderTestSession struct {
	id, parent, cwd, later string
}

func writeFolderTestSessions(t *testing.T, home, provider string, sessions ...folderTestSession) {
	t.Helper()
	for index, s := range sessions {
		switch provider {
		case SessionProviderClaude:
			writeClaudeFolderTestSession(t, home, s)
		case SessionProviderCodex:
			writeCodexFolderTestSession(t, home, index, s)
		default:
			t.Fatalf("unknown provider %q", provider)
		}
	}
}

func writeClaudeFolderTestSession(t *testing.T, home string, s folderTestSession) {
	t.Helper()
	if s.parent != "" {
		writeClaudeTestLog(t, home, "-project/"+s.parent+"/subagents/agent-"+s.id+".jsonl", claudeTestHead(t, s.parent, s.id, s.cwd))
		return
	}
	lines := []string{claudeTestHead(t, s.id, "", s.cwd)}
	if s.later != "" {
		lines = append(lines, claudeTestHead(t, s.id, "", s.later))
	}
	writeClaudeTestLog(t, home, "-project/"+s.id+".jsonl", append(lines, claudeTestTotal(t, 10))...)
}

func writeCodexFolderTestSession(t *testing.T, home string, index int, s folderTestSession) {
	t.Helper()
	path := writeCodexTestSession(t, home, codexTestSession{
		dir: codexTestActive, started: fmt.Sprintf("09-%02d-00", index), id: s.id, parent: s.parent, cwd: s.cwd,
	})
	if s.later == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	line := claudeTestLine(t, map[string]any{"type": "turn_context", "payload": map[string]any{"cwd": s.later}})
	if _, err := f.WriteString(line + "\n"); err != nil {
		t.Fatal(err)
	}
}

func mkdirFolderTest(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSelectFolderSessionsMatchOnlyTheExactInitialFolder(t *testing.T) {
	base := t.TempDir()
	folder := mkdirFolderTest(t, filepath.Join(base, "work"))
	sub := mkdirFolderTest(t, filepath.Join(folder, "sub"))
	other := mkdirFolderTest(t, filepath.Join(base, "other"))
	gone := filepath.Join(base, "gone")
	link := filepath.Join(base, "link")
	linked := os.Symlink(folder, link) == nil
	for _, provider := range folderTestProviders {
		t.Run(provider, func(t *testing.T) {
			home := t.TempDir()
			writeFolderTestSessions(t, home, provider,
				folderTestSession{id: "a-exact", cwd: folder},
				folderTestSession{id: "b-moved", cwd: folder + string(filepath.Separator), later: other},
				folderTestSession{id: "c-arrived", cwd: other, later: folder},
				folderTestSession{id: "d-sub", cwd: sub},
				folderTestSession{id: "e-unrelated", cwd: other},
				folderTestSession{id: "f-child", parent: "e-unrelated", cwd: folder},
				folderTestSession{id: "g-child", parent: "a-exact", cwd: other},
				folderTestSession{id: "h-gone", cwd: gone},
				folderTestSession{id: "i-dotted", cwd: sub + string(filepath.Separator) + ".."},
			)
			cases := map[string]struct {
				folder string
				want   []string
			}{
				"exact":            {folder, []string{"a-exact", "b-moved", "i-dotted"}},
				"subfolder":        {sub, []string{"d-sub"}},
				"unrelated":        {other, []string{"c-arrived", "e-unrelated"}},
				"missing folder":   {gone, []string{"h-gone"}},
				"never used":       {filepath.Join(base, "never"), nil},
				"parent of folder": {base, nil},
			}
			if linked {
				cases["link"] = struct {
					folder string
					want   []string
				}{link, []string{"a-exact", "b-moved", "i-dotted"}}
			}
			for name, tc := range cases {
				found, err := SelectFolderSessions(provider, home, tc.folder, allowCodexTestFolder)
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				if want := (FolderSessions{RootIDs: tc.want}); !reflect.DeepEqual(found, want) {
					t.Errorf("%s: sessions = %+v, want %+v", name, found, want)
				}
			}
		})
	}
}

func TestSelectFolderSessionsResolveARelativeFolderFromTheCurrentFolder(t *testing.T) {
	base := t.TempDir()
	folder := mkdirFolderTest(t, filepath.Join(base, "work"))
	previous, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(base); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(previous); err != nil {
			t.Error(err)
		}
	})
	for _, provider := range folderTestProviders {
		home := t.TempDir()
		writeFolderTestSessions(t, home, provider,
			folderTestSession{id: "a-root", cwd: folder},
			folderTestSession{id: "b-base", cwd: base},
		)
		var checked []string
		check := func(folder string) error {
			checked = append(checked, folder)
			return nil
		}
		found, err := SelectFolderSessions(provider, home, "work", check)
		if err != nil {
			t.Fatalf("%s: %v", provider, err)
		}
		if !reflect.DeepEqual(found.RootIDs, []string{"a-root"}) || !reflect.DeepEqual(checked, []string{"work"}) {
			t.Errorf("%s: sessions = %q after checking %q, want a-root after checking work", provider, found.RootIDs, checked)
		}
	}
}

func TestSelectFolderSessionsExcludeTheOtherProvider(t *testing.T) {
	folder := t.TempDir()
	home := t.TempDir()
	writeFolderTestSessions(t, home, SessionProviderClaude, folderTestSession{id: "claude-root", cwd: folder})
	writeFolderTestSessions(t, home, SessionProviderCodex, folderTestSession{id: "codex-root", cwd: folder})
	for provider, want := range map[string]string{SessionProviderClaude: "claude-root", SessionProviderCodex: "codex-root"} {
		found, err := SelectFolderSessions(provider, home, folder, allowCodexTestFolder)
		if err != nil {
			t.Fatalf("%s: %v", provider, err)
		}
		if !reflect.DeepEqual(found, FolderSessions{RootIDs: []string{want}}) {
			t.Errorf("%s: sessions = %+v, want only %s", provider, found, want)
		}
	}
	if _, err := SelectFolderSessions("other", home, folder, allowCodexTestFolder); err == nil {
		t.Error("an unknown provider selected sessions")
	}
}

func TestSelectFolderSessionsRefuseAFactoryFolderBeforeReadingLogs(t *testing.T) {
	factory := filepath.Join(os.TempDir(), "dumb-factory", "worktrees", "synthetic-folder")
	base := t.TempDir()
	folders := []string{factory, filepath.Join(factory, "sub")}
	link := filepath.Join(base, "worktree")
	linked := os.Symlink(factory, link) == nil
	if linked {
		folders = append(folders, link, filepath.Join(link, "sub"))
	}
	checkFolder := func(folder string) error {
		_, err := git.ResolveWorkFolder(context.Background(), folder)
		return err
	}
	for _, provider := range folderTestProviders {
		home := t.TempDir()
		writeFolderTestSessions(t, home, provider,
			folderTestSession{id: "a-factory", cwd: factory},
			folderTestSession{id: "b-link", cwd: link},
		)
		for _, folder := range folders {
			touched := false
			source := folderSessionSources[provider]
			list, readMeta := source.list, source.readMeta
			source.list = func(home string) (folderSessionLogs, error) {
				touched = true
				return list(home)
			}
			source.readMeta = func(path string) (SessionLogMeta, error) {
				touched = true
				return readMeta(path)
			}
			found, err := selectFolderSessions(source, home, folder, checkFolder)
			if !errors.Is(err, git.ErrFactoryFolder) || touched || found.RootIDs != nil {
				t.Errorf("%s in %s: sessions = %+v, err = %v, logs touched %t; want a refusal before reading logs", provider, folder, found, err, touched)
			}
		}
		if _, err := SelectFolderSessions(provider, home, link, checkFolder); linked && !errors.Is(err, git.ErrFactoryFolder) {
			t.Errorf("%s: link into a factory worktree = %v, want %v", provider, err, git.ErrFactoryFolder)
		}
		found, err := SelectFolderSessions(provider, home, base, checkFolder)
		if err != nil || found.RootIDs != nil {
			t.Errorf("%s: sessions in the folder of the link = %+v, %v; want none", provider, found, err)
		}
	}
}

func TestSelectFolderSessionsRejectAnEmptyFolder(t *testing.T) {
	for _, provider := range folderTestProviders {
		for _, folder := range []string{"", "  "} {
			checked := false
			_, err := SelectFolderSessions(provider, t.TempDir(), folder, func(string) error {
				checked = true
				return nil
			})
			if !errors.Is(err, errEmptySessionFolder) || checked {
				t.Errorf("%s with %q: err = %v, checked %t; want %v before the check", provider, folder, err, checked, errEmptySessionFolder)
			}
		}
	}
}
