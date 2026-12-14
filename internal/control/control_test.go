package control

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"ircbot/internal/bot"
	"ircbot/internal/chat"
)

type fakeBot struct {
	mu         sync.Mutex
	listenOnly bool
	chatOn     bool
	reloads    int
	chatErr    error
	said       []string
}

func (f *fakeBot) Status() Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	return Status{
		Bot:  bot.Status{Channel: "#test", ListenOnly: f.listenOnly},
		Chat: &chat.Status{Enabled: f.chatOn},
	}
}

func (f *fakeBot) SetChatEnabled(_ context.Context, on bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if on && f.chatErr != nil {
		return f.chatErr
	}
	f.chatOn = on
	return nil
}

func (f *fakeBot) Reload(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reloads++
	return nil
}

func (f *fakeBot) SystemPrompt() string { return "Olet merirosvo." }

func (f *fakeBot) Say(text string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listenOnly {
		return text, bot.ErrListenOnly
	}
	f.said = append(f.said, text)
	return text, nil
}

func (f *fakeBot) SetListenOnly(on bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listenOnly = on
}

func startServer(t *testing.T, fb *fakeBot) string {
	t.Helper()
	// Unix socket paths are limited to ~108 bytes, so keep this short.
	dir, err := os.MkdirTemp("", "ctl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "sub", "c.sock")

	s := NewServer(path, fb, slog.New(slog.DiscardHandler))
	ln, err := s.Listen()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, ln) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Serve: %v", err)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Error("socket not removed on shutdown")
		}
	})
	return path
}

func boolPtr(b bool) *bool { return &b }

func TestPermissions(t *testing.T) {
	path := startServer(t, &fakeBot{})
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("socket mode = %v, want 0600", fi.Mode().Perm())
	}
	di, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if di.Mode().Perm() != 0o700 {
		t.Errorf("dir mode = %v, want 0700", di.Mode().Perm())
	}
}

func TestCommands(t *testing.T) {
	fb := &fakeBot{listenOnly: true}
	path := startServer(t, fb)

	resp, err := Call(path, Request{Cmd: "status"})
	if err != nil {
		t.Fatal(err)
	}
	var st Status
	if !resp.OK || json.Unmarshal(resp.Result, &st) != nil || st.Bot.Channel != "#test" || !st.Bot.ListenOnly || st.Chat == nil {
		t.Errorf("status response = %+v", resp)
	}

	resp, _ = Call(path, Request{Cmd: "say", Text: "moi"})
	if resp.OK || !strings.Contains(resp.Error, "listen-only") {
		t.Errorf("say in listen-only = %+v", resp)
	}

	resp, _ = Call(path, Request{Cmd: "listen_only", Value: boolPtr(false)})
	if !resp.OK {
		t.Errorf("listen_only = %+v", resp)
	}

	resp, _ = Call(path, Request{Cmd: "say", Text: "moi"})
	if !resp.OK || string(resp.Result) != `{"sent":"moi"}` {
		t.Errorf("say = %+v", resp)
	}

	resp, _ = Call(path, Request{Cmd: "chat", Value: boolPtr(true)})
	if !resp.OK || !fb.Status().Chat.Enabled {
		t.Errorf("chat on = %+v", resp)
	}
	fb.chatErr = errors.New("no backend")
	if resp, _ = Call(path, Request{Cmd: "chat", Value: boolPtr(true)}); resp.OK || resp.Error != "no backend" {
		t.Errorf("chat on error not passed through: %+v", resp)
	}
	resp, _ = Call(path, Request{Cmd: "reload"})
	if !resp.OK || fb.reloads != 1 {
		t.Errorf("reload = %+v", resp)
	}

	resp, _ = Call(path, Request{Cmd: "prompt"})
	if !resp.OK || string(resp.Result) != `{"prompt":"Olet merirosvo."}` {
		t.Errorf("prompt = %+v", resp)
	}

	for _, req := range []Request{{Cmd: "nope"}, {}, {Cmd: "say"}, {Cmd: "listen_only"}, {Cmd: "chat"}} {
		if resp, _ := Call(path, req); resp.OK {
			t.Errorf("request %+v succeeded, want error", req)
		}
	}
}

func TestInvalidJSONKeepsConnection(t *testing.T) {
	path := startServer(t, &fakeBot{})
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	dec := json.NewDecoder(conn)

	conn.Write([]byte("this is not json\n"))
	var resp Response
	if err := dec.Decode(&resp); err != nil || resp.OK {
		t.Fatalf("resp = %+v, err = %v", resp, err)
	}
	conn.Write([]byte(`{"cmd":"status"}` + "\n"))
	if err := dec.Decode(&resp); err != nil || !resp.OK {
		t.Fatalf("resp = %+v, err = %v", resp, err)
	}
}

func TestSecondInstanceRefused(t *testing.T) {
	path := startServer(t, &fakeBot{})
	if _, err := NewServer(path, &fakeBot{}, slog.New(slog.DiscardHandler)).Listen(); err == nil {
		t.Error("second Listen succeeded")
	}
}

func TestStaleSocketReplaced(t *testing.T) {
	dir, _ := os.MkdirTemp("", "ctl")
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "c.sock")

	// Leave a socket file behind with nobody listening.
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close()

	ln2, err := NewServer(path, &fakeBot{}, slog.New(slog.DiscardHandler)).Listen()
	if err != nil {
		t.Fatalf("stale socket not replaced: %v", err)
	}
	ln2.Close()
}

func TestRefusesNonSocket(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "file")
	os.WriteFile(path, nil, 0o600)
	if _, err := NewServer(path, &fakeBot{}, slog.New(slog.DiscardHandler)).Listen(); err == nil {
		t.Error("Listen replaced a regular file")
	}
}
