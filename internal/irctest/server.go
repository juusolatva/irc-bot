// Package irctest provides a scripted fake IRC server for tests.
package irctest

import (
	"bufio"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

// Timeout is how long Expect and Accept wait before failing the test.
const Timeout = 5 * time.Second

// Server accepts client connections on a random local port.
type Server struct {
	t     testing.TB
	ln    net.Listener
	conns chan *Conn
}

// Conn is one accepted client connection.
type Conn struct {
	t   testing.TB
	Raw net.Conn
	r   *bufio.Reader
}

// NewServer starts a server that is closed when the test ends.
func NewServer(t testing.TB) *Server {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{t: t, ln: ln, conns: make(chan *Conn, 4)}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			s.conns <- &Conn{t: t, Raw: c, r: bufio.NewReader(c)}
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return s
}

// Port returns the listening port.
func (s *Server) Port() int { return s.ln.Addr().(*net.TCPAddr).Port }

// Accept waits for the next client connection.
func (s *Server) Accept() *Conn {
	s.t.Helper()
	select {
	case c := <-s.conns:
		s.t.Cleanup(func() { c.Raw.Close() })
		return c
	case <-time.After(Timeout):
		s.t.Fatal("client did not connect")
		return nil
	}
}

// Expect reads lines until one starts with prefix, and returns it.
func (c *Conn) Expect(prefix string) string {
	c.t.Helper()
	_ = c.Raw.SetReadDeadline(time.Now().Add(Timeout))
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

// ExpectNothing fails the test if the client sends anything within d.
func (c *Conn) ExpectNothing(d time.Duration) {
	c.t.Helper()
	_ = c.Raw.SetReadDeadline(time.Now().Add(d))
	line, err := c.r.ReadString('\n')
	if err == nil {
		c.t.Fatalf("unexpected line from client: %q", strings.TrimRight(line, "\r\n"))
	}
}

// Send writes raw lines to the client, adding CRLF.
func (c *Conn) Send(lines ...string) {
	c.t.Helper()
	for _, l := range lines {
		if _, err := io.WriteString(c.Raw, l+"\r\n"); err != nil {
			c.t.Fatal(err)
		}
	}
}

// Welcome completes registration for nick. The welcome text includes a
// user@host, as IRCnet servers send it.
func (c *Conn) Welcome(nick string) {
	c.Send(":irc.test 001 " + nick + " :Welcome to the Internet Relay Network " + nick + "!~tbuser@dsl-10-1-2-3.example-isp.test")
}

// ConfirmInvisible reads the client's request for user mode +i and its
// user mode query, and answers that +i is set.
func (c *Conn) ConfirmInvisible(nick string) {
	c.t.Helper()
	c.ExpectExact("MODE " + nick + " +i")
	c.ExpectExact("MODE " + nick)
	c.Send(":irc.test 221 " + nick + " +i")
}

// ExpectExact reads the next line and fails unless it equals want.
func (c *Conn) ExpectExact(want string) {
	c.t.Helper()
	_ = c.Raw.SetReadDeadline(time.Now().Add(Timeout))
	line, err := c.r.ReadString('\n')
	if err != nil {
		c.t.Fatalf("waiting for %q: %v", want, err)
	}
	if got := strings.TrimRight(line, "\r\n"); got != want {
		c.t.Fatalf("got line %q, want %q", got, want)
	}
}

// WaitFor polls cond until it is true or the timeout expires.
func WaitFor(t testing.TB, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(Timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
