package codex

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"unicode/utf8"

	"dumb-factory/internal/jsonwire"
)

const maxFrame = 1 << 20

var (
	errMalformed = errors.New("malformed App Server frame")
	errOversized = errors.New("oversized App Server frame")
)

type kind int

const (
	response kind = iota + 1
	serverRequest
	notification
)

type message struct {
	kind      kind
	id        int64
	serverKey string
	requestID json.RawMessage
	method    string
	params    json.RawMessage
	result    json.RawMessage
	err       *rpcError
}

type rpcError struct {
	code int64
}

func (e *rpcError) Error() string {
	return "App Server returned error " + strconv.FormatInt(e.code, 10)
}

type incoming struct {
	ID     json.RawMessage `json:"id"`
	Method json.RawMessage `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

type outgoing struct {
	ID     int64  `json:"id,omitempty"`
	Method string `json:"method"`
	Params any    `json:"params,omitempty"`
}

type rejection struct {
	ID    json.RawMessage `json:"id"`
	Error rejectionError  `json:"error"`
}

type rejectionError struct {
	Code    int64  `json:"code"`
	Message string `json:"message"`
}

type frameResult struct {
	msg message
	err error
}

func readFrames(r io.Reader, frames chan<- frameResult, stop <-chan struct{}) {
	reader := bufio.NewReaderSize(struct{ io.Reader }{r}, maxFrame)
	for {
		line, err := reader.ReadSlice('\n')
		var f frameResult
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			f.err = errOversized
		case errors.Is(err, io.EOF) && len(line) > 0:
			f.err = io.ErrUnexpectedEOF
		case err != nil:
			f.err = err
		default:
			f.msg, f.err = parseFrame(line)
		}
		select {
		case frames <- f:
		case <-stop:
			return
		}
		if f.err != nil {
			return
		}
	}
}

func encodeFrame(frame any) ([]byte, error) {
	data, err := json.Marshal(frame)
	if err != nil {
		return nil, fmt.Errorf("encode App Server frame: %w", err)
	}
	if len(data)+1 > maxFrame {
		return nil, errOversized
	}
	return append(data, '\n'), nil
}

func parseFrame(line []byte) (message, error) {
	var f incoming
	d := json.NewDecoder(bytes.NewReader(line))
	d.UseNumber()
	if !utf8.Valid(line) || !jsonwire.UniqueKeys(d, true) || json.Unmarshal(line, &f) != nil {
		return message{}, errMalformed
	}
	var m message
	if f.Method != nil {
		if json.Unmarshal(f.Method, &m.method) != nil || m.method == "" || f.Result != nil || f.Error != nil || (f.Params != nil && !isObject(f.Params)) {
			return message{}, errMalformed
		}
		m.params = f.Params
		if f.ID == nil {
			m.kind = notification
			return m, nil
		}
		key, ok := serverKey(f.ID)
		if !ok {
			return message{}, errMalformed
		}
		m.kind, m.serverKey, m.requestID = serverRequest, key, f.ID
		return m, nil
	}
	id, err := strconv.ParseInt(string(f.ID), 10, 64)
	if err != nil || id <= 0 || f.Params != nil || (f.Result == nil) == (f.Error == nil) || (f.Result != nil && !isObject(f.Result)) {
		return message{}, errMalformed
	}
	m.kind, m.id, m.result = response, id, f.Result
	if f.Error != nil {
		var e struct {
			Code    *int64  `json:"code"`
			Message *string `json:"message"`
		}
		if !isObject(f.Error) || json.Unmarshal(f.Error, &e) != nil || e.Code == nil || e.Message == nil {
			return message{}, errMalformed
		}
		m.err = &rpcError{code: *e.Code}
	}
	return m, nil
}

func serverKey(raw json.RawMessage) (string, bool) {
	if len(raw) > 0 && raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) != nil || s == "" {
			return "", false
		}
		return "s" + s, true
	}
	n, err := strconv.ParseInt(string(raw), 10, 64)
	if err != nil {
		return "", false
	}
	return "n" + strconv.FormatInt(n, 10), true
}

func isObject(raw json.RawMessage) bool {
	return len(raw) > 0 && raw[0] == '{'
}
