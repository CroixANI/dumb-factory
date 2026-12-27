package panel

import (
	"math"
	"strconv"
)

func CompactCost(usd float64) string {
	if usd > 0 && usd < 0.01 {
		return "<$0.01"
	}
	switch cents := math.Round(usd*100) / 100; {
	case cents < 1000:
		return "$" + strconv.FormatFloat(cents, 'f', 2, 64)
	case math.Round(usd) < 10000:
		return "$" + strconv.FormatFloat(usd, 'f', 0, 64)
	default:
		return "$" + CompactCount(int64(math.Round(usd)))
	}
}

func CompactCount(n int64) string {
	if n < 1000 {
		return strconv.FormatInt(n, 10)
	}
	value, unit := float64(n)/1e3, "K"
	for _, next := range []string{"M", "B"} {
		if math.Round(value) < 1000 {
			break
		}
		value, unit = value/1e3, next
	}
	if math.Round(value) >= 1000 {
		return strconv.FormatFloat(value, 'f', 0, 64) + unit
	}
	return strconv.FormatFloat(value, 'g', 3, 64) + unit
}
