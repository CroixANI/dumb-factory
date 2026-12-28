package dashboard

import (
	"strconv"
	"strings"
)

func exactCost(usd float64) string {
	if usd > 0 && usd < 0.0001 {
		return "$" + strconv.FormatFloat(usd, 'f', -1, 64)
	}
	return "$" + strconv.FormatFloat(usd, 'f', 4, 64)
}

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
