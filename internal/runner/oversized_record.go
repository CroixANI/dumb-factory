package runner

import (
	"encoding/json"
	"strings"
)

// oversizedRecord inspects the outer fields of a discarded JSON object. Keep
// only a short prefix of each field, even when a value spans many writes.
// An unrecognizable or repeated discriminator cannot establish progress.
type oversizedRecord struct {
	field     [256]byte
	size      int
	colon     int // index after the first top-level colon, or zero
	long      bool
	depth     int
	quoted    bool
	escaped   bool
	started   bool
	closed    bool
	invalid   bool
	plainText bool
	kind      string
}

func (r *oversizedRecord) write(chunk []byte, key string) {
	if key == "" {
		return // Codex reads its verdict from a separate file.
	}
	for _, c := range chunk {
		if r.invalid || r.plainText {
			return
		}
		if !r.quoted {
			switch c {
			case ' ', '\r', '\t':
				continue
			}
			if !r.started {
				r.started = true
				if c != '{' {
					// Claude can interleave plain diagnostic lines. Treat
					// ambiguous prefixes (including non-ASCII space) as unknown.
					r.plainText = c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
					r.invalid = !r.plainText
					return
				}
				r.depth = 1
				continue
			}
			if r.closed {
				r.invalid = true
				return
			}
			if r.depth == 1 && c == ':' && r.colon == 0 {
				r.colon = r.size + 1
			}
			if r.depth == 1 && (c == ',' || c == '}') {
				r.finishField(key)
				r.closed = c == '}'
				continue
			}
		}

		if r.size < len(r.field) {
			r.field[r.size] = c
			r.size++
		} else {
			r.long = true
		}
		switch {
		case r.escaped:
			r.escaped = false
		case r.quoted && c == '\\':
			r.escaped = true
		case c == '"':
			r.quoted = !r.quoted
		case !r.quoted && (c == '{' || c == '['):
			r.depth++
		case !r.quoted && (c == '}' || c == ']'):
			r.depth--
		}
	}
}

func (r *oversizedRecord) finishField(key string) {
	var name string
	switch {
	case r.colon == 0:
		r.invalid = true
	case r.colon > len(r.field):
		// Even fully Unicode-escaped, "event" and "type" fit in field.
	case json.Unmarshal(r.field[:r.colon-1], &name) != nil:
		r.invalid = true
	case strings.EqualFold(name, key):
		value := r.field[r.colon:r.size]
		if r.long || r.kind != "" || json.Unmarshal(value, &r.kind) != nil || r.kind == "" {
			r.invalid = true
		}
	}
	r.size = 0
	r.colon = 0
	r.long = false
}

func (r *oversizedRecord) progress() bool {
	return r.closed && !r.invalid && r.kind != "" && r.kind != "result" && r.kind != "error"
}
