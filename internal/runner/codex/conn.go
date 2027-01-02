package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

const (
	rejectedRequestCode    = -32000
	rejectedRequestMessage = "request rejected by dumb-factory"
)

var (
	errUnknownResponse   = errors.New("unknown or repeated App Server response ID")
	errRepeatedRequest   = errors.New("repeated App Server request ID")
	errUnexpectedTraffic = errors.New("unexpected App Server message")
)

type conn struct {
	input    io.Writer
	frames   chan frameResult
	stop     chan struct{}
	next     int64
	pending  map[int64]bool
	seen     map[string]bool
	draining bool
	ended    bool
	err      error
}

func newConn(output io.Reader, input io.Writer) *conn {
	c := &conn{
		input:   input,
		frames:  make(chan frameResult),
		stop:    make(chan struct{}),
		pending: make(map[int64]bool),
		seen:    make(map[string]bool),
	}
	go readFrames(output, c.frames, c.stop)
	return c
}

func (c *conn) close() {
	close(c.stop)
}

func (c *conn) fail(err error) error {
	if c.err == nil {
		c.err = err
	}
	return c.err
}

func (c *conn) write(frame any) error {
	if c.err != nil {
		return c.err
	}
	data, err := encodeFrame(frame)
	if err != nil {
		return c.fail(err)
	}
	if _, err := c.input.Write(data); err != nil {
		return c.fail(fmt.Errorf("write App Server frame: %w", err))
	}
	return nil
}

func (c *conn) notify(method string, params any) error {
	return c.write(outgoing{Method: method, Params: params})
}

func (c *conn) reject(m message) error {
	return c.write(rejection{ID: m.requestID, Error: rejectionError{Code: rejectedRequestCode, Message: rejectedRequestMessage}})
}

func (c *conn) drain(ctx context.Context, handle func(message) error) error {
	c.draining = true
	for {
		m, err := c.receive(ctx)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := handle(m); err != nil {
			return c.fail(err)
		}
	}
}

func (c *conn) sendUnanswered(method string, params any) error {
	c.next++
	data, err := encodeFrame(outgoing{ID: c.next, Method: method, Params: params})
	if err != nil {
		return err
	}
	_, err = c.input.Write(data)
	return err
}

func (c *conn) drainAfterCancel(observe func(message)) {
	for !c.ended {
		f := <-c.frames
		if f.err != nil {
			c.ended = true
			return
		}
		observe(f.msg)
	}
}

func (c *conn) request(method string, params any) (int64, error) {
	if c.err != nil {
		return 0, c.err
	}
	c.next++
	id := c.next
	if err := c.write(outgoing{ID: id, Method: method, Params: params}); err != nil {
		return 0, err
	}
	c.pending[id] = true
	return id, nil
}

func (c *conn) receive(ctx context.Context) (message, error) {
	if c.err != nil {
		return message{}, c.err
	}
	select {
	case <-ctx.Done():
		return message{}, c.fail(ctx.Err())
	case f := <-c.frames:
		if f.err != nil {
			c.ended = true
			if errors.Is(f.err, io.EOF) {
				if c.draining {
					return message{}, c.fail(io.EOF)
				}
				f.err = io.ErrUnexpectedEOF
			}
			return message{}, c.fail(fmt.Errorf("read App Server frame: %w", f.err))
		}
		m := f.msg
		switch m.kind {
		case response:
			if !c.pending[m.id] {
				return message{}, c.fail(errUnknownResponse)
			}
			delete(c.pending, m.id)
		case serverRequest:
			if c.seen[m.serverKey] {
				return message{}, c.fail(errRepeatedRequest)
			}
			c.seen[m.serverKey] = true
		}
		return m, nil
	}
}

func (c *conn) call(ctx context.Context, method string, params, result any, handle func(message) error) error {
	if err := ctx.Err(); err != nil {
		return c.fail(err)
	}
	id, err := c.request(method, params)
	if err != nil {
		return err
	}
	for {
		m, err := c.receive(ctx)
		if err != nil {
			return err
		}
		if m.kind != response || m.id != id {
			if handle == nil {
				return c.fail(errUnexpectedTraffic)
			}
			if err := handle(m); err != nil {
				return c.fail(err)
			}
			continue
		}
		if m.err != nil {
			return m.err
		}
		if result != nil && json.Unmarshal(m.result, result) != nil {
			return c.fail(errMalformed)
		}
		return nil
	}
}
