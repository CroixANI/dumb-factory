// Package mcp serves the per-attempt submission tool over stdio.
package mcp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"unicode/utf8"

	"dumb-factory/internal/runner"
)

const maxFrame = 1 << 20

// Serve handles a single child session. publish must be bound to the host's
// attempt and return nil only after exclusive publication. The caller owns the
// streams and reports returned transport errors on stderr.
func Serve(in io.Reader, out io.Writer, role string, publish func(runner.Submission) error) error {
	tool, err := runner.SubmissionToolForRole(role)
	if err != nil {
		return err
	}
	if publish == nil {
		return errors.New("missing submission publisher")
	}
	if in == nil || out == nil {
		return errors.New("missing MCP input or output stream")
	}
	s := session{tool: tool, publish: publish}
	r := bufio.NewReaderSize(in, maxFrame+1)
	var frame bytes.Buffer
	encoder := json.NewEncoder(&frame)
	encoder.SetEscapeHTML(false)
	for {
		line, err := r.ReadSlice('\n')
		if errors.Is(err, io.EOF) && len(line) == 0 {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read MCP frame: %w", err)
		}
		if reply := s.handle(line[:len(line)-1]); reply != nil {
			if err := encoder.Encode(reply); err != nil {
				return fmt.Errorf("encode MCP reply: %w", err)
			}
			if frame.Len()-1 > maxFrame {
				return errors.New("MCP reply exceeds frame limit")
			}
			if _, err := frame.WriteTo(out); err != nil {
				return fmt.Errorf("write MCP reply: %w", err)
			}
		}
	}
}

type fields map[string]json.RawMessage
type object map[string]any

func asFields(raw json.RawMessage) fields {
	var f fields
	if json.Unmarshal(raw, &f) != nil {
		return nil
	}
	return f
}

func asString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

// uniqueKeys walks a syntactically valid value before map decoding loses
// duplicate keys. UseNumber also avoids rounding or limiting integer IDs.
func uniqueKeys(d *json.Decoder) bool {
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
			if err != nil || seen[key.(string)] {
				return false
			}
			seen[key.(string)] = true
		}
		if !uniqueKeys(d) {
			return false
		}
	}
	_, err = d.Token()
	return err == nil
}

var integerID = regexp.MustCompile(`^-?(0|[1-9][0-9]*)$`)

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    object `json:"data,omitempty"`
}

var (
	badParams     = &rpcError{Code: -32602, Message: "Invalid params"}
	unknownMethod = &rpcError{Code: -32601, Message: "Method not found"}
)

func failure(id json.RawMessage, problem *rpcError) object {
	return object{"jsonrpc": "2.0", "id": id, "error": problem}
}

func (s *session) handle(line []byte) object {
	if !utf8.Valid(line) || !json.Valid(line) {
		return failure(nil, &rpcError{Code: -32700, Message: "Parse error"})
	}
	d := json.NewDecoder(bytes.NewReader(line))
	d.UseNumber()
	req := asFields(line)
	id := req["id"]
	method := asString(req["method"])
	if asString(req["jsonrpc"]) != "2.0" || method == "" ||
		(id != nil && id[0] != '"' && !integerID.Match(id)) || req["result"] != nil || req["error"] != nil {
		return failure(nil, &rpcError{Code: -32600, Message: "Invalid request"})
	}
	if !uniqueKeys(d) {
		if id == nil {
			return nil
		}
		return failure(nil, &rpcError{Code: -32600, Message: "Invalid request"})
	}
	params := asFields(req["params"])
	validParams := req["params"] == nil || params != nil
	if id == nil {
		if validParams && method == "notifications/initialized" && s.phase == initializing && params.only() {
			if modern, err := protocol(params); !modern && err == nil {
				s.phase = ready
			}
		}
		return nil
	}
	if !validParams {
		return failure(id, badParams)
	}
	modern, problem := protocol(params)
	if problem != nil {
		return failure(id, problem)
	}
	result, problem := s.dispatch(method, params, modern)
	if problem != nil {
		return failure(id, problem)
	}
	if modern {
		result["resultType"] = "complete"
		result["_meta"] = object{prefix + "serverInfo": serverInfo}
	}
	return object{"jsonrpc": "2.0", "id": id, "result": result}
}
