package acp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestCoderPermissionScope(t *testing.T) {
	checkout := filepath.Join(t.TempDir(), "checkout")
	if err := os.Mkdir(checkout, 0700); err != nil {
		t.Fatal(err)
	}
	root, info, err := coderCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := client{Attempt: fixture(root), policy: coderPolicy, checkout: info, ctx: ctx, editsActive: true}
	for _, path := range []string{filepath.Join(root, "a.go"), filepath.Join(outside, "private")} {
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{
		"dirlink": outside, "filelink": filepath.Join(outside, "private"), "dangling": filepath.Join(outside, "absent"),
	} {
		if err := os.Symlink(target, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(filepath.Join(outside, "private"), filepath.Join(root, "hardlink")); err != nil {
		t.Fatal(err)
	}
	marshal := func(v object) json.RawMessage {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	check := func(call toolCall, allowed bool) {
		t.Helper()
		if got := c.permitted(call); got != allowed {
			t.Errorf("%s %s got %t, want %t", call.Kind, call.RawInput, got, allowed)
		}
	}
	write := func(path string) toolCall {
		return toolCall{Kind: "edit", RawInput: marshal(object{"tool": "write_file", "cwd": root, "path": path, "content": "text"})}
	}
	for _, path := range []string{"a.go", "new/nested/file.go", "docs/résumé notes.md", filepath.Join(root, "a.go")} {
		check(write(path), true)
	}
	for _, path := range []string{"", ".", "..", "../private", "x/../a.go", "./a.go", "x//file", "dir/", "a.go/file",
		outside, root, root + "/x/../a.go", "filelink", "dangling", "dirlink/new", "hardlink",
		".git", ".git/config", "sub/.GiT/config", ".git./config", "GIT~1/config", ".git:stream",
		".ssh/config", "nested/.env.example", "id.pem", "id.key", "a\\b", "a*"} {
		check(write(path), false)
	}
	check(toolCall{Kind: "read", RawInput: marshal(object{"tool": "read_file", "cwd": root, "path": "a.go"})}, true)
	check(toolCall{Kind: "read", RawInput: marshal(object{"tool": "read_file", "cwd": root, "path": "missing"})}, false)
	check(toolCall{Kind: "edit", RawInput: marshal(object{"tool": "write_file", "cwd": outside, "path": "a.go"})}, false)
	check(toolCall{Kind: "edit", RawInput: marshal(object{"tool": "write_file", "cwd": root, "path": "a.go", "to": outside})}, false)
	check(toolCall{Kind: "execute", RawInput: marshal(object{"tool": "exec", "cwd": root, "argv": diffArgs(c.Attempt)})}, false)
	command := marshal(object{"CommandLine": "git push", "Cwd": root})
	check(toolCall{Kind: "execute", Name: "run_command", RawInput: command, Args: command}, false)
	check(toolCall{Kind: "edit", Name: "run_command", RawInput: command, Args: command}, false)
	check(toolCall{Kind: "other", RawInput: marshal(object{"tool": "submit_review", "server": c.Server.Name, "arguments": object{}})}, false)

	raw := marshal(object{"TargetFile": filepath.Join(root, "a.go"), "CodeContent": "updated", "Overwrite": true})
	native := toolCall{Name: "write_to_file", Kind: "edit", Args: raw, RawInput: raw, Locations: []struct{ Path string }{{"a.go"}}}
	check(native, true)
	native.Locations[0].Path = outside
	check(native, false)
	native.Locations = nil
	native.Args = marshal(object{"TargetFile": outside})
	check(native, false)

	c.editsActive = false
	check(write("a.go"), false)
	c.editsActive = true
	cancel()
	check(write("a.go"), false)
	c.ctx = context.Background()
	if err := os.Rename(root, root+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	check(write("a.go"), false)
}
