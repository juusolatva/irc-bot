package irc

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"ircbot/internal/irctest"
)

type recorder struct {
	mu          sync.Mutex
	msgs        []*Message
	disconnects int
}

func (r *recorder) HandleMessage(_ *Client, m *Message) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.msgs = append(r.msgs, m)
}

func (r *recorder) HandleDisconnect(*Client, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.disconnects++
}

func testConfig(port int) Config {
	return Config{
		Host:          "127.0.0.1",
		Port:          port,
		Nick:          "testbot",
		Username:      "tb",
		Realname:      "tb",
		ReconnectMin:  50 * time.Millisecond,
		ReconnectMax:  100 * time.Millisecond,
		FloodInterval: time.Millisecond,
		Logger:        slog.New(slog.DiscardHandler),
	}
}

func startClient(t *testing.T, cfg Config, h Handler) (*Client, context.CancelFunc, <-chan error) {
	t.Helper()
	c := NewClient(cfg, h)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx, "") }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("client did not stop")
		}
	})
	return c, cancel, done
}

func TestClientRegistrationAndPing(t *testing.T) {
	srv := irctest.NewServer(t)
	cfg := testConfig(srv.Port())
	cfg.Password = t.Name() // any non-empty value works
	c, _, _ := startClient(t, cfg, &recorder{})

	conn := srv.Accept()
	conn.Expect("PASS " + t.Name())
	conn.Expect("NICK testbot")
	if got := conn.Expect("USER"); got != "USER tb 8 * tb" {
		t.Errorf("USER line = %q", got)
	}
	conn.Welcome("testbot")
	conn.Send(":irc.test 005 testbot NICKLEN=9 CHANTYPES=#&!+ :are supported by this server")
	irctest.WaitFor(t, c.Registered)

	conn.Send("PING :irc.test")
	conn.Expect("PONG irc.test")

	irctest.WaitFor(t, func() bool { v, _ := c.ISupport("NICKLEN"); return v == "9" })
	if c.ServerName() != "irc.test" {
		t.Errorf("server = %q", c.ServerName())
	}

	if err := c.Privmsg("#chan", "hello world"); err != nil {
		t.Fatal(err)
	}
	conn.Expect("PRIVMSG #chan :hello world")
}

func TestClientSkipsOverlongLines(t *testing.T) {
	srv := irctest.NewServer(t)
	rec := &recorder{}
	c, _, _ := startClient(t, testConfig(srv.Port()), rec)
	conn := srv.Accept()
	conn.Expect("USER")
	conn.Welcome("testbot")
	irctest.WaitFor(t, c.Registered)

	// Longer than the read buffer several times over; the connection
	// survives and the next line is handled.
	conn.Send(":Pekka!p@h PRIVMSG #chan :"+strings.Repeat("x", 3*readBufSize), "PING :after")
	conn.Expect("PONG after")

	rec.mu.Lock()
	defer rec.mu.Unlock()
	for _, m := range rec.msgs {
		if m.Command == "PRIVMSG" {
			t.Errorf("overlong line was handled: %d bytes", len(m.Trailing()))
		}
	}
	if rec.disconnects != 0 {
		t.Errorf("disconnects = %d, want 0", rec.disconnects)
	}
}

func TestClientSetsInvisible(t *testing.T) {
	srv := irctest.NewServer(t)
	c, _, _ := startClient(t, testConfig(srv.Port()), &recorder{})

	conn := srv.Accept()
	conn.Expect("USER")
	conn.Welcome("testbot")
	conn.ExpectExact("MODE testbot +i")
	conn.ExpectExact("MODE testbot")
	if c.Invisible() {
		t.Fatal("invisible before the server confirmed it")
	}

	// Modes on other targets don't count.
	conn.Send(":irc.test MODE someone :+i", ":irc.test 324 testbot #chan +i")
	conn.ExpectNothing(100 * time.Millisecond)
	if c.Invisible() {
		t.Fatal("invisible after someone else's mode change")
	}

	conn.Send(":irc.test 221 testbot +wi")
	irctest.WaitFor(t, c.Invisible)

	// Removing an unrelated mode keeps +i and sends nothing.
	conn.Send(":testbot MODE testbot :-w")
	conn.ExpectNothing(100 * time.Millisecond)
	if !c.Invisible() {
		t.Fatal("+i lost after -w")
	}

	// Removing +i makes the client set it again.
	conn.Send(":oper!o@h MODE testbot :+w-i")
	conn.ExpectExact("MODE testbot +i")
	if c.Invisible() {
		t.Error("still invisible after -i")
	}
	conn.Send(":testbot MODE testbot :+i")
	irctest.WaitFor(t, c.Invisible)

	// RPL_UMODEIS replaces the mode set.
	conn.Send(":irc.test 221 testbot +w")
	irctest.WaitFor(t, func() bool { return !c.Invisible() })
}

func TestClientInvisibleResetsOnReconnect(t *testing.T) {
	srv := irctest.NewServer(t)
	c, _, _ := startClient(t, testConfig(srv.Port()), &recorder{})

	conn := srv.Accept()
	conn.Expect("USER")
	conn.Welcome("testbot")
	conn.ConfirmInvisible("testbot")
	irctest.WaitFor(t, c.Invisible)
	conn.Raw.Close()
	irctest.WaitFor(t, func() bool { return !c.Invisible() })

	conn2 := srv.Accept()
	conn2.Expect("USER")
	conn2.Welcome("testbot")
	conn2.ConfirmInvisible("testbot")
	irctest.WaitFor(t, c.Invisible)
}

// syncBuffer collects log output; safe for the client's read goroutine.
type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (w *syncBuffer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func (w *syncBuffer) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.String()
}

func TestClientNeverLogsPassword(t *testing.T) {
	srv := irctest.NewServer(t)
	cfg := testConfig(srv.Port())
	password := "salasana-" + t.Name()
	cfg.Password = password
	logs := &syncBuffer{}
	cfg.Logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	c, _, _ := startClient(t, cfg, &recorder{})

	// The server gets the password; the debug log shows the line redacted
	// and the other registration lines as they are.
	conn := srv.Accept()
	conn.ExpectExact("PASS " + password)
	conn.Expect("USER")
	irctest.WaitFor(t, func() bool { return strings.Contains(logs.String(), "USER tb") })

	// A PASS queued with Send is redacted too, however the command is
	// written.
	conn.Welcome("testbot")
	irctest.WaitFor(t, c.Registered)
	for _, m := range []*Message{NewMessage("PASS", password), {Command: "pass", Params: []string{password}}} {
		if err := c.Send(m); err != nil {
			t.Fatal(err)
		}
		conn.Expect(m.Command + " " + password)
	}
	// The queue is written in order, so this line is logged after the PASS lines.
	if err := c.Send(NewMessage("PING", "after")); err != nil {
		t.Fatal(err)
	}
	conn.Expect("PING after")
	irctest.WaitFor(t, func() bool { return strings.Contains(logs.String(), "PING after") })

	got := logs.String()
	if strings.Contains(got, password) {
		t.Errorf("password in the log:\n%s", got)
	}
	for _, want := range []string{"PASS <redacted>", "NICK testbot"} {
		if !strings.Contains(got, want) {
			t.Errorf("log lacks %q:\n%s", want, got)
		}
	}
}

func TestClientWarnsAboutShortNicklen(t *testing.T) {
	for _, tt := range []struct {
		nicklen string
		warn    bool
	}{{"15", false}, {"7", false}, {"5", true}} {
		t.Run("NICKLEN="+tt.nicklen, func(t *testing.T) {
			srv := irctest.NewServer(t)
			cfg := testConfig(srv.Port()) // nick "testbot", 7 characters
			logs := &syncBuffer{}
			cfg.Logger = slog.New(slog.NewTextHandler(logs, nil))
			c, _, _ := startClient(t, cfg, &recorder{})

			conn := srv.Accept()
			conn.Expect("USER")
			conn.Welcome("testbot")
			conn.Send(":irc.test 005 testbot NICKLEN=" + tt.nicklen + " :are supported by this server")
			irctest.WaitFor(t, func() bool { _, ok := c.ISupport("NICKLEN"); return ok })
			if got := strings.Contains(logs.String(), "longer than this server allows"); got != tt.warn {
				t.Errorf("warned = %v, want %v; logs:\n%s", got, tt.warn, logs.String())
			}
		})
	}
}

func TestClientNickFallback(t *testing.T) {
	srv := irctest.NewServer(t)
	cfg := testConfig(srv.Port())
	cfg.AltNicks = []string{"altbot"}
	c, _, _ := startClient(t, cfg, &recorder{})

	conn := srv.Accept()
	conn.Expect("NICK testbot")
	conn.Send(":irc.test 433 * testbot :Nickname is already in use")
	conn.Expect("NICK altbot")
	// IRCnet nick delay
	conn.Send(":irc.test 437 * altbot :Nick/channel is temporarily unavailable")
	line := conn.Expect("NICK ")
	nick := strings.TrimPrefix(line, "NICK ")
	if !strings.HasPrefix(nick, "testbo") || len(nick) != 9 {
		t.Errorf("generated nick %q, want testbo + 3 digits", nick)
	}
	if _, err := strconv.Atoi(nick[6:]); err != nil {
		t.Errorf("generated nick %q has non-digit suffix", nick)
	}
	conn.Welcome(nick)
	irctest.WaitFor(t, c.Registered)
	if c.Nick() != nick {
		t.Errorf("Nick() = %q, want %q", c.Nick(), nick)
	}
}

func TestClientNeverAnswersCTCP(t *testing.T) {
	srv := irctest.NewServer(t)
	rec := &recorder{}
	c, _, _ := startClient(t, testConfig(srv.Port()), rec)

	conn := srv.Accept()
	conn.Expect("USER")
	conn.Welcome("testbot")
	conn.ConfirmInvisible("testbot")
	irctest.WaitFor(t, c.Invisible)

	for _, q := range []string{"VERSION", "TIME", "PING 123", "CLIENTINFO", "USERINFO", "SOURCE", "FINGER"} {
		conn.Send(":someone!x@y PRIVMSG testbot :\x01" + q + "\x01")
	}
	conn.ExpectNothing(200 * time.Millisecond)

	// The handler still sees the messages; it is up to it to ignore them.
	irctest.WaitFor(t, func() bool { rec.mu.Lock(); defer rec.mu.Unlock(); return len(rec.msgs) >= 8 })
}

func TestClientSendBeforeRegistration(t *testing.T) {
	c := NewClient(testConfig(1), nil)
	if err := c.Privmsg("#c", "x"); err != ErrNotConnected {
		t.Errorf("err = %v, want ErrNotConnected", err)
	}
	if err := c.Privmsg("#c", "x\r\nQUIT"); err != ErrInvalidMessage {
		t.Errorf("err = %v, want ErrInvalidMessage", err)
	}
}

func TestClientQuitOnShutdown(t *testing.T) {
	srv := irctest.NewServer(t)
	cfg := testConfig(srv.Port())
	c := NewClient(cfg, &recorder{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx, "") }()

	conn := srv.Accept()
	conn.Expect("USER")
	conn.Welcome("testbot")
	irctest.WaitFor(t, c.Registered)

	cancel()
	if got := conn.Expect("QUIT"); got != "QUIT :" {
		t.Errorf("quit line = %q, want empty reason", got)
	}
	conn.Raw.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
	}
}

func TestClientReconnects(t *testing.T) {
	srv := irctest.NewServer(t)
	rec := &recorder{}
	c, _, _ := startClient(t, testConfig(srv.Port()), rec)

	conn := srv.Accept()
	conn.Expect("USER")
	conn.Welcome("testbot")
	irctest.WaitFor(t, c.Registered)
	conn.Send("ERROR :Closing Link")
	conn.Raw.Close()

	conn2 := srv.Accept()
	conn2.Expect("NICK testbot")
	conn2.Expect("USER")
	conn2.Welcome("testbot")
	irctest.WaitFor(t, c.Registered)

	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.disconnects != 1 {
		t.Errorf("disconnects = %d, want 1", rec.disconnects)
	}
}

func TestClientPingTimeout(t *testing.T) {
	srv := irctest.NewServer(t)
	cfg := testConfig(srv.Port())
	cfg.PingInterval = 100 * time.Millisecond
	cfg.PingTimeout = 100 * time.Millisecond
	c, _, _ := startClient(t, cfg, &recorder{})

	conn := srv.Accept()
	conn.Expect("USER")
	conn.Welcome("testbot")
	irctest.WaitFor(t, c.Registered)

	// Server goes silent: the client must PING, then give up and reconnect.
	conn.Expect("PING keepalive")
	conn2 := srv.Accept()
	conn2.Expect("NICK testbot")
}

func TestBackoff(t *testing.T) {
	lo, hi := time.Second, 10*time.Second
	for attempt, base := range []time.Duration{1, 2, 4, 8, 10, 10} {
		d := backoff(attempt, lo, hi)
		b := base * time.Second
		if d < b*8/10 || d > b*12/10 {
			t.Errorf("attempt %d: %v not within 20%% of %v", attempt, d, b)
		}
	}
}

// startTLSServer starts a TLS server with httptest's self-signed
// certificate, which a verifying client rejects as it would one for another
// name. It accepts one connection and passes on the lines the client sends.
func startTLSServer(t *testing.T) (port int, lines <-chan string) {
	t.Helper()
	hs := httptest.NewUnstartedServer(nil)
	hs.StartTLS()
	cert := hs.TLS.Certificates
	hs.Close()

	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: cert})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	ch := make(chan string, 4)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			select {
			case ch <- strings.TrimSpace(line):
			default: // nobody is reading any more
			}
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, ch
}

func TestClientTLSVerify(t *testing.T) {
	port, lines := startTLSServer(t)
	cfg := testConfig(port)
	cfg.TLS = true
	startClient(t, cfg, &recorder{})

	select {
	case line := <-lines:
		t.Errorf("connected despite an untrusted certificate: got %q", line)
	case <-time.After(500 * time.Millisecond):
	}
}

func TestClientTLSSkipVerify(t *testing.T) {
	port, lines := startTLSServer(t)
	cfg := testConfig(port)
	cfg.TLS = true
	cfg.TLSSkipVerify = true
	startClient(t, cfg, &recorder{})

	select {
	case line := <-lines:
		if line != "NICK testbot" {
			t.Errorf("first line = %q", line)
		}
	case <-time.After(5 * time.Second):
		t.Error("no registration with verification off")
	}
}

func TestConfigDefaults(t *testing.T) {
	var cfg Config
	cfg.setDefaults()
	if cfg.Logger == nil {
		t.Error("no default logger")
	}
	cfg.Logger = nil // checked above
	want := Config{
		ConnectTimeout: 30 * time.Second,
		PingInterval:   2 * time.Minute,
		PingTimeout:    time.Minute,
		ReconnectMin:   15 * time.Second,
		ReconnectMax:   10 * time.Minute,
		FloodBurst:     4,
		FloodInterval:  2 * time.Second,
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Errorf("defaults = %+v, want %+v", cfg, want)
	}

	cfg = Config{ReconnectMin: time.Hour}
	cfg.setDefaults()
	if cfg.ReconnectMax != time.Hour {
		t.Errorf("ReconnectMax = %v, want at least ReconnectMin", cfg.ReconnectMax)
	}
}

func TestClientFollowsNickChange(t *testing.T) {
	srv := irctest.NewServer(t)
	c, _, _ := startClient(t, testConfig(srv.Port()), &recorder{})
	conn := srv.Accept()
	conn.Expect("USER")
	conn.Welcome("testbot")

	// Neither a line that can't be parsed, a late "nick in use" nor another
	// user's change affects the nick.
	conn.Send(":garbage", ":irc.test 433 testbot x :Nickname is already in use",
		":Pekka!p@h NICK Pekka2", "PING :sync")
	conn.Expect("PONG sync")
	if c.Nick() != "testbot" {
		t.Errorf("nick = %q, want testbot", c.Nick())
	}

	conn.Send(":testbot!t@h NICK uusi")
	irctest.WaitFor(t, func() bool { return c.Nick() == "uusi" })
}

func TestClientRejectsUnencodableRegistration(t *testing.T) {
	for name, mutate := range map[string]func(*Config){
		"password": func(c *Config) { c.Password = t.Name() + "\r\n" },
		"nick":     func(c *Config) { c.Nick = "x\r\nQUIT" },
	} {
		cfg := testConfig(1)
		mutate(&cfg)
		if err := NewClient(cfg, nil).register(); !errors.Is(err, ErrInvalidMessage) {
			t.Errorf("%s: register = %v, want ErrInvalidMessage", name, err)
		}
	}
}

func TestClientSendQueueFull(t *testing.T) {
	c := NewClient(testConfig(1), nil)
	c.sendq = make(chan string, 1) // nothing reads it
	c.registered = true
	if err := c.Privmsg("#chan", "eka"); err != nil {
		t.Fatal(err)
	}
	if err := c.Privmsg("#chan", "toka"); !errors.Is(err, ErrQueueFull) {
		t.Errorf("err = %v, want ErrQueueFull", err)
	}
}
