package git

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const guardProbe = "dumb-factory pre-push guard\n"

type pushGuard struct {
	Repo, FetchURL, PushURL, Branch, Before, Fix string
}

// Copy rather than link: the temporary hook must have its own permissions
// and remain bound to this binary even if the installation is replaced.
func (p *PreservedFixPush) installGuard(dir string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	src, err := os.Open(exe)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	name := "pre-push"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	dst, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(dst, src)
	if err := errors.Join(copyErr, dst.Close()); err != nil {
		return err
	}
	data, err := json.Marshal(pushGuard{p.repo, p.fetchURL, p.pushURL, p.branch, p.before, p.fix})
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "guard.json"), data, 0600)
}

// RunPreservedPushHook handles Git's private entry point before CLI parsing.
// Once invoked as a hook, never fall through to normal factory startup.
func RunPreservedPushHook() (code int, hook bool) {
	name := filepath.Base(os.Args[0])
	if name != "pre-push" && name != "pre-push.exe" {
		return 0, false
	}
	exe, err := os.Executable()
	if err != nil {
		return 1, true
	}
	dir := filepath.Dir(exe)
	if !strings.HasPrefix(filepath.Base(dir), "dumb-factory-pre-push-") {
		return 1, true
	}
	data, err := os.ReadFile(filepath.Join(dir, "guard.json"))
	var g pushGuard
	if err != nil || json.Unmarshal(data, &g) != nil {
		return 1, true
	}
	if len(os.Args) == 2 && os.Args[1] == "--probe" {
		if os.WriteFile(filepath.Join(dir, "pre-push.probe"), []byte(guardProbe), 0600) != nil {
			return 1, true
		}
		return 0, true
	}
	if !g.allow(filepath.Base(dir), os.Args[1:], os.Stdin) {
		return 1, true
	}
	return 0, true
}

func (g pushGuard) allow(remote string, args []string, input io.Reader) bool {
	if len(args) != 2 || args[0] != remote || args[1] != g.PushURL ||
		ValidateBranchName(g.Branch) != nil || !IsCommitID(g.Before) || !IsCommitID(g.Fix) || g.Before == g.Fix {
		return false
	}
	// Git sends one LF-terminated record per update after advertisement.
	// Reject extra updates and truncated records, including a partial second line.
	record, err := io.ReadAll(io.LimitReader(input, 64<<10))
	if err != nil || len(record) == 64<<10 || !g.matchesUpdate(string(record)) {
		return false
	}

	ctx := context.Background()
	p := PreservedFixPush{checker: NewChecker(nil), repo: g.Repo, fetchURL: g.FetchURL, pushURL: g.PushURL,
		branch: g.Branch, before: g.Before, fix: g.Fix, ref: "refs/dumb-factory/preserved/resume-fix-" + g.Fix}
	if p.checkOrigin(ctx) != nil || p.checkLocal(ctx) != nil {
		return false
	}
	if _, err := p.checker.run(ctx, "", "config", "--get-all", "remote."+remote+".fetch"); !missingHookConfig(err) {
		return false
	}
	list, err := p.checker.run(ctx, "", "worktree", "list", "--porcelain")
	if err != nil || list == "" {
		return false
	}
	for _, entry := range parseWorktreeList(list) {
		if entry.branch == BranchRef(g.Branch) {
			return false
		}
	}
	return true
}

func (g pushGuard) matchesUpdate(record string) bool {
	source, rest, ok := strings.Cut(record, " ")
	return ok && source != "" && !strings.ContainsAny(source, "\r\n\t") &&
		rest == g.Fix+" "+BranchRef(g.Branch)+" "+g.Before+"\n"
}
