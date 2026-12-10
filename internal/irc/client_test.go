package irc

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeServer is a scripted IRC server for tests.
type fakeServer struct {
	t     *testing.T
	ln    net.Listener
	conns chan *fakeConn
}

type fakeConn struct {
	t    *testing.T
	conn net.Conn
	r    *bufio.Reader
}

func newFakeServer(t *testing.T) *fakeServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &fakeServer{t: t, ln: ln, conns: make(chan *fakeConn, 4)}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			s.conns <- &fakeConn{t: t, conn: c, r: bufio.NewReader(c)}
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return s
}

func (s *fakeServer) port() int { return s.ln.Addr().(*net.TCPAddr).Port }

func (s *fakeServer) accept() *fakeConn {
	s.t.Helper()
	select {
	case c := <-s.conns:
		s.t.Cleanup(func() { c.conn.Close() })
		return c
	case <-time.After(5 * time.Second):
		s.t.Fatal("client did not connect")
		return nil
	}
}

// expect reads lines until one starts with prefix.
func (c *fakeConn) expect(prefix string) string {
	c.t.Helper()
	_ = c.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		line, err := c.r.ReadString('\n')
		if err != nil {
			c.t.Fatalf("waiting for %q: %v", prefix, err)
		}
		line = strings.TrimRight(line, "\r\n")
		if strings.HasPrefix(line, prefix) {
			return line
		}
	}
}

// expectNothing asserts the client sends nothing within d.
func (c *fakeConn) expectNothing(d time.Duration) {
	c.t.Helper()
	_ = c.conn.SetReadDeadline(time.Now().Add(d))
	line, err := c.r.ReadString('\n')
	if err == nil {
		c.t.Fatalf("unexpected line from client: %q", line)
	}
}

func (c *fakeConn) send(lines ...string) {
	c.t.Helper()
	for _, l := range lines {
		if _, err := io.WriteString(c.conn, l+"\r\n"); err != nil {
			c.t.Fatal(err)
		}
	}
}

func (c *fakeConn) welcome(nick string) {
	c.send(":irc.test 001 " + nick + " :Welcome to the Internet Relay Network " + nick + "!~u@10.1.2.3")
}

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

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestClientRegistrationAndPing(t *testing.T) {
	srv := newFakeServer(t)
	cfg := testConfig(srv.port())
	cfg.Password = t.Name() // any non-empty value works
	c, _, _ := startClient(t, cfg, &recorder{})

	conn := srv.accept()
	conn.expect("PASS " + t.Name())
	conn.expect("NICK testbot")
	if got := conn.expect("USER"); got != "USER tb 8 * tb" {
		t.Errorf("USER line = %q", got)
	}
	conn.welcome("testbot")
	conn.send(":irc.test 005 testbot NICKLEN=9 CHANTYPES=#&!+ :are supported by this server")
	waitFor(t, c.Registered)

	conn.send("PING :irc.test")
	conn.expect("PONG irc.test")

	waitFor(t, func() bool { v, _ := c.ISupport("NICKLEN"); return v == "9" })
	if c.ServerName() != "irc.test" {
		t.Errorf("server = %q", c.ServerName())
	}

	if err := c.Privmsg("#chan", "hello world"); err != nil {
		t.Fatal(err)
	}
	conn.expect("PRIVMSG #chan :hello world")
}

func TestClientNickFallback(t *testing.T) {
	srv := newFakeServer(t)
	cfg := testConfig(srv.port())
	cfg.AltNicks = []string{"altbot"}
	c, _, _ := startClient(t, cfg, &recorder{})

	conn := srv.accept()
	conn.expect("NICK testbot")
	conn.send(":irc.test 433 * testbot :Nickname is already in use")
	conn.expect("NICK altbot")
	// IRCnet nick delay
	conn.send(":irc.test 437 * altbot :Nick/channel is temporarily unavailable")
	line := conn.expect("NICK ")
	nick := strings.TrimPrefix(line, "NICK ")
	if !strings.HasPrefix(nick, "testbo") || len(nick) != 9 {
		t.Errorf("generated nick %q, want testbo + 3 digits", nick)
	}
	if _, err := strconv.Atoi(nick[6:]); err != nil {
		t.Errorf("generated nick %q has non-digit suffix", nick)
	}
	conn.welcome(nick)
	waitFor(t, c.Registered)
	if c.Nick() != nick {
		t.Errorf("Nick() = %q, want %q", c.Nick(), nick)
	}
}

func TestClientNeverAnswersCTCP(t *testing.T) {
	srv := newFakeServer(t)
	rec := &recorder{}
	c, _, _ := startClient(t, testConfig(srv.port()), rec)

	conn := srv.accept()
	conn.expect("USER")
	conn.welcome("testbot")
	waitFor(t, c.Registered)

	for _, q := range []string{"VERSION", "TIME", "PING 123", "CLIENTINFO", "USERINFO", "SOURCE", "FINGER"} {
		conn.send(":someone!x@y PRIVMSG testbot :\x01" + q + "\x01")
	}
	conn.expectNothing(200 * time.Millisecond)

	// The handler still sees the messages; it is up to it to ignore them.
	waitFor(t, func() bool { rec.mu.Lock(); defer rec.mu.Unlock(); return len(rec.msgs) >= 8 })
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
	srv := newFakeServer(t)
	cfg := testConfig(srv.port())
	c := NewClient(cfg, &recorder{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx, "") }()

	conn := srv.accept()
	conn.expect("USER")
	conn.welcome("testbot")
	waitFor(t, c.Registered)

	cancel()
	if got := conn.expect("QUIT"); got != "QUIT :" {
		t.Errorf("quit line = %q, want empty reason", got)
	}
	conn.conn.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
	}
}

func TestClientReconnects(t *testing.T) {
	srv := newFakeServer(t)
	rec := &recorder{}
	c, _, _ := startClient(t, testConfig(srv.port()), rec)

	conn := srv.accept()
	conn.expect("USER")
	conn.welcome("testbot")
	waitFor(t, c.Registered)
	conn.send("ERROR :Closing Link")
	conn.conn.Close()

	conn2 := srv.accept()
	conn2.expect("NICK testbot")
	conn2.expect("USER")
	conn2.welcome("testbot")
	waitFor(t, c.Registered)

	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.disconnects != 1 {
		t.Errorf("disconnects = %d, want 1", rec.disconnects)
	}
}

func TestClientPingTimeout(t *testing.T) {
	srv := newFakeServer(t)
	cfg := testConfig(srv.port())
	cfg.PingInterval = 100 * time.Millisecond
	cfg.PingTimeout = 100 * time.Millisecond
	c, _, _ := startClient(t, cfg, &recorder{})

	conn := srv.accept()
	conn.expect("USER")
	conn.welcome("testbot")
	waitFor(t, c.Registered)

	// Server goes silent: the client must PING, then give up and reconnect.
	conn.expect("PING keepalive")
	conn2 := srv.accept()
	conn2.expect("NICK testbot")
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
