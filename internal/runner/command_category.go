package runner

import (
	"slices"
	"strings"
)

const commandSeparators = "&|;\n()`"

func classifyCommand(command string, depth int) commandCategory {
	if depth > 4 {
		return commandOther
	}
	category := commandOther
	words := commandWords{rest: command}
	for words.rest != "" {
		segment := words.segment()
		if words.invalid {
			return category
		}
		category = min(category, classifyProgram(segment, depth))
		if category == commandTest {
			break
		}
	}
	return category
}

type commandWords struct {
	rest     string
	heredocs []heredoc
	invalid  bool
}

type heredoc struct {
	delimiter string
	stripTabs bool
}

func (w *commandWords) segment() []string {
	var words []string
	for w.rest = trimCommandSpace(w.rest); w.rest != ""; w.rest = trimCommandSpace(w.rest) {
		switch w.rest[0] {
		case '&', '|', ';', '(', ')', '`':
			w.rest = w.rest[1:]
			return words
		case '\n':
			w.rest = w.rest[1:]
			w.skipHeredocs()
			return words
		case '#':
			if i := strings.IndexByte(w.rest, '\n'); i >= 0 {
				w.rest = w.rest[i:]
			} else {
				w.rest = ""
			}
			return words
		default:
			if startsHeredoc(w.rest) {
				w.readHeredoc()
			} else {
				words = append(words, w.word(false))
			}
			if w.invalid {
				return words
			}
		}
	}
	return words
}

func trimCommandSpace(text string) string {
	for {
		text = strings.TrimLeft(text, " \t\r")
		length := lineContinuationLength(text)
		if length == 0 {
			return text
		}
		text = text[length:]
	}
}

func lineContinuationLength(text string) int {
	switch {
	case strings.HasPrefix(text, "\\\n"):
		return 2
	case strings.HasPrefix(text, "\\\r\n"):
		return 3
	default:
		return 0
	}
}

func startsHeredoc(text string) bool {
	return strings.HasPrefix(text, "<<") && !strings.HasPrefix(text, "<<<")
}

func (w *commandWords) readHeredoc() {
	w.rest = w.rest[2:]
	stripTabs := strings.HasPrefix(w.rest, "-")
	if stripTabs {
		w.rest = w.rest[1:]
	}
	w.rest = trimCommandSpace(w.rest)
	before := len(w.rest)
	delimiter := w.word(true)
	w.invalid = w.invalid || len(w.rest) == before
	w.heredocs = append(w.heredocs, heredoc{delimiter: delimiter, stripTabs: stripTabs})
}

func (w *commandWords) skipHeredocs() {
	for _, doc := range w.heredocs {
		for w.rest != "" {
			var line string
			line, w.rest, _ = strings.Cut(w.rest, "\n")
			if doc.stripTabs {
				line = strings.TrimLeft(line, "\t")
			}
			if line == doc.delimiter {
				break
			}
		}
	}
	w.heredocs = w.heredocs[:0]
}

func (w *commandWords) word(heredocDelimiter bool) string {
	var word strings.Builder
	var quote byte
	for i := 0; i < len(w.rest); i++ {
		c := w.rest[i]
		switch {
		case c == quote:
			quote = 0
		case c == '\\' && quote != '\'' && i+1 < len(w.rest):
			if length := lineContinuationLength(w.rest[i:]); length > 0 {
				i += length - 1
				continue
			}
			next := rune(w.rest[i+1])
			if strings.ContainsRune(" \\;&|\"'`", next) || quote == 0 && (heredocDelimiter || strings.ContainsRune("()<", next)) {
				i++
				c = w.rest[i]
			}
			word.WriteByte(c)
		case quote != 0:
			word.WriteByte(c)
		case c == '\'' || c == '"':
			quote = c
		case c == '&' && (i > 0 && strings.ContainsRune("><", rune(w.rest[i-1])) || i+1 < len(w.rest) && w.rest[i+1] == '>'):
			word.WriteByte(c)
		case c == '<' && strings.HasPrefix(w.rest[i:], "<<<"):
			word.WriteString("<<<")
			i += 2
		case strings.ContainsRune(" \t\r"+commandSeparators, rune(c)) || c == '<' && startsHeredoc(w.rest[i:]):
			w.rest = w.rest[i:]
			return word.String()
		default:
			word.WriteByte(c)
		}
	}
	w.invalid = quote != 0
	w.rest = ""
	return word.String()
}

func classifyProgram(words []string, depth int) commandCategory {
	for len(words) > 0 {
		args := words[1:]
		if environmentAssignment(words[0]) {
			words = args
			continue
		}
		switch words[0] {
		case "if", "then", "elif", "else", "do", "while", "until", "!", "{":
			words = args
			continue
		}
		switch program := commandProgram(words[0]); program {
		case "env":
			words = skipCommandFlags(args, "-i", "--ignore-environment")
		case "npx", "bunx":
			words = skipCommandFlags(args, "-y", "--yes", "--no-install")
		case "time":
			words = skipOptions(args, "-f", "--format", "-o", "--output")
		case "timeout":
			words = skipOptions(args, "-k", "--kill-after", "-s", "--signal")
			if len(words) != 0 {
				words = words[1:]
			}
		case "command":
			words = skipCommandFlags(args, "-p")
		case "exec":
			words = skipOptions(args, "-a")
		case "nice":
			words = skipOptions(args, "-n", "--adjustment")
		case "nohup":
			words = skipCommandFlags(args)
		case "bundle":
			if len(args) == 0 || args[0] != "exec" {
				return commandOther
			}
			words = args[1:]
		case "npm", "pnpm", "yarn", "bun":
			args = skipPackageManagerOptions(program, args)
			switch {
			case len(args) == 0:
				return commandOther
			case args[0] == "exec", args[0] == "dlx", program == "bun" && args[0] == "x":
				words = skipCommandFlags(args[1:], "-y", "--yes")
			default:
				if args[0] == "run" || args[0] == "run-script" {
					args = skipPackageManagerOptions(program, args[1:])
				}
				if category := packageScriptCategory(args); category != commandOther || program == "npm" {
					return category
				}
				words = args
			}
		case "uv", "poetry":
			if len(args) == 0 || args[0] != "run" {
				return commandOther
			}
			words = skipCommandFlags(args[1:])
		case "bash", "sh", "zsh", "dash", "ksh":
			if len(args) >= 2 && (args[0] == "-c" || args[0] == "-lc" || args[0] == "-cl") {
				return classifyCommand(args[1], depth+1)
			}
			return commandOther
		default:
			return programCategory(program, args)
		}
	}
	return commandOther
}

func skipPackageManagerOptions(program string, args []string) []string {
	var valueFlags, switches []string
	switch program {
	case "npm":
		valueFlags = []string{"-C", "--prefix", "-w", "--workspace", "--loglevel", "--script-shell", "--userconfig"}
		switches = []string{"-s", "--silent", "-q", "--quiet", "--verbose", "-y", "--yes", "--no-yes", "--if-present", "--ignore-scripts", "--workspaces", "--ws", "--include-workspace-root", "--iwr"}
	case "pnpm":
		valueFlags = []string{"-C", "--dir", "-F", "--filter", "--filter-prod", "--reporter"}
		switches = []string{"-w", "--workspace-root", "-r", "--recursive", "-s", "--silent", "--if-present", "--parallel", "--sequential", "--stream"}
	case "yarn":
		valueFlags = []string{"--cwd", "--mutex", "--registry"}
		switches = []string{"-s", "--silent", "--verbose", "--no-progress", "--non-interactive", "-T", "--top-level"}
	case "bun":
		valueFlags = []string{"--cwd", "-F", "--filter", "-c", "--config", "--env-file", "--shell", "--elide-lines"}
		switches = []string{"-b", "--bun", "--silent", "--if-present", "--workspaces", "--parallel", "--sequential", "--watch", "--hot"}
	}
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		flag, _, inline := strings.Cut(args[0], "=")
		args = args[1:]
		switch {
		case slices.Contains(valueFlags, flag):
			if !inline {
				if len(args) == 0 || strings.HasPrefix(args[0], "-") {
					return nil
				}
				args = args[1:]
			}
		case slices.Contains(switches, flag) && !inline:
		default:
			return nil
		}
	}
	return args
}

func skipOptions(words []string, valueFlags ...string) []string {
	for len(words) > 0 && strings.HasPrefix(words[0], "-") {
		flag := words[0]
		words = words[1:]
		if flag == "--" {
			break
		}
		if len(words) > 0 && slices.Contains(valueFlags, flag) {
			words = words[1:]
		}
	}
	return words
}

func commandProgram(word string) string {
	name := word[strings.LastIndexAny(word, "/\\")+1:]
	for _, extension := range []string{".exe", ".cmd", ".bat"} {
		name = strings.TrimSuffix(name, extension)
	}
	return name
}

func environmentAssignment(word string) bool {
	name, _, ok := strings.Cut(word, "=")
	if !ok || name == "" {
		return false
	}
	for i, r := range name {
		letter := r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
		digit := i > 0 && r >= '0' && r <= '9'
		if !letter && !digit {
			return false
		}
	}
	return true
}

func skipCommandFlags(words []string, flags ...string) []string {
	for len(words) > 0 {
		if words[0] == "--" {
			return words[1:]
		}
		known := false
		for _, flag := range flags {
			known = known || words[0] == flag
		}
		if !known {
			break
		}
		words = words[1:]
	}
	return words
}

func programCategory(program string, args []string) commandCategory {
	switch program {
	case "pytest", "py.test", "tox", "nosetests", "jest", "vitest", "mocha", "ava", "ctest", "rspec", "phpunit":
		return commandTest
	case "golangci-lint", "staticcheck", "goimports", "gofmt", "eslint", "stylelint", "tsc", "prettier", "mypy", "pyright", "pylint", "flake8", "black", "shellcheck", "shfmt", "rubocop", "clippy", "rustfmt", "checkstyle", "ktlint", "swiftlint", "phpstan":
		return commandCheck
	case "go":
		if len(args) >= 2 && args[0] == "-C" {
			args = args[2:]
		} else if len(args) > 0 && strings.HasPrefix(args[0], "-C=") {
			args = args[1:]
		}
	}
	if len(args) == 0 {
		return commandOther
	}
	switch program + " " + args[0] {
	case "go test", "cargo test", "dotnet test", "swift test", "playwright test", "node --test":
		return commandTest
	case "go vet", "go fmt", "cargo check", "cargo clippy", "cargo fmt", "dotnet format", "ruff check", "ruff format", "biome check", "biome lint", "biome format":
		return commandCheck
	}
	switch program {
	case "python", "python3":
		if len(args) >= 2 && args[0] == "-m" {
			if args[1] == "unittest" {
				return commandTest
			}
			if args[1] != "python" && args[1] != "python3" {
				return programCategory(args[1], args[2:])
			}
		}
	case "make":
		return taskTargetCategory(args, "-C", "--directory", "-f", "--file", "--makefile")
	case "just":
		return taskTargetCategory(args, "-f", "--justfile", "-d", "--working-directory")
	case "task":
		return taskTargetCategory(args, "-d", "--dir", "-t", "--taskfile")
	case "mvn", "mvnw", "gradle", "gradlew":
		category := commandOther
		for _, arg := range args {
			switch arg {
			case "test":
				return commandTest
			case "verify", "check", "lint", "checkstyle:check":
				category = commandCheck
			}
		}
		return category
	}
	return commandOther
}

func packageScriptCategory(args []string) commandCategory {
	if len(args) == 0 {
		return commandOther
	}
	script, _, _ := strings.Cut(args[0], ":")
	switch script {
	case "test":
		return commandTest
	case "lint", "check", "typecheck", "format":
		return commandCheck
	}
	return commandOther
}

func taskTargetCategory(args []string, valueFlags ...string) commandCategory {
	category := commandOther
	for len(args) > 0 {
		args = skipOptions(args, valueFlags...)
		if len(args) == 0 {
			break
		}
		target := args[0]
		args = args[1:]
		if strings.Contains(target, "=") {
			continue
		}
		if strings.HasPrefix(target, "test") {
			return commandTest
		}
		switch target {
		case "lint", "check", "fmt", "vet":
			category = commandCheck
		}
	}
	return category
}
