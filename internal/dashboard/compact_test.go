package dashboard

import "testing"

func TestCompactCost(t *testing.T) {
	for usd, want := range map[float64]string{0: "$0.00", 0.0004: "<$0.01", 0.01: "$0.01", 4.87: "$4.87", 999.994: "$999.99", 999.995: "$1000", 1234.567: "$1235", 9999.5: "$10K", 306171.5: "$306K", 2410000: "$2.41M"} {
		if got := compactCost(usd); got != want {
			t.Errorf("compactCost(%v) = %q, want %q", usd, got, want)
		}
	}
}

func TestCompactCount(t *testing.T) {
	for n, want := range map[int64]string{
		0: "0", 999: "999", 1000: "1.0K", 9949: "9.9K", 9999: "10K", 186400: "186K", 999499: "999K", 999500: "1.00M",
		2410000: "2.41M", 999994999: "999.99M", 999995000: "1.00B", 3120000000: "3.12B",
	} {
		if got := compactCount(n); got != want {
			t.Errorf("compactCount(%d) = %q, want %q", n, got, want)
		}
	}
}
