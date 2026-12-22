package jsonwire

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestUniqueKeysUnicodeFold(t *testing.T) {
	const input = `[{"ſerver":"first","server":"second"}]`
	for _, insensitive := range []bool{false, true} {
		if UniqueKeys(json.NewDecoder(strings.NewReader(input)), insensitive) == insensitive {
			t.Errorf("unexpected duplicate check for caseInsensitive=%t", insensitive)
		}
	}
}

func TestUniqueKeysOutsideToolArguments(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want bool
	}{
		{`{"params":{"arguments":{"file":1,"file":2}}}`, true},
		{`{"params":{"arguments":{},"arguments":{}}}`, false},
		{`{"params":{},"params":{"arguments":{}}}`, false},
		{`{"params":{"meta":{"name":1,"name":2}}}`, false},
	} {
		if got := UniqueKeys(json.NewDecoder(strings.NewReader(tc.raw)), false, "params", "arguments"); got != tc.want {
			t.Errorf("UniqueKeys(%s) = %t, want %t", tc.raw, got, tc.want)
		}
	}
}
