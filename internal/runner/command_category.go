package runner

import "strings"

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
	rest    string
	invalid bool
}

func (w *commandWords) segment() []string {
	var words []string
	for w.rest != "" {
		switch w.rest[0] {
		case ' ', '\t', '\r':
			w.rest = w.rest[1:]
		case '&', '|', ';', '\n':
			w.rest = w.rest[1:]
			return words
		case '#':
			_, w.rest, _ = strings.Cut(w.rest, "\n")
			return words
		default:
			words = append(words, w.word())
		}
	}
	return words
}

func (w *commandWords) word() string {
	var word strings.Builder
	var quote byte
	for i := 0; i < len(w.rest); i++ {
		c := w.rest[i]
		switch {
		case c == quote:
			quote = 0
		case c == '\\' && quote != '\'' && i+1 < len(w.rest) && strings.ContainsRune(" \\;&|\"'\n", rune(w.rest[i+1])):
			i++
			word.WriteByte(w.rest[i])
		case quote != 0:
			word.WriteByte(c)
		case c == '\'' || c == '"':
			quote = c
		case c == '&' && (i > 0 && strings.ContainsRune("><", rune(w.rest[i-1])) || i+1 < len(w.rest) && w.rest[i+1] == '>'):
			word.WriteByte(c)
		case strings.ContainsRune(" \t\r\n&|;", rune(c)):
			w.rest = w.rest[i:]
			return word.String()
		case c == '(' || c == ')' || c == '`':
			w.invalid = true
			w.rest = ""
			return ""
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
		switch program := commandProgram(words[0]); program {
		case "env":
			words = skipCommandFlags(args, "-i", "--ignore-environment")
		case "npx", "bunx":
			words = skipCommandFlags(args, "-y", "--yes", "--no-install")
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
	}
	if len(args) == 0 {
		return commandOther
	}
	switch program + " " + args[0] {
	case "go test", "cargo test", "dotnet test", "swift test", "playwright test":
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
	case "npm", "pnpm", "yarn", "bun":
		if args[0] == "run" || args[0] == "run-script" {
			args = args[1:]
		}
		if len(args) != 0 {
			script, _, _ := strings.Cut(args[0], ":")
			switch script {
			case "test":
				return commandTest
			case "lint", "check", "typecheck", "format":
				return commandCheck
			}
		}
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
