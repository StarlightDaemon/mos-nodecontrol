package health

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

func TestLocalClientChecksPeerBeforeSending(t *testing.T) {
	path := filepath.Join(testutil.RunDir(t), "sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	uid := uint32(os.Geteuid())
	for _, expected := range []uint32{uid ^ 1, uid} {
		conn, err := dialLocalPeer(context.Background(), path, expected)
		if expected == uid && err != nil {
			t.Fatal(err)
		}
		if conn != nil {
			conn.Close()
		}
		if expected != uid && (conn != nil || err == nil) {
			t.Fatal("unexpected server UID was accepted")
		}
		accepted, err := listener.Accept()
		if err != nil {
			t.Fatal(err)
		}
		accepted.SetReadDeadline(time.Now().Add(time.Second))
		n, err := accepted.Read(make([]byte, 1))
		accepted.Close()
		if n != 0 || !errors.Is(err, io.EOF) {
			t.Fatalf("read %d bytes: %v", n, err)
		}
	}
}

func TestLocalListenerRejectsBeforeHTTP(t *testing.T) {
	path := filepath.Join(testutil.RunDir(t), "sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	server := &http.Server{Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) })}
	done := make(chan error, 1)
	go func() { done <- server.Serve(localAdminListener{listener, uint32(os.Geteuid()) ^ 1}) }()
	defer func() { server.Close(); <-done }()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := Query(ctx, path); err == nil || ctx.Err() != nil {
		t.Fatalf("wanted immediate peer rejection: %v", err)
	}
	if calls.Load() != 0 {
		t.Fatal("rejected request reached the handler")
	}
}
