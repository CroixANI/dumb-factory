package panel

import "testing"

func TestCompactCost(t *testing.T) {
	for usd, want := range map[float64]string{0: "$0.00", 0.0004: "<$0.01", 0.01: "$0.01", 4.87: "$4.87", 999.994: "$999.99", 999.995: "$1000", 1234.567: "$1235", 9999.5: "$10K", 306171.5: "$306K", 2410000: "$2.41M", 1e19: "$10000000000B"} {
		if got := CompactCost(usd); got != want {
			t.Errorf("CompactCost(%v) = %q, want %q", usd, got, want)
		}
	}
}

func TestCompactCountKeepsThreeSignificantDigits(t *testing.T) {
	for n, want := range map[int64]string{
		0: "0", 950: "950", 999: "999", 1000: "1K", 1500: "1.5K", 9949: "9.95K", 9999: "10K", 99960: "100K", 186400: "186K",
		978984: "979K", 999499: "999K", 999500: "1M", 2054329: "2.05M", 26500000: "26.5M", 270768051: "271M", 481769294: "482M",
		999499999: "999M", 999500000: "1B", 3120000000: "3.12B", 4200000000000: "4200B",
	} {
		if got := CompactCount(n); got != want {
			t.Errorf("CompactCount(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestUsedPercentNeverRoundsToAnotherState(t *testing.T) {
	for percent, want := range map[float64]string{0: "0%", 0.01: "<1%", 0.49: "<1%", 0.5: "1%", 71.6: "72%", 99.4: "99%", 99.6: "99%", 99.999: "99%", 100: "100%"} {
		if got := UsedPercent(percent); got != want {
			t.Errorf("UsedPercent(%v) = %q, want %q", percent, got, want)
		}
	}
}
