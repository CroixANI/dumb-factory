//go:build windows

package hub

import (
	"bytes"
	"context"
	"io"
	"net"
	"syscall"
	"testing"
	"time"
)

func diagSetBuffers(fd uintptr, size int) error {
	if err := syscall.SetsockoptInt(syscall.Handle(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, size); err != nil {
		return err
	}
	return syscall.SetsockoptInt(syscall.Handle(fd), syscall.SOL_SOCKET, syscall.SO_SNDBUF, size)
}

func diagBuffers(t *testing.T, label string, conn net.Conn) {
	raw, err := conn.(*net.TCPConn).SyscallConn()
	if err != nil {
		t.Log(label, err)
		return
	}
	_ = raw.Control(func(fd uintptr) {
		r, rerr := syscall.GetsockoptInt(syscall.Handle(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF)
		s, serr := syscall.GetsockoptInt(syscall.Handle(fd), syscall.SOL_SOCKET, syscall.SO_SNDBUF)
		t.Logf("%s rcvbuf=%d %v sndbuf=%d %v", label, r, rerr, s, serr)
	})
}

func TestZZLoopbackDiag(t *testing.T) {
	const size = 48 << 20
	const small = 64 << 10
	control := func(network, address string, c syscall.RawConn) error {
		var setErr error
		if err := c.Control(func(fd uintptr) { setErr = diagSetBuffers(fd, small) }); err != nil {
			return err
		}
		return setErr
	}
	for _, v := range []struct {
		name      string
		pre, post bool
		chunk     int
	}{
		{name: "default"},
		{name: "post-connect", post: true},
		{name: "pre-connect", pre: true},
		{name: "default-chunked", chunk: 32 << 10},
		{name: "pre-connect-chunked", pre: true, chunk: 32 << 10},
	} {
		t.Run(v.name, func(t *testing.T) {
			lc := net.ListenConfig{}
			dialer := net.Dialer{}
			if v.pre {
				lc.Control = control
				dialer.Control = control
			}
			listener, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = listener.Close() }()
			type result struct {
				n       int
				err     error
				elapsed time.Duration
			}
			done := make(chan result, 1)
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					done <- result{err: err}
					return
				}
				defer func() { _ = conn.Close() }()
				if v.post {
					_ = conn.(*net.TCPConn).SetWriteBuffer(small)
					_ = conn.(*net.TCPConn).SetReadBuffer(small)
				}
				diagBuffers(t, "server", conn)
				data := bytes.Repeat([]byte("a"), size)
				begin := time.Now()
				_ = conn.SetWriteDeadline(begin.Add(time.Second))
				written := 0
				if v.chunk == 0 {
					written, err = conn.Write(data)
				} else {
					for written < size && err == nil {
						var n int
						n, err = conn.Write(data[written:min(written+v.chunk, size)])
						written += n
					}
				}
				done <- result{n: written, err: err, elapsed: time.Since(begin)}
			}()
			client, err := dialer.Dial("tcp", listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = client.Close() }()
			if v.post {
				_ = client.(*net.TCPConn).SetReadBuffer(small)
			}
			diagBuffers(t, "client", client)
			var server result
			select {
			case server = <-done:
				t.Logf("server write returned before the client read: n=%d err=%v after %s", server.n, server.err, server.elapsed)
			case <-time.After(3 * time.Second):
				t.Log("server write still pending 3s after the client connected")
			}
			_ = client.SetReadDeadline(time.Now().Add(10 * time.Second))
			n, err := io.Copy(io.Discard, client)
			t.Logf("client read n=%d err=%v", n, err)
			if server.elapsed == 0 {
				select {
				case server = <-done:
					t.Logf("server write returned after the client read: n=%d err=%v after %s", server.n, server.err, server.elapsed)
				case <-time.After(5 * time.Second):
					t.Log("server write never returned")
				}
			}
		})
	}
}
