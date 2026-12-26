package main

import (
	"go/build/constraint"
	"go/parser"
	"go/token"
	"html"
	"io/fs"
	"os"
	pathpkg "path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSourceComments(t *testing.T) {
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(path))
		switch ext {
		case ".go", ".html", ".htm", ".css", ".js", ".mjs", ".cjs":
		default:
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if ext == ".go" {
			lines, err := goCommentLines(path, data)
			if err != nil {
				return err
			}
			for _, line := range lines {
				t.Errorf("%s:%d: remove Go comment", path, line)
			}
		} else if at := webComment(string(data), path); at >= 0 {
			t.Errorf("%s:%d: remove web comment", path, 1+strings.Count(string(data[:at]), "\n"))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func goCommentLines(path string, data []byte) ([]int, error) {
	set := token.NewFileSet()
	file, err := parser.ParseFile(set, path, data, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var lines []int
	for _, group := range file.Comments {
		for _, c := range group.List {
			pos := set.PositionFor(c.Pos(), false)
			if pos.Column == 1 && c.Pos() < file.Package && constraint.IsGoBuild(c.Text) {
				if _, err := constraint.Parse(c.Text); err == nil {
					continue
				}
			}
			if strings.HasPrefix(c.Text, "//go:embed ") && strings.TrimSpace(c.Text[len("//go:embed "):]) != "" && c.Pos() > file.Package && strings.TrimSpace(string(data[pos.Offset-pos.Column+1:pos.Offset])) == "" {
				continue
			}
			lines = append(lines, pos.Line)
		}
	}
	return lines, nil
}

var webTags = regexp.MustCompile(`(?i)<!--|<([a-z][a-z0-9:-]*)(?:[^>"']|"[^"]*"|'[^']*')*>`)
var webAttributes = regexp.MustCompile(`(?i)\s+([^\s=/>]+)\s*=\s*("[^"]*"|'[^']*'|[^\s>]+)`)
var templateComment = regexp.MustCompile(`^\{\{-?\s*/\*`)

var characterReference = regexp.MustCompile(`&(?:#[xX][0-9a-fA-F]+|#[0-9]+|[a-zA-Z][a-zA-Z0-9]*);?`)

func inlineComment(raw string, css bool) int {
	refs := characterReference.FindAllStringIndex(raw, -1)
	if len(refs) == 0 {
		return scriptComment(raw, css)
	}
	var decoded strings.Builder
	var offsets []int
	cursor := 0
	for _, ref := range refs {
		start, end := ref[0], ref[1]
		entity := raw[start:end]
		value := html.UnescapeString(entity)
		if entity[1] != '#' {
			if !strings.HasSuffix(entity, ";") && end < len(raw) && raw[end] == '=' {
				continue
			}
			last := len(entity) - 1
			if value == html.UnescapeString(entity[:last])+entity[last:] {
				continue
			}
		}
		if value == raw[start:end] {
			continue
		}
		decoded.WriteString(raw[cursor:start])
		for i := cursor; i < start; i++ {
			offsets = append(offsets, i)
		}
		decoded.WriteString(value)
		for i := 0; i < len(value); i++ {
			offsets = append(offsets, start)
		}
		cursor = end
	}
	decoded.WriteString(raw[cursor:])
	at := scriptComment(decoded.String(), css)
	if at < 0 {
		return -1
	}
	if at < len(offsets) {
		return offsets[at]
	}
	return cursor + at - len(offsets)
}

func attributeComment(tag string) int {
	for _, match := range webAttributes.FindAllStringSubmatchIndex(tag, -1) {
		name := strings.ToLower(tag[match[2]:match[3]])
		if name != "style" && !strings.HasPrefix(name, "on") {
			continue
		}
		start, stop := match[4], match[5]
		if tag[start] == '"' || tag[start] == '\'' {
			start++
			stop--
		}
		if at := inlineComment(tag[start:stop], name == "style"); at >= 0 {
			return start + at
		}
	}
	return -1
}

func templateActionEnd(src string) int {
	for i := 2; i < len(src); {
		if strings.HasPrefix(src[i:], "}}") {
			return i + 2
		}
		switch src[i] {
		case '"', '\'', '`':
			literal, err := strconv.QuotedPrefix(src[i:])
			if err != nil {
				return -1
			}
			i += len(literal)
		case '{', '/':
			return -1
		default:
			i++
		}
	}
	return -1
}

var templateControl = regexp.MustCompile(`^\{\{-?\s*(?:(?:if|else|end|range|with|define|block|break|continue)\b|\$[\w,\s$]+:?=)`)

func dashboardComment(src string) int {
	var masked strings.Builder
	var offsets []int
	templateAt := -1
	cursor := 0
	for offset := 0; offset < len(src); {
		next := strings.Index(src[offset:], "{{")
		if next < 0 {
			break
		}
		start := offset + next
		if templateComment.MatchString(src[start:]) {
			templateAt = start
			src = src[:start]
			break
		}
		size := templateActionEnd(src[start:])
		if size < 0 {
			offset = start + 2
			continue
		}
		masked.WriteString(src[cursor:start])
		for i := cursor; i < start; i++ {
			offsets = append(offsets, i)
		}
		offset = start + size
		if !templateControl.MatchString(src[start:offset]) {
			masked.WriteByte('x')
			offsets = append(offsets, start)
		}
		cursor = offset
	}
	masked.WriteString(src[cursor:])
	at := htmlComment(masked.String())
	if at < 0 {
		return templateAt
	}
	if at < len(offsets) {
		return offsets[at]
	}
	return cursor + at - len(offsets)
}

const dashboardTemplate = "internal/dashboard/template.html"

func isDashboardTemplate(path string) bool {
	return pathpkg.Dir(filepath.ToSlash(path)) == pathpkg.Dir(dashboardTemplate)
}

func webComment(src, path string) int {
	ext := strings.ToLower(filepath.Ext(path))
	if ext != ".html" && ext != ".htm" {
		return scriptComment(src, ext == ".css")
	}
	if isDashboardTemplate(path) {
		return dashboardComment(src)
	}
	return htmlComment(src)
}

func htmlComment(src string) int {
	for offset := 0; offset < len(src); {
		match := webTags.FindStringSubmatchIndex(src[offset:])
		if match == nil {
			return -1
		}
		if match[2] < 0 {
			return offset + match[0]
		}
		tag := strings.ToLower(src[offset+match[2] : offset+match[3]])
		if at := attributeComment(src[offset+match[0] : offset+match[1]]); at >= 0 {
			return offset + match[0] + at
		}
		offset += match[1]
		if tag != "script" && tag != "style" {
			continue
		}
		end := regexp.MustCompile(`(?i)</` + tag + `\s*>`).FindStringIndex(src[offset:])
		body := src[offset:]
		if end != nil {
			body = body[:end[0]]
		}
		at := scriptComment(body, tag == "style")
		if at >= 0 {
			return offset + at
		}
		if end == nil {
			return -1
		}
		offset += end[1]
	}
	return -1
}

func regexpEnd(src string, start int) int {
	inClass := false
	for i := start + 1; i < len(src); i++ {
		switch src[i] {
		case '\n', '\r':
			return -1
		case '\\':
			i++
		case '[':
			inClass = true
		case ']':
			inClass = false
		case '/':
			if !inClass {
				return i
			}
		}
	}
	return -1
}

const jsWhitespace = " \t\r\n\v\f\u00a0\ufeff\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000"

var decimalWithDot = regexp.MustCompile(`(?:^|[^\pL\pN\pM\p{Pc}\x{200C}\x{200D}$\.])\d(?:_?\d)*\.$`)

var exponentWithDot = regexp.MustCompile(`(?:^|[^\pL\pN\pM\p{Pc}\x{200C}\x{200D}$])(?:[0-9][0-9_]*\.?[0-9_]*|\.[0-9][0-9_]*)[eE][+-][0-9][0-9_]*\.$`)

func jsKeyword(prefix, separators string) string {
	start := strings.LastIndexAny(prefix, jsWhitespace+separators)
	if start < 0 {
		return prefix
	}
	_, width := utf8.DecodeRuneInString(prefix[start:])
	start += width
	before := strings.TrimRight(prefix[:start], jsWhitespace)
	if strings.HasSuffix(before, "...") {
		return prefix[start:]
	}
	if strings.HasSuffix(before, ".") && (!decimalWithDot.MatchString(before) || exponentWithDot.MatchString(before)) {
		return ""
	}
	return prefix[start:]
}

func canStartRegexp(prefix string) bool {
	prefix = strings.TrimRight(prefix, jsWhitespace)
	if prefix == "" {
		return true
	}
	if strings.HasSuffix(prefix, "++") || strings.HasSuffix(prefix, "--") {
		return false
	}
	if strings.ContainsAny(prefix[len(prefix)-1:], "([{,:;=!?&|+*%~^<>/-") {
		return true
	}
	switch jsKeyword(prefix, "([{,:;=!?&|+*%~^<>/-") {
	case "return", "throw", "case", "delete", "typeof", "void", "yield", "await", "in", "of", "instanceof":
		return true
	}
	return false
}

func controlHeader(prefix string) bool {
	prefix = strings.TrimRight(prefix, jsWhitespace)
	switch jsKeyword(prefix, ";{}():") {
	case "if", "while", "for", "with", "switch", "catch":
		return true
	}
	return false
}

func scriptComment(src string, css bool) int {
	var headers []bool
	afterHeader := false
	var quote byte
	var interpolation []int
	for i := 0; i < len(src); i++ {
		ch := src[i]
		if quote != 0 {
			switch {
			case ch == '\\':
				i++
			case ch == quote:
				quote = 0
			case quote == '`' && strings.HasPrefix(src[i:], "${"):
				interpolation = append(interpolation, 1)
				quote = 0
				i++
			}
			continue
		}
		r, size := utf8.DecodeRuneInString(src[i:])
		if strings.ContainsRune(jsWhitespace, r) {
			i += size - 1
			continue
		}
		followsHeader := afterHeader
		afterHeader = false
		switch {
		case css && ch == '\\':
			i++
		case !css && ch == '(':
			headers = append(headers, controlHeader(src[:i]))
		case !css && ch == ')' && len(headers) > 0:
			last := len(headers) - 1
			afterHeader = headers[last]
			headers = headers[:last]
		case ch == '\'' || ch == '"' || (!css && ch == '`'):
			quote = ch
		case strings.HasPrefix(src[i:], "/*") || (!css && strings.HasPrefix(src[i:], "//")):
			return i
		case !css && ch == '/' && (followsHeader || canStartRegexp(src[:i])):
			if end := regexpEnd(src, i); end >= 0 {
				i = end
			}
		case len(interpolation) > 0:
			n := len(interpolation) - 1
			if ch == '{' {
				interpolation[n]++
			}
			if ch == '}' {
				interpolation[n]--
				if interpolation[n] == 0 {
					interpolation = interpolation[:n]
					quote = '`'
				}
			}
		}
	}
	return -1
}

func TestSourceCommentsDetection(t *testing.T) {
	lines, err := goCommentLines("sample.go", []byte(`//go:build windows

// Package sample
package sample
//go:embed file.txt
var text string
var url = "https://example.org" // TODO
/* block */
//go:generate tool
`))
	if err != nil || len(lines) != 4 || lines[0] != 3 || lines[1] != 7 || lines[2] != 8 || lines[3] != 9 {
		t.Fatalf("lines %v, error %v", lines, err)
	}
	for _, tc := range []struct {
		path, src string
		banned    bool
	}{
		{".html", "<!-- note -->", true},
		{".html", `<p style="color:red/* note */">`, true},
		{".html", `<p onclick="go() // note">`, true},
		{dashboardTemplate, "{{/* note */}}", true},
		{"internal/dashboard/now.html", "{{/* note */}}", true},
		{"internal/dashboard/history.html", "{{/* note */}}", true},
		{"internal/dashboard/usage.html", "{{/* note */}}", true},
		{".html", "<STYLE>p{} /* note */</STYLE>", true},
		{".html", "<script defer>fetch('https://host'); // note</script>", true},
		{".html", "<a href='https://host'>A // B</a>", false},
		{".css", `p{content:"/*"}`, false},
		{".css", "a{} /* note */", true},
		{".js", "const x = `// ${1 /* note */}`", true},
		{".js", `const url = "https://host";`, false},
	} {
		if (webComment(tc.src, tc.path) >= 0) != tc.banned {
			t.Errorf("unexpected result for %q", tc.src)
		}
	}
}

func TestSourceCommentsPositions(t *testing.T) {
	for _, tc := range []struct{ path, src string }{
		{".html", `<button onclick="const ratio = table.&nbsp; if(x) / y; /* note */">`},
		{".js", "table.\f if(x) / y; /* note */"},
		{".js", "table?.\u00a0 while(x) / y; /* note */"},
		{".js", "if\u00a0(x)\u00a0/[/*]/.test(s)"},
		{dashboardTemplate, `<script>const text = {{"{{/* example */}}"}};</script>`},
		{dashboardTemplate, `<style>p{content:{{"{{/* example */}}"}}}</style>`},
		{".html", `<p style='--x: \&quot;; /* note */'>`},
		{".css", `p{--x: \"; /* note */}`},
		{".html", `<button onclick='go("A&quot=B"); /* note */'>`},
		{".html", `<button onclick='go("A&quotX"); /* note */'>`},
		{".js", `const ratio = table. if(x) / y; /* note */`},
		{".js", `const ratio = table?. while(x) / y; /* note */`},
		{".js", `if (ready) /"/.test(value); // note`},
		{".js", `if (ready) /[/*]/.test(value);`},
		{".js", `while (ok(a)) /[/*]/.test(value);`},
		{".js", `const ratio = f(a) / b; // note`},
		{".html", `<button onclick="go(&quot;https://host&quot;)">`},
		{".html", `<button onclick="const s = &quot;don't&quot;; /* note */ go()">`},
		{".html", `<p style="content:&#34;/* literal */&#34; /* note */">`},
		{".js", `const prefix = /https?:\/\//;`},
		{".js", `const quote = /"/; // note`},
		{".js", `function f(){ return /[/"]/; } /* note */`},
		{".js", `const ratio = a / b; // note`},
		{".js", "const x = `// ${1 /* note */}`"},
		{".js", "const x = `// literal`"},
		{".html", `<script src="main.js" onload="go(); // note"></script>`},
		{".html", `<div title="example style='/* text */'"></div>`},
		{".html", `<div title="a > b" style="color:red /* note */"></div>`},
		{".html", `<script>const q=/"/; // note
</script>`},
	} {
		want := strings.Index(tc.src, "// note")
		if want < 0 {
			want = strings.Index(tc.src, "/* note")
		}
		if got := webComment(tc.src, tc.path); got != want {
			t.Errorf("%q: got offset %d, want %d", tc.src, got, want)
		}
	}
}

func TestSourceCommentsEncodedPositions(t *testing.T) {
	for _, src := range []string{
		`<script>const text = "{{/* note */}}ok";</script>`,
		`{{if .Live}}{{else}}{{with .Status}}{{range .Items}}{{/* note */}}{{end}}{{end}}{{end}}`,
		`<style>p{content:"{{- /* note */ -}}"}</style>`,
		`<p onclick="go(&quot;ok&quot;); &#47;&#47; note">`,
	} {
		want := strings.Index(src, "{{/*")
		if want < 0 {
			want = strings.Index(src, "{{-")
		}
		if want < 0 {
			want = strings.Index(src, "&#47;")
		}
		if got := webComment(src, dashboardTemplate); got != want {
			t.Errorf("%q: got %d want %d", src, got, want)
		}
	}
}

func TestSourceCommentsBoundaries(t *testing.T) {
	for _, tc := range []struct{ path, src, marker string }{
		{".js", "const flags = [... typeof /[/*]/];", ""},
		{".js", "const ratio = cafe\u03011. if(x) / y; /* note */", "/* note"},
		{".js", "const ratio = 1e+3. if(x) / y; /* note */", "/* note"},
		{".js", "const ratio = 1.5E-3. return / y; // note", "// note"},
		{dashboardTemplate, `<script>const ratio = table.{{if .Live}}list{{end}}of / y; /* note */</script>`, "/* note"},
		{dashboardTemplate, `<script>const ratio = table.{{if .Live}}list{{end}}if(x) / y; // note</script>`, "// note"},
		{dashboardTemplate, `<script>const ratio = {{.Count}} / total; /* note */</script>`, "/* note"},
		{dashboardTemplate, `<button class={{.Class}} onclick="go(); /* note */">`, "/* note"},
		{".html", `<script>const begin = "{{"; /* note */ const end = "}}";</script>`, "/* note"},
		{".js", "const ratio = table1. return / y; /* note */", "/* note"},
		{dashboardTemplate, `<script>{{if .Live}}/[/*]/.test(s);{{end}}</script>`, ""},
		{".js", "function f(s) { const n = 1.\nreturn /[/*]/.test(s) }", ""},
		{dashboardTemplate, `{{define "cell"}}{{/* note */}}{{end}}{{define "cell"}}<td></td>{{end}}`, "{{/*"},
		{".js", "const ratio = table. return\u00a0/ y; /* note */", "/* note"},
		{".js", "if (outer)\u00a0if (ok) /[/*]/.test(s);", ""},
		{dashboardTemplate, "<script>const text = {{`{{/* example */}} ${1 /* note */}`}};</script>", ""},
		{dashboardTemplate, "<script>const text = {{`}} ${1 /* literal */}`}}; // note</script>", "// note"},
		{".js", "function f(){\u2028return /[/*]/.test(s)}", ""},
	} {
		want := -1
		if tc.marker != "" {
			want = strings.Index(tc.src, tc.marker)
		}
		if got := webComment(tc.src, tc.path); got != want {
			t.Errorf("%q: got %d want %d", tc.src, got, want)
		}
	}
}
