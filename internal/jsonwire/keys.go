package jsonwire

import (
	"encoding/json"
	"strings"
	"unicode"
)

func UniqueKeys(d *json.Decoder, caseInsensitive bool) bool {
	t, err := d.Token()
	if err != nil {
		return false
	}
	if t != json.Delim('{') && t != json.Delim('[') {
		return true
	}
	var seen map[string]bool
	if t == json.Delim('{') {
		seen = make(map[string]bool)
	}
	for d.More() {
		if seen != nil {
			key, err := d.Token()
			if err != nil {
				return false
			}
			name, ok := key.(string)
			if !ok {
				return false
			}
			if caseInsensitive {
				name = strings.Map(foldRune, name)
			}
			if seen[name] {
				return false
			}
			seen[name] = true
		}
		if !UniqueKeys(d, caseInsensitive) {
			return false
		}
	}
	_, err = d.Token()
	return err == nil
}

func foldRune(r rune) rune {
	for {
		next := unicode.SimpleFold(r)
		if next <= r {
			return next
		}
		r = next
	}
}
