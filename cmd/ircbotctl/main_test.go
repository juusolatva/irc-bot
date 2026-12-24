package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ircbot/internal/bot"
	"ircbot/internal/chat"
	"ircbot/internal/control"
)

// fakeBot answers control requests with fixed data.
type fakeBot struct{ status control.Status }

func (f *fakeBot) Status() control.Status                     { return f.status }
func (f *fakeBot) Say(text string) (string, error)            { return text, nil }
func (f *fakeBot) SetListenOnly(bool)                         {}
func (f *fakeBot) SetChatEnabled(context.Context, bool) error { return nil }
func (f *fakeBot) Reload(context.Context) error               { return errors.New("bad config") }
func (f *fakeBot) SystemPrompt() string                       { return "Olet merirosvo." }

// startServer serves fb on a control socket and returns the socket's path.
func startServer(t *testing.T, fb *fakeBot) string {
	t.Helper()
	// Unix socket paths are limited to ~108 bytes, so keep this short.
	dir, err := os.MkdirTemp("", "ctl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "c.sock")
	srv := control.NewServer(path, fb, slog.New(slog.DiscardHandler))
	ln, err := srv.Listen()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, ln) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
	return path
}

func runCtl(args ...string) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	code = run(args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestCommands(t *testing.T) {
	path := startServer(t, &fakeBot{})
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"say", "moi", "vaan"}, "sent: moi vaan\n"},
		{[]string{"listen-only", "on"}, "listen-only: on\n"},
		{[]string{"listen-only", "off"}, "listen-only: off\n"},
		{[]string{"chat", "on"}, "chat: on\n"},
		{[]string{"chat", "off"}, "chat: off\n"},
		{[]string{"prompt"}, "Olet merirosvo.\n"},
	} {
		code, stdout, stderr := runCtl(append([]string{"-socket", path}, tt.args...)...)
		if code != 0 || stdout != tt.want || stderr != "" {
			t.Errorf("%q: code %d, stdout %q, stderr %q; want stdout %q", tt.args, code, stdout, stderr, tt.want)
		}
	}
}

func TestCommandFailureExitsWithOne(t *testing.T) {
	path := startServer(t, &fakeBot{})
	code, stdout, stderr := runCtl("-socket", path, "reload")
	if code != 1 || stdout != "" || stderr != "ircbotctl: bad config\n" {
		t.Errorf("reload: code %d, stdout %q, stderr %q", code, stdout, stderr)
	}

	code, _, stderr = runCtl("-socket", filepath.Join(t.TempDir(), "none.sock"), "status")
	if code != 1 || !strings.Contains(stderr, "cannot reach the bot") {
		t.Errorf("no bot: code %d, stderr %q", code, stderr)
	}

	code, _, stderr = runCtl("-config", filepath.Join(t.TempDir(), "none.toml"), "status")
	if code != 1 || !strings.Contains(stderr, "none.toml") {
		t.Errorf("no config: code %d, stderr %q", code, stderr)
	}
}

func TestInvalidUsage(t *testing.T) {
	for _, args := range [][]string{
		{},
		{"dance"},
		{"say"},
		{"say", " "},
		{"chat"},
		{"chat", "maybe"},
		{"listen-only"},
		{"listen-only", "on", "off"},
		{"-nonsense"},
	} {
		code, stdout, stderr := runCtl(args...)
		if code != 2 || stdout != "" || !strings.Contains(stderr, "Usage: ircbotctl") {
			t.Errorf("%q: code %d, stdout %q, stderr %q; want code 2 and the usage", args, code, stdout, stderr)
		}
	}
	if code, _, stderr := runCtl("-h"); code != 0 || !strings.Contains(stderr, "Usage: ircbotctl") {
		t.Errorf("-h: code %d, stderr %q", code, stderr)
	}
}

func TestSocketPath(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/1234")
	cfg := filepath.Join(t.TempDir(), "config.toml")
	content := `
[server]
host = "irc.example.test"
[identity]
nick = "testbot"
[channel]
name = "#chan"
[control]
socket = "/run/from-config.sock"
`
	if err := os.WriteFile(cfg, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ config, socket, want string }{
		{"", "", "/run/user/1234/ircbot/control.sock"},
		{cfg, "", "/run/from-config.sock"},
		{cfg, "/run/flag.sock", "/run/flag.sock"},
	} {
		if got, err := socketPath(tt.config, tt.socket); err != nil || got != tt.want {
			t.Errorf("socketPath(%q, %q) = %q, %v; want %q", tt.config, tt.socket, got, err, tt.want)
		}
	}
}

// checkRows verifies that out has a "key: value" row for each entry in want,
// and no row for the keys in absent.
func checkRows(t *testing.T, out string, want map[string]string, absent ...string) {
	t.Helper()
	rows := make(map[string]string)
	for _, line := range strings.Split(out, "\n") {
		if k, v, ok := strings.Cut(line, ":"); ok {
			rows[k] = strings.TrimSpace(v)
		}
	}
	for k, v := range want {
		if rows[k] != v {
			t.Errorf("row %q = %q, want %q", k, rows[k], v)
		}
	}
	for _, k := range absent {
		if v, ok := rows[k]; ok {
			t.Errorf("unexpected row %q = %q", k, v)
		}
	}
}

func TestStatusFull(t *testing.T) {
	hourAgo := time.Now().Add(-time.Hour)
	path := startServer(t, &fakeBot{control.Status{
		Bot: bot.Status{
			Connected: true, Server: "irc.example.test", Nick: "testbot", Channel: "#chan",
			Joined: true, Members: 3, ListenOnly: true, Sent: 7, Filtered: 2, DroppedEvents: 1,
			Started: hourAgo, LastActivity: hourAgo,
		},
		Chat: &chat.Status{
			Enabled: true, Model: "fake/m", WakeWords: []string{"kahvi", "tee"}, Busy: true,
			RepliesLastHour: 4, MaxPerHour: 20, LastReply: hourAgo,
			LastBackend: "fake", LastLatency: "1.2s", LastError: "timeout", LastErrorAt: hourAgo,
		},
	}})
	code, stdout, stderr := runCtl("-socket", path, "status")
	if code != 0 {
		t.Fatalf("code %d, stderr %q", code, stderr)
	}
	checkRows(t, stdout, map[string]string{
		"connected": "yes", "server": "irc.example.test", "nick": "testbot", "channel": "#chan",
		"joined": "yes", "anonymous channel": "no", "known members": "3", "listen-only": "on",
		"messages sent": "7", "filtered replies": "2", "dropped events": "1",
		"chat": "on", "model": "fake/m", "wake words": "kahvi, tee", "replies/hour": "4 of max 20",
		"last backend": "fake (1.2s)", "busy": "preparing a reply",
	})
	for _, want := range []string{"last activity:", "last reply:", "ago: timeout"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("output lacks %q:\n%s", want, stdout)
		}
	}
}

func TestStatusLeavesOutUnknownValues(t *testing.T) {
	path := startServer(t, &fakeBot{control.Status{Chat: &chat.Status{}}})
	code, stdout, stderr := runCtl("-socket", path, "status")
	if code != 0 {
		t.Fatalf("code %d, stderr %q", code, stderr)
	}
	checkRows(t, stdout, map[string]string{"connected": "no", "joined": "no", "chat": "off"},
		"server", "nick", "dropped events", "last activity",
		"wake words", "last reply", "last backend", "busy", "last error")
}

func TestPrintResultRejectsBadJSON(t *testing.T) {
	for _, cmd := range []string{"status", "say", "listen_only", "chat", "prompt"} {
		var out bytes.Buffer
		if err := printResult(&out, cmd, []byte(`"unexpected"`)); err == nil {
			t.Errorf("%s: no error, printed %q", cmd, out.String())
		}
	}
	var out bytes.Buffer
	if err := printResult(&out, "reload", nil); err != nil || !strings.HasPrefix(out.String(), "reloaded") {
		t.Errorf("reload: printed %q, err = %v", out.String(), err)
	}
}
