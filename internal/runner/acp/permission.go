package acp

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

type toolCall struct {
	ToolCallID, Kind, Name string
	Locations              []struct{ Path string }
	Args                   json.RawMessage
	RawInput               json.RawMessage
}
type option struct{ OptionID, Kind string }

var errDenied = errors.New("ACP tool permission denied")

func (c *client) permission(f frame) error {
	var id any
	d := json.NewDecoder(bytes.NewReader(f.ID))
	d.UseNumber()
	if d.Decode(&id) != nil {
		return errors.New("missing ACP permission ID")
	}
	switch id.(type) {
	case string, json.Number:
	default:
		return errors.New("invalid ACP permission ID")
	}
	var p struct {
		SessionID string
		ToolCall  toolCall
		Options   []option
	}
	if json.Unmarshal(f.Params, &p) != nil {
		return errors.New("invalid ACP permission")
	}
	p.ToolCall = c.normalize(p.ToolCall)
	allowed := p.SessionID == c.session && p.ToolCall.ToolCallID != "" && c.permitted(p.ToolCall)
	if allowed && c.gate != nil {
		allowed = c.gate.record(c.Attempt, p.ToolCall)
	}
	kind := "reject_once"
	if allowed {
		kind = "allow_once"
	}
	outcome := object{"outcome": "cancelled"}
	seen := map[string]bool{}
	for _, o := range p.Options {
		if o.OptionID == "" || seen[o.OptionID] {
			return errors.New("ambiguous ACP permission options")
		}
		seen[o.OptionID] = true
		if o.Kind == kind {
			outcome = object{"outcome": "selected", "optionId": o.OptionID}
		}
	}
	if err := c.send(object{"id": f.ID, "result": object{"outcome": outcome}}); err != nil {
		return err
	}
	if !allowed || outcome["outcome"] != "selected" {
		c.report.Attempt.Denied++
		return errDenied
	}
	c.report.Attempt.Allowed++
	return nil
}

func exactInput(raw json.RawMessage, dst any) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(dst) == nil
}

func (c *client) permitted(t toolCall) bool {
	if c.policy == coderPolicy {
		return c.coderPermitted(t)
	}
	switch t.Kind {
	case "execute":
		var p struct {
			Tool, Cwd string
			Argv      []string
		}
		return exactInput(t.RawInput, &p) && p.Tool == "exec" && p.Cwd == c.Dir && c.gitRead(p.Argv)
	case "read":
		var p struct{ Tool, Cwd, Path string }
		if !exactInput(t.RawInput, &p) || p.Tool != "read_file" || p.Cwd != c.Dir || !c.literalPath(p.Path) {
			return false
		}
		root, err := filepath.EvalSymlinks(c.Dir)
		if err != nil {
			return false
		}
		path := filepath.Join(root, filepath.FromSlash(p.Path))
		actual, err := filepath.EvalSymlinks(path)
		if err != nil || actual != path {
			return false
		}
		info, err := os.Stat(actual)
		return err == nil && info.Mode().IsRegular()
	case "other":
		return c.submissionPermitted(t, "submit_review")
	}
	return false
}

func (c *client) submissionPermitted(t toolCall, name string) bool {
	var p struct {
		Tool, Server string
		Arguments    json.RawMessage
	}
	return exactInput(t.RawInput, &p) && p.Tool == name && p.Server == c.Server.Name && len(p.Arguments) > 0 && p.Arguments[0] == '{'
}

var plainPath = regexp.MustCompile(`^[a-zA-Z0-9_./-]+$`)

func (c *client) literalPath(path string) bool {
	return c.Paths[path] && fs.ValidPath(path) && path != "." && filepath.IsLocal(path) && plainPath.MatchString(path)
}

var gitReadPrefix = []string{"git", "--no-pager", "--no-optional-locks", "--no-replace-objects", "--no-lazy-fetch", "--literal-pathspecs", "-c", "core.fsmonitor=false"}

var showArgs = []string{"show", "--no-ext-diff", "--no-textconv"}

func ShowCommand(head, path string) string {
	return strings.Join(gitReadPrefix, " ") + " " + strings.Join(showArgs, " ") + " " + head + ":" + path + " --"
}

func readDiffArgs(base, head string) []string {
	return []string{"diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--ignore-submodules=all", base, head, "--"}
}

func DiffCommand(base, head, path string) string {
	return strings.Join(gitReadPrefix, " ") + " " + strings.Join(readDiffArgs(base, head), " ") + " " + path
}

func ListChangesCommand(base, head string) string {
	return strings.Join(gitReadPrefix, " ") + " diff --name-only --no-ext-diff --no-textconv --no-renames --ignore-submodules=all " + base + " " + head + " --"
}

func (c *client) gitRead(argv []string) bool {
	prefix := gitReadPrefix
	if len(argv) <= len(prefix) || !slices.Equal(argv[:len(prefix)], prefix) {
		return false
	}
	args := argv[len(prefix):]
	switch args[0] {
	case "status":
		return slices.Equal(args, []string{"status", "--short", "--untracked-files=no", "--ignore-submodules=all"})
	case "ls-files":
		return slices.Equal(args, []string{"ls-files", "--cached"})
	case "log":
		return slices.Equal(args, []string{"log", "--no-patch", "--no-notes", "--format=%H", c.MergeBase + ".." + c.Head, "--"})
	case "show":
		if len(args) != 5 || !slices.Equal(args[:3], showArgs) || args[4] != "--" {
			return false
		}
		rev, path, ok := strings.Cut(args[3], ":")
		return ok && (rev == c.Head || rev == c.MergeBase) && c.literalPath(path)
	case "diff":
		if len(args) == 9 && args[1] == "--name-only" {
			return slices.Equal(argv, strings.Split(ListChangesCommand(c.MergeBase, c.Head), " "))
		}
		return len(args) == 9 && slices.Equal(args[:8], readDiffArgs(c.MergeBase, c.Head)) && c.literalPath(args[8])
	}
	return false
}

func (c *client) normalize(t toolCall) toolCall {
	if (t.Name == "" && t.Args == nil) || (c.policy == coderPolicy && t.Name != "call_mcp_tool") {
		return t
	}
	denied := toolCall{}
	if !bytes.Equal(t.Args, t.RawInput) {
		return denied
	}
	if t.Kind == "execute" && t.Name == "call_mcp_tool" {
		var input struct {
			ServerName, ToolName string
			Arguments            json.RawMessage
		}
		name := "submit_review"
		if c.policy == coderPolicy {
			name = "submit_result"
		}
		if !exactInput(t.Args, &input) || input.ServerName != c.Server.Name || input.ToolName != name {
			return denied
		}
		t.Kind, t.Name, t.Args = "other", "", nil
		t.RawInput, _ = json.Marshal(object{"tool": input.ToolName, "server": input.ServerName, "arguments": input.Arguments})
		return t
	}
	if t.Kind == "execute" && t.Name == "run_command" {
		var input struct {
			CommandLine, ToolSummary string
			WaitMsBeforeAsync        int
			Cwd                      string
		}
		if !exactInput(t.Args, &input) || (input.Cwd != "" && input.Cwd != c.Dir) {
			return denied
		}
		argv := strings.Split(input.CommandLine, " ")
		if !c.gitRead(argv) {
			return denied
		}
		t.RawInput, _ = json.Marshal(object{"tool": "exec", "cwd": c.Dir, "argv": argv})
		return t
	}
	return denied
}
