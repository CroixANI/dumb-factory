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
