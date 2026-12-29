//go:build linux

package control

import (
	"context"
	"io"
	"log/slog"
	"net"
	"os"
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

// Another user could replace the socket in a directory they can write to.
func TestListenRefusesUnsafeDirectory(t *testing.T) {
	base := t.TempDir()
	mkdir := func(name string, mode os.FileMode) string {
		dir := filepath.Join(base, name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, mode); err != nil { // regardless of umask
			t.Fatal(err)
		}
		return dir
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(mkdir("target", 0o700), link); err != nil {
		t.Fatal(err)
	}
	for dir, ok := range map[string]bool{
		mkdir("private", 0o700):  true,
		mkdir("readable", 0o755): true,
		mkdir("group", 0o770):    false,
		mkdir("shared", 0o1777):  false,
		link:                     false,
	} {
		ln, err := NewServer(filepath.Join(dir, "c.sock"), &fakeBot{}, slog.New(slog.DiscardHandler)).Listen()
		if (err == nil) != ok {
			t.Errorf("%s: Listen error = %v, want success %v", filepath.Base(dir), err, ok)
		}
		if ln != nil {
			ln.Close()
		}
	}
}

func TestDirectoryOwner(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root owns the test directory")
	}
	if err := checkDir("/"); err == nil {
		t.Error("a directory owned by root was accepted")
	}
}
