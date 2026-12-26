package dashboard

import (
	"math"
	"strconv"
)

func compactCost(usd float64) string {
	if usd > 0 && usd < 0.01 {
		return "<$0.01"
	}
	return "$" + strconv.FormatFloat(usd, 'f', 2, 64)
}

func compactCount(n int64) string {
	value := float64(n)
	switch {
	case n < 1000:
		return strconv.FormatInt(n, 10)
	case math.Round(value/1e3) < 1000:
		return strconv.FormatFloat(value/1e3, 'f', compactDecimals(value/1e3), 64) + "K"
	case math.Round(value/1e6*100)/100 < 1000:
		return strconv.FormatFloat(value/1e6, 'f', 2, 64) + "M"
	default:
		return strconv.FormatFloat(value/1e9, 'f', 2, 64) + "B"
	}
}

func compactDecimals(thousands float64) int {
	if math.Round(thousands*10)/10 < 10 {
		return 1
	}
	return 0
}
