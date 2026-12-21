// Package testnet checks whether integration tests can open loopback sockets.
package testnet

import (
	"errors"
	"net"
	"os"
	"syscall"
	"testing"
)

// RequireLoopback skips live socket tests only when the OS denies a separate
// probe outside CI. Application failures must never trigger this skip.
func RequireLoopback(t *testing.T) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err == nil {
		_ = l.Close()
		return
	}
	if os.Getenv("CI") == "" && (errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES)) {
		t.Skipf("loopback unavailable in restricted environment: %v", err)
	}
	t.Fatal(err)
}
