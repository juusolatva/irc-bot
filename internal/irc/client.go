package irc

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Config holds connection settings for a Client.
type Config struct {
	Host string
	Port int
	TLS  bool
	// TLSSkipVerify accepts any server certificate, e.g. when a round-robin
	// host name leads to servers whose certificates don't all cover it.
	TLSSkipVerify bool
	Password      string // server password (PASS), optional

	Nick     string
	AltNicks []string
	Username string
	Realname string

	ConnectTimeout time.Duration
	PingInterval   time.Duration // idle time after which we PING the server
	PingTimeout    time.Duration // how long to wait for any data after our PING
	ReconnectMin   time.Duration
	ReconnectMax   time.Duration

	FloodBurst    int
	FloodInterval time.Duration

	Logger *slog.Logger
}

func (c *Config) setDefaults() {
	if c.ConnectTimeout <= 0 {
		c.ConnectTimeout = 30 * time.Second
	}
	if c.PingInterval <= 0 {
		c.PingInterval = 2 * time.Minute
	}
	if c.PingTimeout <= 0 {
		c.PingTimeout = time.Minute
	}
	if c.ReconnectMin <= 0 {
		c.ReconnectMin = 15 * time.Second
	}
	if c.ReconnectMax < c.ReconnectMin {
		c.ReconnectMax = max(10*time.Minute, c.ReconnectMin)
	}
	if c.FloodBurst <= 0 {
		c.FloodBurst = 4
	}
	if c.FloodInterval <= 0 {
		c.FloodInterval = 2 * time.Second
	}
	if c.Logger == nil {
		c.Logger = slog.Default()
	}
}

// Handler receives events from a Client. Methods are called from the
// connection's read goroutine, one at a time, and must not block for long:
// slow work (such as calling a language model) belongs in its own goroutine.
type Handler interface {
	HandleMessage(c *Client, m *Message)
	HandleDisconnect(c *Client, err error)
}

// ErrNotConnected is returned when sending while there is no registered
// connection.
var ErrNotConnected = errors.New("not connected to IRC")

// ErrQueueFull is returned when the outgoing queue is full.
var ErrQueueFull = errors.New("outgoing queue full")

const (
	sendQueueSize = 64
	readBufSize   = 16 * 1024 // tags may make lines longer than 512 bytes
	writeTimeout  = 30 * time.Second
	quitGrace     = 2 * time.Second
)

// Client is a single IRC connection that reconnects automatically.
type Client struct {
	cfg     Config
	handler Handler
	log     *slog.Logger
	limiter *Limiter

	wmu        sync.Mutex // serialises writes to conn
	mu         sync.Mutex // protects the fields below
	conn       net.Conn
	sendq      chan string
	nick       string
	registered bool
	server     string
	isupport   map[string]string
	nickTry    int
	umodes     map[byte]bool // our user modes as the server reports them

	lastRead    atomic.Int64 // unix nanos of the last received line
	pingPending atomic.Bool
}

// NewClient creates a client. Call Run to connect.
func NewClient(cfg Config, h Handler) *Client {
	cfg.setDefaults()
	return &Client{
		cfg:     cfg,
		handler: h,
		log:     cfg.Logger,
		limiter: NewLimiter(cfg.FloodBurst, cfg.FloodInterval),
	}
}

// Nick returns the nick currently in use.
func (c *Client) Nick() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.nick
}

// Registered reports whether the connection is registered with the server.
func (c *Client) Registered() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.registered
}

// ServerName returns the server name announced at registration.
func (c *Client) ServerName() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.server
}

// ISupport returns an RPL_ISUPPORT (005) value, e.g. ISupport("NICKLEN").
func (c *Client) ISupport(key string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.isupport[key]
	return v, ok
}

// IsMe reports whether nick is the client's current nick.
func (c *Client) IsMe(nick string) bool {
	return EqualFold(nick, c.Nick())
}

// Send queues a message for sending, subject to flood control.
func (c *Client) Send(m *Message) error {
	line, err := m.Encode()
	if err != nil {
		return err
	}
	c.mu.Lock()
	q, ok := c.sendq, c.registered
	c.mu.Unlock()
	if !ok || q == nil {
		return ErrNotConnected
	}
	select {
	case q <- line:
		return nil
	default:
		return ErrQueueFull
	}
}

// Privmsg queues a PRIVMSG. The text must fit in a single line; use
// SplitText to break long text first.
func (c *Client) Privmsg(target, text string) error {
	return c.Send(NewMessage("PRIVMSG", target, text))
}

// Run connects and keeps the connection alive until ctx is cancelled. On
// cancellation it sends QUIT with quitMessage (which may be empty) and returns
// ctx.Err().
func (c *Client) Run(ctx context.Context, quitMessage string) error {
	attempt := 0
	for {
		registered, err := c.session(ctx, quitMessage)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if registered {
			attempt = 0
		}
		delay := backoff(attempt, c.cfg.ReconnectMin, c.cfg.ReconnectMax)
		attempt++
		c.log.Warn("disconnected", "err", err, "reconnect_in", delay.Round(time.Second))

		t := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
}

// backoff returns an exponential delay with ±20% jitter.
func backoff(attempt int, lo, hi time.Duration) time.Duration {
	d := lo
	for i := 0; i < attempt && d < hi; i++ {
		d *= 2
	}
	d = min(d, hi)
	jitter := 0.8 + 0.4*rand.Float64()
	return time.Duration(float64(d) * jitter)
}

func (c *Client) dial(ctx context.Context) (net.Conn, error) {
	addr := net.JoinHostPort(c.cfg.Host, fmt.Sprint(c.cfg.Port))
	d := net.Dialer{Timeout: c.cfg.ConnectTimeout}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	if !c.cfg.TLS {
		return conn, nil
	}
	tc := tls.Client(conn, &tls.Config{
		ServerName:         c.cfg.Host,
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: c.cfg.TLSSkipVerify,
	})
	hctx, cancel := context.WithTimeout(ctx, c.cfg.ConnectTimeout)
	defer cancel()
	if err := tc.HandshakeContext(hctx); err != nil {
		conn.Close()
		return nil, fmt.Errorf("TLS handshake: %w", err)
	}
	return tc, nil
}

// session runs one connection until it ends. It reports whether registration
// succeeded so the caller can reset the reconnect backoff.
func (c *Client) session(ctx context.Context, quitMessage string) (registered bool, err error) {
	c.log.Info("connecting", "host", c.cfg.Host, "port", c.cfg.Port, "tls", c.cfg.TLS)
	conn, err := c.dial(ctx)
	if err != nil {
		return false, err
	}

	sctx, cancel := context.WithCancel(ctx)
	sendq := make(chan string, sendQueueSize)
	c.mu.Lock()
	c.conn = conn
	c.sendq = sendq
	c.nick = c.cfg.Nick
	c.nickTry = 0
	c.registered = false
	c.server = ""
	c.isupport = make(map[string]string)
	c.umodes = make(map[byte]bool)
	c.mu.Unlock()
	c.lastRead.Store(time.Now().UnixNano())
	c.pingPending.Store(false)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); c.writeLoop(sctx, sendq) }()
	go func() { defer wg.Done(); c.keepalive(sctx, conn) }()

	// On shutdown, say goodbye and give the server a moment to close.
	stop := context.AfterFunc(ctx, func() {
		_ = c.writeNow(NewMessage("QUIT", quitMessage))
		_ = conn.SetReadDeadline(time.Now().Add(quitGrace))
	})

	err = c.register()
	if err == nil {
		err = c.readLoop(conn)
	}

	stop()
	cancel()
	conn.Close()
	wg.Wait()

	c.mu.Lock()
	registered = c.registered
	c.conn = nil
	c.sendq = nil
	c.registered = false
	c.umodes = make(map[byte]bool)
	c.mu.Unlock()

	if c.handler != nil {
		c.handler.HandleDisconnect(c, err)
	}
	return registered, err
}

func (c *Client) register() error {
	if c.cfg.Password != "" {
		if err := c.writePassword(); err != nil {
			return err
		}
	}
	if err := c.writeNow(NewMessage("NICK", c.cfg.Nick)); err != nil {
		return err
	}
	// RFC 2812 USER: mode 8 requests user mode +i (invisible).
	return c.writeNow(NewMessage("USER", c.cfg.Username, "8", "*", c.cfg.Realname))
}

func (c *Client) readLoop(conn net.Conn) error {
	r := bufio.NewReaderSize(conn, readBufSize)
	for {
		raw, err := c.readLine(r)
		if err != nil {
			return err
		}
		c.lastRead.Store(time.Now().UnixNano())
		c.pingPending.Store(false)

		line := DecodeLine(raw)
		m, perr := Parse(line)
		if perr != nil {
			continue
		}
		c.log.Debug("<<", "line", strings.TrimRight(line, "\r\n"))
		if err := c.handleInternal(m); err != nil {
			return err
		}
		if c.handler != nil {
			c.handler.HandleMessage(c, m)
		}
	}
}

// readLine returns the next line from the server, skipping lines too long
// for the read buffer. The slice is valid until the next read.
func (c *Client) readLine(r *bufio.Reader) ([]byte, error) {
	for {
		raw, err := r.ReadSlice('\n')
		if !errors.Is(err, bufio.ErrBufferFull) {
			return raw, err
		}
		c.log.Warn("discarding overlong line from server")
		for errors.Is(err, bufio.ErrBufferFull) {
			_, err = r.ReadSlice('\n')
		}
		if err != nil {
			return nil, err
		}
	}
}

// handleInternal deals with protocol housekeeping before handlers see the
// message.
func (c *Client) handleInternal(m *Message) error {
	switch m.Command {
	case "PING":
		return c.writeNow(&Message{Command: "PONG", Params: m.Params})
	case "001": // RPL_WELCOME
		return c.handleWelcome(m)
	case "221": // RPL_UMODEIS: <nick> <modes>
		c.handleUserModeIs(m)
	case "MODE":
		return c.handleMode(m)
	case "005": // RPL_ISUPPORT
		c.handleISupport(m)
	case "NICK":
		if c.IsMe(m.Source().Nick) {
			c.mu.Lock()
			c.nick = m.Param(0)
			c.mu.Unlock()
		}
	case "432", "433", "436", "437": // nick unusable
		return c.handleNickUnusable(m)
	case "ERROR":
		c.log.Warn("server closed connection", "reason", m.Trailing())
	}
	return nil
}

func (c *Client) handleWelcome(m *Message) error {
	c.mu.Lock()
	c.registered = true
	c.nick = m.Param(0)
	c.server = m.Prefix
	c.mu.Unlock()
	c.log.Info("registered", "server", m.Prefix)
	return c.requestInvisible()
}

// handleUserModeIs handles RPL_UMODEIS, the reply to a user mode query,
// which lists all of the bot's user modes.
func (c *Client) handleUserModeIs(m *Message) {
	c.mu.Lock()
	c.umodes = make(map[byte]bool)
	c.mu.Unlock()
	c.applyUserModes(m.Param(1))
	if !c.Invisible() {
		c.log.Error("server reports user mode without +i; the bot is visible to wildcard WHOIS and WHO",
			"modes", m.Param(1))
	}
}

// handleMode tracks changes to the bot's own user modes and sets +i again
// if it is removed. Channel mode changes are left to handlers.
func (c *Client) handleMode(m *Message) error {
	if !c.IsMe(m.Param(0)) {
		return nil
	}
	was := c.Invisible()
	c.applyUserModes(m.Param(1))
	if was && !c.Invisible() {
		c.log.Warn("user mode +i was removed, setting it again")
		// If this can't be queued, the session ends; the reconnect
		// registers with +i again.
		return c.Send(NewMessage("MODE", c.Nick(), "+i"))
	}
	return nil
}

// handleISupport records the server's RPL_ISUPPORT tokens.
// Params: <nick> <token>... :are supported by this server
func (c *Client) handleISupport(m *Message) {
	if len(m.Params) < 3 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, p := range m.Params[1 : len(m.Params)-1] {
		k, v, _ := strings.Cut(p, "=")
		c.isupport[strings.ToUpper(k)] = v
		if strings.EqualFold(k, "NICKLEN") {
			c.checkNickLen(v)
		}
	}
}

// checkNickLen warns if the configured nick is longer than the server's
// NICKLEN.
func (c *Client) checkNickLen(v string) {
	if n, err := strconv.Atoi(v); err == nil && len(c.cfg.Nick) > n {
		c.log.Warn("the configured nick is longer than this server allows; it may be cut short or refused",
			"nicklen", n, "length", len(c.cfg.Nick))
	}
}

// handleNickUnusable tries the next nick when the server refuses one
// during registration.
func (c *Client) handleNickUnusable(m *Message) error {
	if c.Registered() {
		return nil
	}
	next := c.nextNick()
	c.log.Info("nick unavailable, trying another", "code", m.Command)
	c.mu.Lock()
	c.nick = next
	c.mu.Unlock()
	return c.writeNow(NewMessage("NICK", next))
}

// requestInvisible asks for user mode +i and then queries the user modes.
// The server handles commands in order, so the RPL_UMODEIS reply shows
// whether +i took effect, even when USER already set it and the MODE
// change produced no echo.
func (c *Client) requestInvisible() error {
	nick := c.Nick()
	if err := c.Send(NewMessage("MODE", nick, "+i")); err != nil {
		return err
	}
	return c.Send(NewMessage("MODE", nick))
}

// applyUserModes applies a mode string such as "+i", "+iw" or "-w+i".
func (c *Client) applyUserModes(modes string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	add := true
	for i := 0; i < len(modes); i++ {
		switch ch := modes[i]; ch {
		case '+':
			add = true
		case '-':
			add = false
		default:
			if add {
				c.umodes[ch] = true
			} else {
				delete(c.umodes, ch)
			}
		}
	}
}

// Invisible reports whether the server has confirmed user mode +i on the
// current connection. Invisible users are hidden from wildcard WHOIS and
// WHO for anyone who doesn't share a channel with them.
func (c *Client) Invisible() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.umodes['i']
}

// nextNick returns the next nick to try during registration: configured
// alternatives first, then the main nick with random digits, kept within 9
// characters: the server's NICKLEN isn't known before registration, and 9 is
// the RFC minimum every server accepts (IRCnet allows 15).
func (c *Client) nextNick() string {
	c.mu.Lock()
	i := c.nickTry
	c.nickTry++
	c.mu.Unlock()
	if i < len(c.cfg.AltNicks) {
		return c.cfg.AltNicks[i]
	}
	base := c.cfg.Nick
	if len(base) > 6 {
		base = base[:6]
	}
	return fmt.Sprintf("%s%03d", base, rand.IntN(1000))
}

func (c *Client) writeLoop(ctx context.Context, q <-chan string) {
	for {
		select {
		case <-ctx.Done():
			return
		case line := <-q:
			if err := c.limiter.Wait(ctx); err != nil {
				return
			}
			if err := c.writeLine(line); err != nil {
				c.log.Warn("write failed", "err", err)
				return
			}
		}
	}
}

// keepalive pings the server when the connection has been idle and closes it
// if nothing arrives within PingTimeout.
func (c *Client) keepalive(ctx context.Context, conn net.Conn) {
	tick := min(c.cfg.PingInterval, c.cfg.PingTimeout) / 4
	t := time.NewTicker(max(tick, 10*time.Millisecond))
	defer t.Stop()
	var pingSent time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		idle := time.Since(time.Unix(0, c.lastRead.Load()))
		if !c.pingPending.Load() {
			if idle >= c.cfg.PingInterval {
				c.pingPending.Store(true)
				pingSent = time.Now()
				_ = c.writeNow(NewMessage("PING", "keepalive"))
			}
			continue
		}
		if time.Since(pingSent) >= c.cfg.PingTimeout {
			c.log.Warn("ping timeout")
			conn.Close()
			return
		}
	}
}

// writeNow sends a line immediately, bypassing the queue and flood control.
// Only used for protocol housekeeping (registration, PONG, QUIT).
func (c *Client) writeNow(m *Message) error {
	line, err := m.Encode()
	if err != nil {
		return err
	}
	return c.writeLine(line)
}

// writePassword sends PASS with the server password. Unlike writeNow it
// logs only a fixed placeholder, so the password never reaches the log, not
// even at debug level.
func (c *Client) writePassword() error {
	line, err := NewMessage("PASS", c.cfg.Password).Encode()
	if err != nil {
		return err
	}
	c.log.Debug(">>", "line", "PASS <redacted>")
	return c.writeConn(line)
}

// writeLine logs line at debug level and sends it. A PASS line is logged
// redacted, in case one is ever queued with Send instead of writePassword.
func (c *Client) writeLine(line string) error {
	if m, err := Parse(line); err == nil && m.Command == "PASS" {
		c.log.Debug(">>", "line", "PASS <redacted>")
	} else {
		c.log.Debug(">>", "line", line)
	}
	return c.writeConn(line)
}

// writeConn sends line without logging it.
func (c *Client) writeConn(line string) error {
	c.mu.Lock()
	conn := c.conn
	c.mu.Unlock()
	if conn == nil {
		return ErrNotConnected
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_ = conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	_, err := conn.Write([]byte(line + "\r\n"))
	return err
}
