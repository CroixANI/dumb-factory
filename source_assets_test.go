package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestSourceAssets(t *testing.T) {
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if !d.Type().IsRegular() {
			return nil
		}
		switch strings.ToLower(filepath.Ext(path)) {
		case ".sh", ".bash", ".zsh", ".ps1", ".cmd", ".bat":
			t.Errorf("%s: replace the script with Go or internal/testcmd", path)
		case ".go":
			return checkSourceAssets(path, nil, func(pos token.Position, problem string) { t.Errorf("%s: %s", pos, problem) })
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

var shellName = regexp.MustCompile(`(?i)^(?:(?:ba|da|z|k|fi)?sh|cmd|powershell|pwsh)(?:\.exe)?$`)
var inlineDocument = regexp.MustCompile(`(?s)^(?:(?:query|mutation|subscription|fragment)\b[^{]*\{|<!DOCTYPE html|<html\b|<script\b|<style\b|\{.*"(?:\$schema|properties)"\s*:)|\{\{.*\}\}`)

func literalText(expr ast.Node) (string, bool) {
	switch n := expr.(type) {
	case *ast.BasicLit:
		if n.Kind == token.STRING {
			value, err := strconv.Unquote(n.Value)
			return value, err == nil
		}
	case *ast.ParenExpr:
		return literalText(n.X)
	case *ast.BinaryExpr:
		if n.Op == token.ADD {
			left, ok := literalText(n.X)
			if !ok {
				return "", false
			}
			right, ok := literalText(n.Y)
			return left + right, ok
		}
	}
	return "", false
}

func checkSourceAssets(path string, src any, report func(token.Position, string)) error {
	set := token.NewFileSet()
	file, err := parser.ParseFile(set, path, src, parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	test := strings.HasSuffix(path, "_test.go")
	ast.Inspect(file, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.BasicLit, *ast.BinaryExpr:
			value, ok := literalText(n)
			if !ok {
				return true
			}
			pos := set.PositionFor(n.Pos(), false)
			text := strings.TrimSpace(value)
			multiline := pos.Line != set.PositionFor(n.End(), false).Line && strings.Contains(text, "\n")
			if strings.HasPrefix(text, "#!") && len(text) > 2 {
				report(pos, "replace inline scripts with Go or internal/testcmd")
			} else if !test && (inlineDocument.MatchString(text) || strings.Count(text, "\n") >= 3 || multiline) {
				report(pos, "move the document or template to an embedded asset")
			}
			return false
		case *ast.CallExpr:
			if shellCommand(n) {
				report(set.PositionFor(n.Pos(), false), "invoke the program directly without a shell")
			}
		}
		return true
	})
	return nil
}

func shellCommand(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	index := 0
	switch sel.Sel.Name {
	case "Command", "LookPath":
	case "CommandContext":
		index = 1
	case "Converse":
		index = 3
	case "Run":
		pkg, ok := sel.X.(*ast.Ident)
		if !ok {
			return false
		}
		switch pkg.Name {
		case "hostcmd":
			index = 2
		case "testcmd":
		default:
			return false
		}
	default:
		return false
	}
	if len(call.Args) <= index {
		return false
	}
	name, ok := literalText(call.Args[index])
	if !ok {
		return false
	}
	return shellName.MatchString(filepath.Base(strings.ReplaceAll(name, `\`, "/")))
}

func TestSourceAssetsExamples(t *testing.T) {
	for _, tc := range []struct {
		path, expr string
		reject     bool
	}{
		{"a.go", `"query Open { viewer { login } }"`, true},
		{"a.go", `"{\"type\":\"object\",\"properties\":{}}"`, true},
		{"a.go", `"query " + "Open { viewer { login } }"`, true},
		{"a.go", `"hello {{.Name}}"`, true},
		{"a.go", "`first line\nsecond line`", true},
		{"a.go", `"Title\n\nBody\nFooter"`, true},
		{"a_test.go", `"#!/bin/sh\nexit 1"`, true},
		{"a_test.go", `exec.Command("bash","-c","true")`, true},
		{"a.go", `exec.CommandContext(ctx,"C:\\Windows\\System32\\cmd.exe")`, true},
		{"a.go", `hostcmd.Run(ctx,opts,"pwsh")`, true},
		{"a.go", `hostcmd.Converse(ctx,opts,talk,"sh")`, true},
		{"a.go", `exec.Command("git","-c","core.fsmonitor=false")`, false},
		{"a.go", `"unexpected response: %s"`, false},
		{"a.go", `"\n\n### Findings ("`, false},
		{"a_test.go", `"expect {{.Name}}"`, false},
	} {
		rejected := false
		err := checkSourceAssets(tc.path, "package p\nvar x = "+tc.expr, func(token.Position, string) { rejected = true })
		if err != nil || rejected != tc.reject {
			t.Errorf("%s: rejected=%t, want %t, error=%v", tc.expr, rejected, tc.reject, err)
		}
	}
}
