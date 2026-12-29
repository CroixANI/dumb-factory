package openspec

import (
	"bytes"
	"strings"
	"unicode/utf8"
)

type Span struct {
	Start int
	End   int
}

type LineEnding string

const (
	LineEndingLF   LineEnding = "\n"
	LineEndingCRLF LineEnding = "\r\n"
)

type lineKind int

const (
	lineText lineKind = iota
	lineBlank
	lineFenced
	lineHeading
)

type line struct {
	number  int
	span    Span
	text    string
	kind    lineKind
	level   int
	heading string
}

type scan struct {
	lines        []line
	lineEnding   LineEnding
	finalNewline bool
}

var byteOrderMark = []byte{0xEF, 0xBB, 0xBF}

func scanMarkdown(path string, source []byte) (scan, error) {
	if err := checkEncoding(path, source); err != nil {
		return scan{}, err
	}
	lines, ending, err := splitLines(path, source)
	if err != nil {
		return scan{}, err
	}
	if err := classifyLines(path, lines); err != nil {
		return scan{}, err
	}
	return scan{lines: lines, lineEnding: ending, finalNewline: bytes.HasSuffix(source, []byte("\n"))}, nil
}

func checkEncoding(path string, source []byte) error {
	if bytes.HasPrefix(source, byteOrderMark) {
		return unsupported(CodeEncoding, path, 1, "byte order mark")
	}
	if i := bytes.IndexByte(source, 0); i >= 0 {
		return unsupported(CodeEncoding, path, lineAt(source, i), "NUL byte")
	}
	if !utf8.Valid(source) {
		for i := 0; i < len(source); {
			r, size := utf8.DecodeRune(source[i:])
			if r == utf8.RuneError && size <= 1 {
				return unsupported(CodeEncoding, path, lineAt(source, i), "invalid UTF-8")
			}
			i += size
		}
	}
	return nil
}

func lineAt(source []byte, offset int) int {
	return bytes.Count(source[:offset], []byte("\n")) + 1
}

func splitLines(path string, source []byte) ([]line, LineEnding, error) {
	var lines []line
	var ending LineEnding
	for start, number := 0, 1; start < len(source); number++ {
		end := len(source)
		next := len(source)
		terminator := LineEnding("")
		if i := bytes.IndexByte(source[start:], '\n'); i >= 0 {
			end = start + i
			next = end + 1
			terminator = LineEndingLF
			if end > start && source[end-1] == '\r' {
				end--
				terminator = LineEndingCRLF
			}
		}
		if bytes.IndexByte(source[start:end], '\r') >= 0 {
			return nil, "", unsupported(CodeLineEnding, path, number, "bare carriage return")
		}
		if terminator != "" {
			if ending == "" {
				ending = terminator
			} else if ending != terminator {
				return nil, "", unsupported(CodeLineEnding, path, number, "mixed line endings")
			}
		}
		lines = append(lines, line{number: number, span: Span{Start: start, End: next}, text: string(source[start:end])})
		start = next
	}
	if ending == "" {
		ending = LineEndingLF
	}
	return lines, ending, nil
}

type fence struct {
	marker byte
	length int
	line   int
}

func classifyLines(path string, lines []line) error {
	var open *fence
	for i := range lines {
		current := &lines[i]
		if open != nil {
			current.kind = lineFenced
			if closesFence(current.text, *open) {
				open = nil
			}
			continue
		}
		if opened, ok := opensFence(current.text); ok {
			opened.line = current.number
			open = &opened
			current.kind = lineFenced
			continue
		}
		if strings.TrimLeft(current.text, " \t") == "" {
			current.kind = lineBlank
			continue
		}
		level, title, recognized, strict := atxHeading(current.text)
		if recognized {
			if !strict {
				return unsupported(CodeHeadingSyntax, path, current.number, current.text)
			}
			current.kind = lineHeading
			current.level = level
			current.heading = title
			continue
		}
		if i > 0 && lines[i-1].kind == lineText && setextUnderline(current.text) {
			return unsupported(CodeHeadingSyntax, path, current.number, "setext heading")
		}
		current.kind = lineText
	}
	if open != nil {
		return unsupported(CodeUnclosedFence, path, open.line, "")
	}
	return nil
}

func indentation(text string) (int, string) {
	trimmed := strings.TrimLeft(text, " ")
	return len(text) - len(trimmed), trimmed
}

func opensFence(text string) (fence, bool) {
	indent, rest := indentation(text)
	if indent > 3 || rest == "" || (rest[0] != '`' && rest[0] != '~') {
		return fence{}, false
	}
	marker := rest[0]
	length := len(rest) - len(strings.TrimLeft(rest, string(marker)))
	if length < 3 {
		return fence{}, false
	}
	if marker == '`' && strings.Contains(rest[length:], "`") {
		return fence{}, false
	}
	return fence{marker: marker, length: length}, true
}

func closesFence(text string, open fence) bool {
	indent, rest := indentation(text)
	if indent > 3 {
		return false
	}
	trimmed := strings.TrimLeft(rest, string(open.marker))
	if len(rest)-len(trimmed) < open.length {
		return false
	}
	return strings.Trim(trimmed, " \t") == ""
}

func atxHeading(text string) (level int, title string, recognized, strict bool) {
	indent, rest := indentation(text)
	if indent > 3 {
		return 0, "", false, false
	}
	level = len(rest) - len(strings.TrimLeft(rest, "#"))
	if level < 1 || level > 6 {
		return 0, "", false, false
	}
	after := rest[level:]
	if after != "" && after[0] != ' ' && after[0] != '\t' {
		return 0, "", false, false
	}
	title = strings.Trim(after, " \t")
	strict = indent == 0 && after != "" && after[0] == ' ' && title != "" && !hasClosingSequence(title)
	return level, title, true, strict
}

func hasClosingSequence(title string) bool {
	withoutHashes := strings.TrimRight(title, "#")
	if withoutHashes == title {
		return false
	}
	return withoutHashes == "" || strings.HasSuffix(withoutHashes, " ") || strings.HasSuffix(withoutHashes, "\t")
}

func setextUnderline(text string) bool {
	indent, rest := indentation(text)
	if indent > 3 || rest == "" || (rest[0] != '=' && rest[0] != '-') {
		return false
	}
	return strings.Trim(strings.TrimLeft(rest, string(rest[0])), " \t") == ""
}

func unsupported(code Code, path string, line int, detail string) Diagnostic {
	return Diagnostic{Class: ClassUnsupported, Code: code, Path: path, Line: line, Detail: detail}
}
