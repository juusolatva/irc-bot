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
	reloadErr  error
	sayErr     error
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
	return f.reloadErr
}

func (f *fakeBot) SystemPrompt() string { return "Olet merirosvo." }

func (f *fakeBot) Say(text string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listenOnly {
		return text, bot.ErrListenOnly
	}
	if f.sayErr != nil {
		return "", f.sayErr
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

	// The steps run in order on one bot; later ones depend on the state
	// earlier ones leave behind.
	steps := []struct {
		name   string
		before func()
		req    Request
		ok     func(*Response) bool
	}{
		{name: "status", req: Request{Cmd: "status"}, ok: func(resp *Response) bool {
			var st Status
			return resp.OK && json.Unmarshal(resp.Result, &st) == nil &&
				st.Bot.Channel == "#test" && st.Bot.ListenOnly && st.Chat != nil
		}},
		{name: "say in listen-only", req: Request{Cmd: "say", Text: "moi"}, ok: func(resp *Response) bool {
			return !resp.OK && strings.Contains(resp.Error, "listen-only")
		}},
		{name: "listen_only off", req: Request{Cmd: "listen_only", Value: boolPtr(false)}, ok: func(resp *Response) bool {
			return resp.OK
		}},
		{name: "say", req: Request{Cmd: "say", Text: "moi"}, ok: func(resp *Response) bool {
			return resp.OK && string(resp.Result) == `{"sent":"moi"}`
		}},
		{name: "chat on", req: Request{Cmd: "chat", Value: boolPtr(true)}, ok: func(resp *Response) bool {
			return resp.OK && fb.Status().Chat.Enabled
		}},
		{
			name: "chat on error is passed through",
			before: func() {
				fb.mu.Lock()
				fb.chatErr = errors.New("no backend")
				fb.mu.Unlock()
			},
			req: Request{Cmd: "chat", Value: boolPtr(true)},
			ok:  func(resp *Response) bool { return !resp.OK && resp.Error == "no backend" },
		},
		{name: "reload", req: Request{Cmd: "reload"}, ok: func(resp *Response) bool {
			fb.mu.Lock()
			defer fb.mu.Unlock()
			return resp.OK && fb.reloads == 1
		}},
		{name: "prompt", req: Request{Cmd: "prompt"}, ok: func(resp *Response) bool {
			return resp.OK && string(resp.Result) == `{"prompt":"Olet merirosvo."}`
		}},
	}
	for _, step := range steps {
		if step.before != nil {
			step.before()
		}
		resp, err := Call(path, step.req)
		if err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if !step.ok(resp) {
			t.Errorf("%s: response = %+v", step.name, resp)
		}
	}
}

func TestInvalidCommands(t *testing.T) {
	path := startServer(t, &fakeBot{})
	for _, req := range []Request{{Cmd: "nope"}, {}, {Cmd: "say"}, {Cmd: "listen_only"}, {Cmd: "chat"}} {
		resp, err := Call(path, req)
		if err != nil {
			t.Fatalf("request %+v: %v", req, err)
		}
		if resp.OK {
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

func TestControllerErrorsArePassedOn(t *testing.T) {
	path := startServer(t, &fakeBot{sayErr: bot.ErrFiltered, reloadErr: errors.New("bad config")})
	for want, req := range map[string]Request{
		bot.ErrFiltered.Error(): {Cmd: "say", Text: "moi"},
		"bad config":            {Cmd: "reload"},
	} {
		resp, err := Call(path, req)
		if err != nil {
			t.Fatalf("%s: %v", req.Cmd, err)
		}
		if resp.OK || resp.Error != want {
			t.Errorf("%s: response = %+v, want error %q", req.Cmd, resp, want)
		}
	}
}

func TestListenFailsWithoutUsableDirectory(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	dangling := filepath.Join(dir, "dangling")
	if err := os.Symlink(filepath.Join(dir, "missing"), dangling); err != nil {
		t.Fatal(err)
	}
	for _, parent := range []string{file, dangling} {
		ln, err := NewServer(filepath.Join(parent, "c.sock"), &fakeBot{}, slog.New(slog.DiscardHandler)).Listen()
		if err == nil {
			ln.Close()
			t.Errorf("Listen succeeded under %s", filepath.Base(parent))
		}
	}
}

func TestServeReportsListenerFailure(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln.Close()
	s := NewServer(filepath.Join(t.TempDir(), "c.sock"), &fakeBot{}, slog.New(slog.DiscardHandler))
	if err := s.Serve(context.Background(), ln); !errors.Is(err, net.ErrClosed) {
		t.Errorf("Serve = %v, want net.ErrClosed", err)
	}
}

func TestCallErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.sock")
	if _, err := Call(path, Request{Cmd: "status"}); err == nil {
		t.Error("Call succeeded with nobody listening")
	}

	// A server that hangs up without answering.
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		if conn, err := ln.Accept(); err == nil {
			conn.Close()
		}
	}()
	if _, err := Call(path, Request{Cmd: "status"}); err == nil {
		t.Error("Call succeeded without a response")
	}
}
