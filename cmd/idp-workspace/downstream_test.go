package main

import (
	"context"
	"fmt"
	"net"
	"syscall"
	"testing"
	"time"

	"idp-workspace/internal/authorization"
	"idp-workspace/internal/config"
)

// blackHole is a loopback address that answers no SYN: a listener whose queue is full and that accepts nobody.
func blackHole(t *testing.T) string {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Close(fd) })
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Listen(fd, 0); err != nil {
		t.Fatal(err)
	}
	sa, _ := syscall.Getsockname(fd)
	addr := fmt.Sprintf("127.0.0.1:%d", sa.(*syscall.SockaddrInet4).Port)
	for i := 0; i < 8; i++ {
		c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err != nil {
			return addr
		}
		t.Cleanup(func() { c.Close() })
	}
	t.Skip("this system accepts connections beyond a full queue")
	return ""
}

// D87: a system whose packets are dropped is given up at the dial timeout, not at the time an answer may take.
func TestADroppedConnectionIsGivenUpAtTheDialTimeout(t *testing.T) {
	d, err := downstream("idp-host", &config.Downstream{Endpoint: "http://" + blackHole(t), Auth: "forward", Timeout: 12 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, f := d.Do(context.Background(), authorization.Principal{Token: "t"}, "GET", "/v1/runs/x", "", nil, nil)
	if took := time.Since(start); f == nil || f.Code != "TARGET_UNAVAILABLE" || took < 4*time.Second || took > 8*time.Second {
		t.Errorf("%v after %s", f, took)
	}
}
