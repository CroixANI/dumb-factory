package dashboard

import (
	"strconv"
	"strings"
)

func exactCount(n int64) string {
	if n < 1000 {
		return ""
	}
	digits := strconv.FormatInt(n, 10)
	groups := []string{}
	for len(digits) > 3 {
		groups = append([]string{digits[len(digits)-3:]}, groups...)
		digits = digits[:len(digits)-3]
	}
	return strings.Join(append([]string{digits}, groups...), ",")
}
