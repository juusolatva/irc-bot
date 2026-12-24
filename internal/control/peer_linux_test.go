//go:build linux

package control

import (
	"context"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"testing"
	"time"
)

// A connection whose peer can't be identified is closed without an answer.
func TestServeRejectsUnidentifiedPeer(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	s := NewServer(filepath.Join(t.TempDir(), "c.sock"), &fakeBot{}, slog.New(slog.DiscardHandler))
	go func() { done <- s.Serve(ctx, ln) }()

	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if data, err := io.ReadAll(conn); err != nil || len(data) != 0 {
		t.Errorf("read %q, %v; want the connection closed", data, err)
	}

	cancel()
	if err := <-done; err != nil {
		t.Errorf("Serve: %v", err)
	}
}
