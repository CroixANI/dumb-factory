package codex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"dumb-factory/internal/testcmd/codexpeer"
)

func connOver(t *testing.T, output io.Reader) (*conn, *bytes.Buffer) {
	t.Helper()
	var input bytes.Buffer
	c := newConn(output, &input)
	t.Cleanup(c.close)
	return c, &input
}

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

func frames(lines ...string) io.Reader {
	return strings.NewReader(strings.Join(lines, "\n") + "\n")
}

func TestConnReplaysFixtureExchange(t *testing.T) {
	steps, err := codexpeer.Exchange(codexpeer.Version)
	if err != nil {
		t.Fatal(err)
	}
	clientIn, clientOut := io.Pipe()
	serverIn, serverOut := io.Pipe()
	served := make(chan error, 1)
	go func() {
		err := codexpeer.Serve(codexpeer.Version, []string{"app-server"}, clientIn, serverOut)
		_ = serverOut.Close()
		served <- err
	}()
	c := newConn(serverIn, clientOut)
	defer c.close()
	ctx := context.Background()
	for i, step := range steps {
		var f struct {
			ID     int64
			Method string
			Params json.RawMessage
		}
		if err := json.Unmarshal(step.Frame, &f); err != nil {
			t.Fatal(err)
		}
		var params any
		if f.Params != nil {
			params = f.Params
		}
		if step.From == codexpeer.FromClient && f.ID == 0 {
			if err := c.notify(f.Method, params); err != nil {
				t.Fatalf("step %d: %v", i+1, err)
			}
			continue
		}
		if step.From == codexpeer.FromClient {
			if id, err := c.request(f.Method, params); err != nil || id != f.ID {
				t.Fatalf("step %d: request id %d, %v; want %d", i+1, id, err, f.ID)
			}
			continue
		}
		m, err := c.receive(ctx)
		if err != nil || m.method != f.Method || m.id != f.ID {
			t.Fatalf("step %d: got %+v, %v; want method %q id %d", i+1, m, err, f.Method, f.ID)
		}
		if f.Method == "" && m.kind != response || f.Method != "" && m.kind != notification {
			t.Fatalf("step %d: kind %d", i+1, m.kind)
		}
	}
	if err := clientOut.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-served; err != nil {
		t.Fatalf("peer: %v", err)
	}
	if _, err := c.receive(ctx); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("after the exchange: %v", err)
	}
}

func TestConnReadsFragmentedFrames(t *testing.T) {
	output := iotest.OneByteReader(frames(
		`{"method":"thread/started","params":{"thread":{"id":"t"}}}`,
		`{"id":"srv-1","method":"item/tool/call","params":{}}`,
		`{"id":1,"result":{"thread":{"id":"t"}}}`,
	))
	c, input := connOver(t, output)
	var got []string
	var result struct{ Thread struct{ ID string } }
	err := c.call(context.Background(), "thread/start", map[string]string{"cwd": "/w"}, &result, func(m message) error {
		got = append(got, m.method)
		return nil
	})
	if err != nil || result.Thread.ID != "t" || strings.Join(got, ",") != "thread/started,item/tool/call" {
		t.Fatalf("call = %v, %+v, %q", err, result, got)
	}
	if want := `{"id":1,"method":"thread/start","params":{"cwd":"/w"}}` + "\n"; input.String() != want {
		t.Fatalf("sent %q, want %q", input.String(), want)
	}
}

func TestConnRejectsMalformedFrames(t *testing.T) {
	for name, line := range map[string]string{
		"duplicate key":          `{"id":1,"result":{},"id":1}`,
		"case-folded duplicate":  `{"id":1,"ID":1,"result":{}}`,
		"nested duplicate":       `{"id":1,"result":{"turn":{"id":"a","id":"b"}}}`,
		"invalid UTF-8":          "{\"id\":1,\"result\":{\"a\":\"\xff\"}}",
		"array":                  `[{"id":1,"result":{}}]`,
		"null":                   `null`,
		"empty line":             ``,
		"truncated":              `{"id":1,"result":{}`,
		"trailing value":         `{"id":1,"result":{}} {}`,
		"result and error":       `{"id":1,"result":{},"error":{"code":1,"message":"m"}}`,
		"no result":              `{"id":1}`,
		"params on response":     `{"id":1,"result":{},"params":{}}`,
		"string response ID":     `{"id":"1","result":{}}`,
		"zero response ID":       `{"id":0,"result":{}}`,
		"fractional response ID": `{"id":1.0,"result":{}}`,
		"error without code":     `{"id":1,"error":{"message":"m"}}`,
		"error without message":  `{"id":1,"error":{"code":1}}`,
		"error as string":        `{"id":1,"error":"m"}`,
		"null request ID":        `{"id":null,"method":"item/tool/call","params":{}}`,
		"object request ID":      `{"id":{},"method":"item/tool/call","params":{}}`,
		"empty method":           `{"method":"","params":{}}`,
		"numeric method":         `{"method":7,"params":{}}`,
		"null method":            `{"method":null,"params":{}}`,
		"method with result":     `{"method":"turn/completed","result":{}}`,
		"array params":           `{"method":"turn/completed","params":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := connOver(t, frames(line, `{"id":1,"result":{}}`))
			err := c.call(context.Background(), "initialize", nil, nil, func(message) error { return nil })
			if !errors.Is(err, errMalformed) {
				t.Fatalf("call = %v, want malformed frame", err)
			}
			if _, err := c.receive(context.Background()); !errors.Is(err, errMalformed) {
				t.Fatalf("later receive = %v, want the first failure", err)
			}
		})
	}
}

func TestConnBoundsFramesInBothDirections(t *testing.T) {
	response := func(size int) string {
		const prefix, suffix = `{"id":1,"result":{"p":"`, `"}}`
		return prefix + strings.Repeat("x", size-len(prefix)-len(suffix)-1) + suffix
	}
	for _, size := range []int{maxFrame, maxFrame + 1} {
		line := response(size)
		for name, output := range map[string]io.Reader{
			"plain":         frames(line),
			"larger buffer": bufio.NewReaderSize(frames(line), 2*maxFrame),
		} {
			c, _ := connOver(t, output)
			err := c.call(context.Background(), "initialize", nil, nil, nil)
			if size == maxFrame {
				if err != nil {
					t.Fatalf("%s at the limit: %v", name, err)
				}
				continue
			}
			if !errors.Is(err, errOversized) {
				t.Fatalf("%s incoming overflow = %v", name, err)
			}
			if _, err := c.receive(context.Background()); !errors.Is(err, errOversized) {
				t.Fatalf("%s after incoming overflow = %v", name, err)
			}
		}
	}

	base, err := encodeFrame(outgoing{ID: 1, Method: "turn/start", Params: map[string]string{"text": ""}})
	if err != nil {
		t.Fatal(err)
	}
	fits := strings.Repeat("x", maxFrame-len(base))
	c, input := connOver(t, strings.NewReader(""))
	if _, err := c.request("turn/start", map[string]string{"text": fits}); err != nil || input.Len() != maxFrame {
		t.Fatalf("request at the limit = %v, %d bytes", err, input.Len())
	}
	input.Reset()
	if _, err := c.request("turn/start", map[string]string{"text": fits + "x"}); !errors.Is(err, errOversized) || input.Len() != 0 {
		t.Fatalf("outgoing overflow = %v, %d bytes", err, input.Len())
	}
	if err := c.notify("initialized", nil); !errors.Is(err, errOversized) || input.Len() != 0 {
		t.Fatalf("after overflow = %v, %d bytes", err, input.Len())
	}
}

func TestConnCorrelatesRequestIDs(t *testing.T) {
	for name, tc := range map[string]struct {
		requests int
		lines    []string
		want     error
	}{
		"out of order":        {2, []string{`{"id":2,"result":{}}`, `{"id":1,"result":{}}`}, nil},
		"unknown response":    {1, []string{`{"id":2,"result":{}}`}, errUnknownResponse},
		"repeated response":   {2, []string{`{"id":1,"result":{}}`, `{"id":1,"result":{}}`}, errUnknownResponse},
		"separate namespaces": {1, []string{`{"id":1,"method":"item/tool/call","params":{}}`, `{"id":"1","method":"item/tool/call","params":{}}`, `{"id":1,"result":{}}`}, nil},
		"repeated number":     {1, []string{`{"id":7,"method":"item/tool/call","params":{}}`, `{"id":7,"method":"item/tool/call","params":{}}`}, errRepeatedRequest},
		"repeated string":     {1, []string{`{"id":"a7","method":"item/tool/call","params":{}}`, `{"id":"a7","method":"item/tool/call","params":{}}`}, errRepeatedRequest},
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := connOver(t, frames(tc.lines...))
			for i := 0; i < tc.requests; i++ {
				if _, err := c.request("thread/start", nil); err != nil {
					t.Fatal(err)
				}
			}
			var err error
			for range tc.lines {
				if _, err = c.receive(context.Background()); err != nil {
					break
				}
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("receive = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestConnRoutesNotificationsAndErrors(t *testing.T) {
	c, _ := connOver(t, frames(
		`{"id":1,"error":{"code":-32600,"message":"secret detail"}}`,
		`{"method":"thread/tokenUsage/updated","params":{}}`,
		`{"id":2,"result":{}}`,
	))
	err := c.call(context.Background(), "thread/start", nil, nil, nil)
	var rpc *rpcError
	if !errors.As(err, &rpc) || rpc.code != -32600 || strings.Contains(err.Error(), "secret") {
		t.Fatalf("error response = %v", err)
	}
	if err := c.call(context.Background(), "thread/start", nil, nil, nil); !errors.Is(err, errUnexpectedTraffic) {
		t.Fatalf("unhandled notification = %v", err)
	}

	handlerErr := errors.New("rejected request")
	c, _ = connOver(t, frames(`{"id":9,"method":"item/commandExecution/requestApproval","params":{}}`, `{"id":1,"result":{}}`))
	err = c.call(context.Background(), "turn/start", nil, nil, func(m message) error {
		if m.kind != serverRequest {
			t.Errorf("kind %d", m.kind)
		}
		return handlerErr
	})
	if !errors.Is(err, handlerErr) {
		t.Fatalf("handler failure = %v", err)
	}
	if _, err := c.receive(context.Background()); !errors.Is(err, handlerErr) {
		t.Fatalf("later success accepted: %v", err)
	}

	for name, line := range map[string]string{
		"array result":  `{"id":1,"result":[]}`,
		"null result":   `{"id":1,"result":null}`,
		"string result": `{"id":1,"result":"t"}`,
		"number result": `{"id":1,"result":1}`,
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := connOver(t, frames(line, `{"id":2,"result":{"thread":{"id":"t"}}}`))
			result := struct{ Thread struct{ ID string } }{}
			result.Thread.ID = "stale"
			if err := c.call(context.Background(), "thread/start", nil, &result, nil); !errors.Is(err, errMalformed) || result.Thread.ID != "stale" {
				t.Fatalf("mistyped result = %v, %+v", err, result)
			}
			if err := c.call(context.Background(), "thread/start", nil, &result, nil); !errors.Is(err, errMalformed) || result.Thread.ID != "stale" {
				t.Fatalf("later call = %v, %+v", err, result)
			}
		})
		t.Run(name+" without destination", func(t *testing.T) {
			c, _ := connOver(t, frames(line, `{"id":2,"result":{}}`))
			if err := c.call(context.Background(), "initialize", nil, nil, nil); !errors.Is(err, errMalformed) {
				t.Fatalf("discarded result = %v", err)
			}
			if err := c.call(context.Background(), "initialize", nil, nil, nil); !errors.Is(err, errMalformed) {
				t.Fatalf("later call = %v", err)
			}
		})
		t.Run(name+" on receive", func(t *testing.T) {
			c, _ := connOver(t, frames(line, `{"id":2,"result":{}}`))
			if _, err := c.request("initialize", nil); err != nil {
				t.Fatal(err)
			}
			if _, err := c.receive(context.Background()); !errors.Is(err, errMalformed) {
				t.Fatalf("receive = %v", err)
			}
			if _, err := c.receive(context.Background()); !errors.Is(err, errMalformed) {
				t.Fatalf("later receive = %v", err)
			}
		})
	}
}

func TestConnFailsOnEarlyEOF(t *testing.T) {
	for name, output := range map[string]string{
		"clean end":     "",
		"partial frame": `{"id":1,"res`,
		"after notice":  `{"method":"thread/started","params":{}}` + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := connOver(t, strings.NewReader(output))
			err := c.call(context.Background(), "initialize", nil, nil, func(message) error { return nil })
			if !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("call = %v", err)
			}
			if _, err := c.request("initialize", nil); !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("later request = %v", err)
			}
		})
	}
}

func TestConnStopsOnCancellationAndWriteFailure(t *testing.T) {
	blocked, unblock := io.Pipe()
	defer func() { _ = unblock.Close() }()
	var input bytes.Buffer
	c := newConn(blocked, &input)
	defer c.close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.call(ctx, "initialize", nil, nil, nil); !errors.Is(err, context.Canceled) || input.Len() != 0 || len(c.pending) != 0 {
		t.Fatalf("canceled call = %v, sent %q, pending %v", err, input.String(), c.pending)
	}
	if err := c.call(context.Background(), "turn/start", nil, nil, nil); !errors.Is(err, context.Canceled) || input.Len() != 0 {
		t.Fatalf("call after cancellation = %v, sent %q", err, input.String())
	}
	if err := c.notify("initialized", nil); !errors.Is(err, context.Canceled) || input.Len() != 0 {
		t.Fatalf("after cancellation = %v, sent %q", err, input.String())
	}

	broken := errors.New("broken pipe")
	c = newConn(strings.NewReader(""), failingWriter{broken})
	defer c.close()
	if _, err := c.request("initialize", nil); !errors.Is(err, broken) || len(c.pending) != 0 {
		t.Fatalf("write failure = %v, pending %v", err, c.pending)
	}
}
