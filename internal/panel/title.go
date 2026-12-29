package panel

import "strings"

var IssueTitlePrefixes = []string{"[Task]: ", "[Feature]: ", "[Bug]: "}

func TaskTitle(title string) string {
	for _, prefix := range IssueTitlePrefixes {
		if rest, found := strings.CutPrefix(title, prefix); found && strings.TrimSpace(rest) != "" {
			return strings.TrimSpace(rest)
		}
	}
	return title
}
