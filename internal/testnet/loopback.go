package testnet

import (
	"errors"
	"net"
	"os"
	"syscall"
	"testing"
)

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
