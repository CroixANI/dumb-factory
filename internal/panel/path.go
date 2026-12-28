package panel

import "strings"

const windowsSeparators = `\/`

func ShortenHome(path, home string) string {
	separators, windows := "/", windowsRooted(home)
	if windows {
		separators = windowsSeparators
	}
	home = strings.TrimRight(home, separators)
	if home == "" || !windows && home[0] != '/' || len(path) < len(home) {
		return path
	}
	parent, rest := path[:len(home)], path[len(home):]
	same := parent == home
	if windows {
		same = strings.EqualFold(strings.ReplaceAll(parent, "/", `\`), strings.ReplaceAll(home, "/", `\`))
	}
	if !same || rest != "" && !strings.ContainsRune(separators, rune(rest[0])) {
		return path
	}
	return "~" + rest
}

func windowsRooted(path string) bool {
	if strings.HasPrefix(path, `\\`) {
		return true
	}
	return len(path) > 3 && path[1] == ':' && strings.ContainsRune(windowsSeparators, rune(path[2]))
}
