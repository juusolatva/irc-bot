package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"ircbot/internal/bot"
	"ircbot/internal/chat"
	"ircbot/internal/config"
	"ircbot/internal/control"
	"ircbot/internal/irctest"
)

// backend is an LLM backend that is never contacted: it has no warm_up and
// the tests send no channel messages.
const backend = `
[[llm.backend]]
name = "fake"
base_url = "http://127.0.0.1:1/v1"
model = "m1"
`

// writeConfig writes a config for a bot on the given port, with extra
// appended, to path.
func writeConfig(t *testing.T, path string, port int, extra string) {
	t.Helper()
	content := fmt.Sprintf(`
[server]
host = "127.0.0.1"
port = %d
tls = false
[identity]
nick = "testbot"
[channel]
name = "#chan"
[bot]
listen_only = false
[privacy]
protect_system_identity = false # the test machine's names are unknown
[control]
socket = %q
`, port, filepath.Join(filepath.Dir(path), "c.sock")) + extra
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// configPath returns a path for a config file in a new directory. Unix socket
// paths are limited to ~108 bytes, so the directory name is short.
func configPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "bot")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, "config.toml")
}

// syncBuffer is a bytes.Buffer safe for concurrent use.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// newTestApp loads the config at path into an app that isn't connected.
func newTestApp(t *testing.T, path string) (*app, *syncBuffer) {
	t.Helper()
	cfg, _, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	logs := &syncBuffer{}
	log := slog.New(slog.NewTextHandler(logs, nil))
	a := &app{path: path, cfg: cfg, log: log, chat: chat.New(cfg.Chat, cfg.LLM, log)}
	a.bot = bot.New(cfg, log, a.chat)
	return a, logs
}

// TestRun runs the whole daemon against a fake IRC server and controls it
// through its socket.
func TestRun(t *testing.T) {
	srv := irctest.NewServer(t)
	path := configPath(t)
	writeConfig(t, path, srv.Port(), backend)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx, path) }()

	conn := srv.Accept()
	conn.Expect("USER")
	conn.Welcome("testbot")
	conn.ConfirmInvisible("testbot")
	conn.Expect("JOIN #chan")
	conn.Send(":testbot!~irc@h.example.test JOIN #chan")

	socket := filepath.Join(filepath.Dir(path), "c.sock")
	call := func(req control.Request) *control.Response {
		t.Helper()
		resp, err := control.Call(socket, req)
		if err != nil {
			t.Fatalf("%s: %v", req.Cmd, err)
		}
		return resp
	}
	irctest.WaitFor(t, func() bool {
		return strings.Contains(string(call(control.Request{Cmd: "status"}).Result), `"joined":true`)
	})
	if resp := call(control.Request{Cmd: "say", Text: "moi kaikille"}); !resp.OK {
		t.Errorf("say: %+v", resp)
	}
	conn.Expect("PRIVMSG #chan :moi kaikille")
	on := true
	if resp := call(control.Request{Cmd: "listen_only", Value: &on}); !resp.OK {
		t.Errorf("listen_only: %+v", resp)
	}
	if resp := call(control.Request{Cmd: "say", Text: "hiljaa"}); resp.OK {
		t.Error("said something in listen-only mode")
	}
	if resp := call(control.Request{Cmd: "prompt"}); !resp.OK || strings.Contains(string(resp.Result), "testbot") {
		t.Errorf("prompt: %+v", resp)
	}

	cancel()
	conn.Expect("QUIT")
	conn.Raw.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("run = %v", err)
		}
	case <-time.After(irctest.Timeout):
		t.Fatal("run did not stop")
	}
	if _, err := os.Stat(socket); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("control socket left behind: %v", err)
	}
}

func TestRunWithoutControlSocket(t *testing.T) {
	path := configPath(t)
	writeConfig(t, path, 1, "enabled = false\n")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := run(ctx, path); err != nil {
		t.Errorf("run = %v", err)
	}
}

func TestRunStartupErrors(t *testing.T) {
	path := configPath(t)
	if err := run(context.Background(), path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing config: run = %v", err)
	}

	writeConfig(t, path, 1, "")
	// A regular file where the control socket should be.
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), "c.sock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background(), path); err == nil || !strings.Contains(err.Error(), "control socket") {
		t.Errorf("blocked socket: run = %v", err)
	}
}

func TestReload(t *testing.T) {
	path := configPath(t)
	writeConfig(t, path, 1, backend)
	a, logs := newTestApp(t, path)

	writeConfig(t, path, 2, strings.Replace(backend, "m1", "m2", 1)+"[chat]\nenabled = true\npersona = \"Olet merirosvo.\"\n")
	if err := a.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := a.Status().Chat; !st.Enabled || st.Model != "fake/m2" {
		t.Errorf("chat status = %+v", st)
	}
	if !strings.Contains(a.SystemPrompt(), "Olet merirosvo.") {
		t.Error("new persona not in the prompt")
	}
	// Only the changed section is reported as needing a restart.
	if out := logs.String(); !strings.Contains(out, "section=server") || strings.Count(out, "section=") != 1 {
		t.Errorf("log = %s", out)
	}

	// A broken config changes nothing.
	writeConfig(t, path, 0, "")
	if err := a.Reload(context.Background()); err == nil {
		t.Error("reloaded an invalid config")
	}
	if st := a.Status().Chat; !st.Enabled || st.Model != "fake/m2" {
		t.Errorf("chat status after failed reload = %+v", st)
	}
}

func TestSetChatEnabledNeedsBackend(t *testing.T) {
	path := configPath(t)
	writeConfig(t, path, 1, "")
	a, _ := newTestApp(t, path)
	ctx := context.Background()
	if err := a.SetChatEnabled(ctx, true); err == nil || a.Status().Chat.Enabled {
		t.Errorf("enabled chat without a backend: err = %v", err)
	}

	writeConfig(t, path, 1, backend)
	if err := a.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	for _, on := range []bool{true, false} {
		if err := a.SetChatEnabled(ctx, on); err != nil || a.Status().Chat.Enabled != on {
			t.Errorf("SetChatEnabled(%v): err = %v, enabled = %v", on, err, a.Status().Chat.Enabled)
		}
	}
}

func TestReloadOnSIGHUP(t *testing.T) {
	// Keeps SIGHUP from ending the test process if it arrives before
	// reloadOnSIGHUP has registered for it.
	guard := make(chan os.Signal, 1)
	signal.Notify(guard, syscall.SIGHUP)
	defer signal.Stop(guard)

	path := configPath(t)
	writeConfig(t, path, 1, backend)
	a, _ := newTestApp(t, path)
	writeConfig(t, path, 1, strings.Replace(backend, "m1", "m2", 1))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); a.reloadOnSIGHUP(ctx) }()
	irctest.WaitFor(t, func() bool {
		if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
			t.Fatal(err)
		}
		return a.Status().Chat.Model == "fake/m2"
	})
	cancel()
	<-done
}

func TestNewLogger(t *testing.T) {
	ctx := context.Background()
	for _, format := range []string{"text", "json"} {
		log := newLogger(config.Log{Level: "warn", Format: format})
		if log.Enabled(ctx, slog.LevelInfo) || !log.Enabled(ctx, slog.LevelWarn) {
			t.Errorf("%s: wrong level", format)
		}
		if _, isJSON := log.Handler().(*slog.JSONHandler); isJSON != (format == "json") {
			t.Errorf("%s: handler is %T", format, log.Handler())
		}
	}
}
