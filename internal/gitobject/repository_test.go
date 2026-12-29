package gitobject

import (
	"bytes"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/git/gittest"
	"dumb-factory/internal/testcmd"
)

const realGitEnv = "DUMB_FACTORY_TEST_REAL_GIT"

func TestMain(m *testing.M) {
	testcmd.Dispatch(runGitFixture)
	os.Exit(m.Run())
}

func runGitFixture(c testcmd.Command) int {
	switch c.Mode {
	case "legacy-git":
		if slices.Contains(c.Args, "--no-lazy-fetch") {
			return 129
		}
		testcmd.Must(os.Unsetenv("GIT_NO_LAZY_FETCH"))
		testcmd.Append(c.Data[0], strings.Join(c.Args, " ")+"\n")
		return testcmd.Run(os.Getenv(realGitEnv), c.Args...)
	case "hang":
		time.Sleep(time.Minute)
		return 0
	case "long-header":
		_, err := os.Stdout.Write(append(bytes.Repeat([]byte("x"), 4*maxHeaderBytes), '\n'))
		testcmd.Must(err)
		time.Sleep(time.Minute)
		return 0
	}
	return 99
}

func installGit(t *testing.T, mode string, data ...string) {
	t.Helper()
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("Git unavailable")
	}
	dir := t.TempDir()
	testcmd.Install(t, filepath.Join(dir, "git"), mode, data...)
	t.Setenv(realGitEnv, gitPath)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func gitSupportsNoLazyFetch() bool {
	return exec.Command("git", "--no-lazy-fetch", "version").Run() == nil
}

type rawEntry struct {
	mode, name, id string
}

type repository struct {
	t   *testing.T
	dir string
}

func newRepository(t *testing.T, format string) repository {
	t.Helper()
	gittest.Isolate(t)
	dir := filepath.Join(t.TempDir(), "repo")
	gittest.Git(t, "", false, "init", "-q", "--object-format="+format, dir)
	return repository{t: t, dir: dir}
}

func (r repository) git(input []byte, args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", r.dir}, args...)...)
	cmd.Stdin = bytes.NewReader(input)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		r.t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimSpace(stdout.String())
}

func (r repository) blob(content string) string {
	r.t.Helper()
	return r.git([]byte(content), "hash-object", "-w", "--stdin")
}

func (r repository) tree(entries ...rawEntry) string {
	r.t.Helper()
	var data []byte
	for _, entry := range entries {
		id, err := hex.DecodeString(entry.id)
		if err != nil {
			r.t.Fatal(err)
		}
		data = append(data, entry.mode+" "+entry.name+"\x00"...)
		data = append(data, id...)
	}
	return r.git(data, "hash-object", "-t", "tree", "-w", "--literally", "--stdin")
}

func (r repository) commit(tree string, parents ...string) string {
	r.t.Helper()
	args := []string{"commit-tree", tree, "-m", "snapshot"}
	for _, parent := range parents {
		args = append(args, "-p", parent)
	}
	return r.git(nil, args...)
}

func (r repository) missingID() string {
	r.t.Helper()
	return strings.Repeat("e", len(r.blob("")))
}

func (r repository) nest(path string, leaf ...rawEntry) string {
	r.t.Helper()
	parts := strings.Split(path, "/")
	id := r.tree(leaf...)
	for i := len(parts) - 1; i > 0; i-- {
		id = r.tree(rawEntry{"40000", parts[i], id})
	}
	return r.commit(r.tree(rawEntry{"40000", parts[0], id}))
}
