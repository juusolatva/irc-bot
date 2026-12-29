// Package bot connects the IRC client to channel handlers. It joins the
// configured channel, tracks its members (for nick filtering), hides sender
// identities from handlers, and sends replies through the privacy filter.
package bot

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"os"
	"os/user"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"ircbot/internal/config"
	"ircbot/internal/irc"
	"ircbot/internal/privacy"
)

const (
	eventQueueSize = 256
	// prefixReserve is room left in each line for the "nick!user@host"
	// prefix the server adds when relaying our message to others.
	prefixReserve = 100
	// channelIDLen is the length of the ID IRCnet puts after the "!" of a
	// "!" channel: "!kahvi" is really "!ABCDEkahvi".
	channelIDLen = 5
)

// Bot is the IRC bot. Create it with New and start it with Run.
type Bot struct {
	cfg      *config.Config
	log      *slog.Logger
	client   *irc.Client
	scrubber *privacy.Scrubber
	handlers []Handler
	events   chan Event
	started  time.Time

	listenOnly atomic.Bool
	sent       atomic.Int64
	filtered   atomic.Int64
	dropped    atomic.Int64

	mu          sync.Mutex
	stopped     bool // shutting down; no more rejoins
	joined      bool
	joinPending bool // join once the server confirms user mode +i
	// fullChannel is the channel's name as the server reports it in our own
	// JOIN ("" until then). For "!" channels it includes the ID, which the
	// configured "!name" or "!!name" lacks.
	fullChannel string
	anonymous   bool
	members     map[string]string // folded nick -> nick
	recent      map[string]recentNick
	namesDone   bool // the member list is complete since our JOIN
	now         func() time.Time
	rejoinTimer *time.Timer
	lastEvent   time.Time
}

// New creates a bot. Handlers receive channel events in the order given.
func New(cfg *config.Config, log *slog.Logger, handlers ...Handler) *Bot {
	b := &Bot{
		cfg:      cfg,
		log:      log,
		scrubber: privacy.NewScrubber(cfg.Privacy.MemberNickPolicy, cfg.Privacy.MinNickLength),
		handlers: handlers,
		events:   make(chan Event, eventQueueSize),
		members:  make(map[string]string),
		recent:   make(map[string]recentNick),
		now:      time.Now,
	}
	b.listenOnly.Store(cfg.Bot.ListenOnly)
	b.client = irc.NewClient(irc.Config{
		Host:           cfg.Server.Host,
		Port:           cfg.Server.Port,
		TLS:            cfg.Server.TLS,
		TLSSkipVerify:  !cfg.Server.TLSVerify,
		Password:       cfg.Server.Password,
		Nick:           cfg.Identity.Nick,
		AltNicks:       cfg.Identity.AltNicks,
		Username:       cfg.Identity.Username,
		Realname:       cfg.Identity.Realname,
		ConnectTimeout: cfg.Server.ConnectTimeout,
		PingInterval:   cfg.Server.PingInterval,
		PingTimeout:    cfg.Server.PingTimeout,
		ReconnectMin:   cfg.Server.ReconnectMin,
		ReconnectMax:   cfg.Server.ReconnectMax,
		FloodBurst:     cfg.Flood.Burst,
		FloodInterval:  cfg.Flood.Interval,
		Logger:         log.With("component", "irc"),
	}, b)
	b.initIdentityTerms()
	return b
}

// initIdentityTerms registers everything the bot must never say.
func (b *Bot) initIdentityTerms() {
	id := b.cfg.Identity
	b.scrubber.SetIdentity(privacy.KindConfigNick, append([]string{id.Nick}, id.AltNicks...)...)
	b.scrubber.SetIdentity("config-user", nonDefault(id.Username, config.Default().Identity.Username))
	b.scrubber.SetIdentity("config-realname", nonDefault(id.Realname, config.Default().Identity.Realname))
	b.scrubber.SetIdentity("config-server", b.cfg.Server.Host)
	b.scrubber.SetIdentity("extra", b.cfg.Privacy.ExtraTerms...)

	if b.cfg.Privacy.ProtectSystemIdentity {
		var terms []string
		if h, err := os.Hostname(); err == nil {
			short, _, _ := strings.Cut(h, ".")
			terms = append(terms, h, short)
		}
		if u, err := user.Current(); err == nil {
			terms = append(terms, u.Username)
		}
		b.scrubber.SetIdentity("system", terms...)
	}
}

// nonDefault returns v unless it equals the generic default, which is not
// identifying and would only cause false positives ("irc" is a common word).
func nonDefault(v, def string) string {
	if strings.TrimPrefix(v, "~") == def {
		return ""
	}
	return v
}

// Run connects and serves until ctx is cancelled.
func (b *Bot) Run(ctx context.Context) error {
	b.mu.Lock()
	b.started = time.Now()
	b.mu.Unlock()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		b.dispatch(ctx)
	}()

	// No rejoins once shutdown starts, even while the client is still
	// sending QUIT.
	cancelStop := context.AfterFunc(ctx, b.stopRejoins)
	err := b.client.Run(ctx, b.cfg.Bot.QuitMessage)
	cancelStop()
	b.stopRejoins()

	wg.Wait()
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

// stopRejoins cancels a pending rejoin and prevents new ones.
func (b *Bot) stopRejoins() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.stopped = true
	if b.rejoinTimer != nil {
		b.rejoinTimer.Stop()
	}
}

func (b *Bot) dispatch(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-b.events:
			for _, h := range b.handlers {
				h.HandleEvent(ctx, ev, b)
			}
		}
	}
}

func (b *Bot) emit(kind EventKind, text string) {
	ev := Event{Kind: kind, Text: text, Time: time.Now()}
	select {
	case b.events <- ev:
	default:
		b.dropped.Add(1)
		b.log.Warn("event queue full, dropping event", "kind", kind)
	}
}

// SetListenOnly turns listen-only mode on or off at runtime.
func (b *Bot) SetListenOnly(on bool) {
	b.listenOnly.Store(on)
	b.log.Info("listen-only mode changed", "listen_only", on)
}

// ListenOnly reports whether listen-only mode is on.
func (b *Bot) ListenOnly() bool { return b.listenOnly.Load() }

// Say sends text to the channel through the privacy filter. See Responder.
func (b *Bot) Say(text string) (string, error) {
	b.mu.Lock()
	joined := b.joined
	nicks := b.knownNicks()
	b.mu.Unlock()

	res := b.scrubber.Clean(text, nicks)
	if res.Dropped {
		b.filtered.Add(1)
		b.log.Warn("reply dropped by privacy filter", "reason", res.Reason)
		// The text may contain the very term that was filtered; only log it at
		// debug level, for tuning. Logs stay local.
		b.log.Debug("dropped reply text", "text", text)
		return "", ErrFiltered
	}
	if res.Reason != "" {
		b.log.Info("reply modified by privacy filter", "reason", res.Reason)
	}

	channel := b.channelName()
	maxBytes := irc.MaxLineBytes - 2 - len("PRIVMSG "+channel+" :") - prefixReserve
	chunks := irc.SplitText(res.Text, maxBytes)
	if len(chunks) > b.cfg.Bot.MaxLines {
		b.log.Info("reply truncated", "lines", len(chunks), "max_lines", b.cfg.Bot.MaxLines)
		chunks = chunks[:b.cfg.Bot.MaxLines]
	}
	out := strings.Join(chunks, " ")

	if b.listenOnly.Load() {
		b.log.Info("listen-only, would say", "text", out)
		return out, ErrListenOnly
	}
	if !joined {
		return "", ErrNotJoined
	}
	for _, c := range chunks {
		if err := b.client.Privmsg(channel, c); err != nil {
			return "", err
		}
	}
	b.sent.Add(1)
	b.emit(EventOwn, out)
	return out, nil
}

// Status is a snapshot of the bot's state for the control interface.
type Status struct {
	Connected     bool      `json:"connected"`
	Nick          string    `json:"nick"`
	Server        string    `json:"server"`
	Channel       string    `json:"channel"`
	Joined        bool      `json:"joined"`
	Anonymous     bool      `json:"anonymous_channel"`
	Members       int       `json:"members_known"`
	ListenOnly    bool      `json:"listen_only"`
	Sent          int64     `json:"messages_sent"`
	Filtered      int64     `json:"messages_filtered"`
	DroppedEvents int64     `json:"events_dropped"`
	Started       time.Time `json:"started"`
	LastActivity  time.Time `json:"last_channel_activity,omitzero"`
}

// Status returns the current state.
func (b *Bot) Status() Status {
	b.mu.Lock()
	defer b.mu.Unlock()
	return Status{
		Connected:     b.client.Registered(),
		Nick:          b.client.Nick(),
		Server:        b.client.ServerName(),
		Channel:       cmp.Or(b.fullChannel, b.cfg.Channel.Name),
		Joined:        b.joined,
		Anonymous:     b.anonymous,
		Members:       len(b.members),
		ListenOnly:    b.listenOnly.Load(),
		Sent:          b.sent.Load(),
		Filtered:      b.filtered.Load(),
		DroppedEvents: b.dropped.Load(),
		Started:       b.started,
		LastActivity:  b.lastEvent,
	}
}

// HandleDisconnect implements irc.Handler.
func (b *Bot) HandleDisconnect(_ *irc.Client, _ error) {
	b.mu.Lock()
	wasJoined := b.joined
	b.joined = false
	b.joinPending = false
	b.clearMembers()
	if b.rejoinTimer != nil {
		b.rejoinTimer.Stop()
		b.rejoinTimer = nil
	}
	b.mu.Unlock()
	if wasJoined {
		b.emit(EventLeft, "")
	}
}

// HandleMessage implements irc.Handler.
func (b *Bot) HandleMessage(c *irc.Client, m *irc.Message) {
	src := m.Source()
	switch m.Command {
	case "001":
		b.onWelcome(c, m)
	case "MODE", "221": // user mode change or RPL_UMODEIS
		b.joinIfInvisible(c)
	case "JOIN":
		b.onJoin(c, src, m.Param(0))
	case "PART":
		b.onLeave(c, src.Nick, m.Param(0), false)
	case "KICK":
		b.onLeave(c, m.Param(1), m.Param(0), true)
	case "QUIT":
		b.removeMember(src.Nick)
	case "NICK":
		b.onNick(c, src.Nick, m.Param(0))
	case "353": // RPL_NAMREPLY: <me> <type> <channel> :<names>
		b.onNames(c, m.Param(2), m.Trailing())
	case "366": // RPL_ENDOFNAMES: we are on the channel
		if b.isOurChannel(m.Param(1)) {
			b.mu.Lock()
			b.namesDone = true
			b.mu.Unlock()
			b.markJoined()
		}
	case "403", "405", "437", "471", "473", "474", "475", "476", "477":
		if b.isOurChannel(m.Param(1)) {
			b.log.Warn("cannot join channel", "code", m.Command, "reason", m.Trailing(),
				"retry_in", b.cfg.Channel.RejoinDelay)
			if m.Command == "403" { // no such channel: the "!" channel ID is gone
				b.mu.Lock()
				b.fullChannel = ""
				b.mu.Unlock()
			}
			b.scheduleRejoin()
		}
	case "PRIVMSG":
		b.onPrivmsg(c, src, m.Param(0), m.Trailing())
	case "NOTICE":
		// Never reply to notices; nothing to do.
	}
}

func (b *Bot) onWelcome(c *irc.Client, m *irc.Message) {
	b.scrubber.SetIdentity(privacy.KindNick, c.Nick())
	b.scrubber.SetIdentity("server", m.Prefix)
	// "Welcome to the Internet Relay Network nick!user@host" reveals how the
	// server sees us; never repeat any of it.
	if fields := strings.Fields(m.Trailing()); len(fields) > 0 {
		if s := irc.ParseSource(fields[len(fields)-1]); s.Host != "" {
			b.scrubber.SetIdentity("welcome-host", nonDefault(s.User, config.Default().Identity.Username), s.Host)
		}
	}
	// The client has requested user mode +i. Wait for the server to confirm
	// it before joining, so the bot is never on the channel while visible to
	// wildcard WHOIS and WHO.
	b.log.Info("waiting for the server to confirm user mode +i before joining")
	b.mu.Lock()
	b.joinPending = true
	b.mu.Unlock()
	b.joinIfInvisible(c)
}

// joinIfInvisible joins the channel if a join is waiting and the server has
// confirmed user mode +i.
func (b *Bot) joinIfInvisible(c *irc.Client) {
	if !c.Invisible() {
		return
	}
	b.mu.Lock()
	pending := b.joinPending
	b.joinPending = false
	b.mu.Unlock()
	if pending {
		b.join()
	}
}

// join joins the channel by its full name if it is known: rejoining a "!"
// channel configured as "!!name" must not create another one.
func (b *Bot) join() {
	name := b.channelName()
	params := []string{name}
	if b.cfg.Channel.Key != "" {
		params = append(params, b.cfg.Channel.Key)
	}
	b.log.Info("joining channel", "channel", name)
	if err := b.client.Send(irc.NewMessage("JOIN", params...)); err != nil {
		b.log.Warn("join failed", "err", err)
	}
}

func (b *Bot) scheduleRejoin() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.rejoinTimer != nil || b.stopped {
		return
	}
	b.rejoinTimer = time.AfterFunc(b.cfg.Channel.RejoinDelay, func() {
		b.mu.Lock()
		b.rejoinTimer = nil
		joined := b.joined
		b.mu.Unlock()
		if joined || !b.client.Registered() {
			return
		}
		if b.client.Invisible() {
			b.join()
			return
		}
		// +i was removed and the client is setting it again; join when the
		// server confirms it.
		b.mu.Lock()
		b.joinPending = true
		b.mu.Unlock()
		b.joinIfInvisible(b.client)
	})
}

// channelName is the channel's name to use on the wire.
func (b *Bot) channelName() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return cmp.Or(b.fullChannel, b.cfg.Channel.Name)
}

// isOurChannel reports whether name is the bot's channel: the full name
// once known, else anything the configured name may turn into.
func (b *Bot) isOurChannel(name string) bool {
	b.mu.Lock()
	full := b.fullChannel
	b.mu.Unlock()
	if full != "" {
		return irc.EqualFold(name, full)
	}
	return matchesConfigured(name, b.cfg.Channel.Name)
}

// matchesConfigured reports whether the server's channel name is the
// configured one. On IRCnet, "!name" joins and "!!name" creates a channel
// the server calls "!" + 5-character ID + "name".
func matchesConfigured(name, configured string) bool {
	if irc.EqualFold(name, configured) {
		return true
	}
	if !strings.HasPrefix(configured, "!") || !strings.HasPrefix(name, "!") || len(name) <= 1+channelIDLen {
		return false
	}
	short := strings.TrimPrefix(configured[1:], "!")
	return irc.EqualFold(name[1+channelIDLen:], short)
}

func (b *Bot) markJoined() {
	b.mu.Lock()
	was := b.joined
	b.joined = true
	b.mu.Unlock()
	if !was {
		b.log.Info("joined channel", "channel", b.channelName())
		b.emit(EventJoined, "")
	}
}

func (b *Bot) onJoin(c *irc.Client, src irc.Source, channel string) {
	if !b.isOurChannel(channel) {
		return
	}
	if c.IsMe(src.Nick) {
		b.mu.Lock()
		if b.fullChannel != channel && !irc.EqualFold(channel, b.cfg.Channel.Name) {
			b.log.Info("channel's full name", "configured", b.cfg.Channel.Name, "full", channel)
		}
		b.fullChannel = channel
		b.mu.Unlock()
		// Our own JOIN shows how others see us on non-anonymous channels.
		b.scrubber.SetIdentity("join-host", nonDefault(src.User, config.Default().Identity.Username), src.Host)
		b.mu.Lock()
		b.clearMembers()
		b.mu.Unlock()
		b.markJoined()
		return
	}
	b.addMember(src.Nick)
}

func (b *Bot) onLeave(c *irc.Client, nick, channel string, kicked bool) {
	if !b.isOurChannel(channel) {
		return
	}
	if !c.IsMe(nick) {
		b.removeMember(nick)
		return
	}
	b.mu.Lock()
	b.joined = false
	b.clearMembers()
	b.mu.Unlock()
	b.emit(EventLeft, "")
	if kicked {
		b.log.Warn("kicked from channel", "rejoin_in", b.cfg.Channel.RejoinDelay)
		b.scheduleRejoin()
	} else {
		b.log.Info("left channel")
	}
}

func (b *Bot) onNick(c *irc.Client, oldNick, newNick string) {
	// The client has already updated its own nick when this runs.
	if c.IsMe(newNick) {
		b.scrubber.SetIdentity(privacy.KindNick, newNick)
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.members[irc.FoldCase(oldNick)]; ok {
		delete(b.members, irc.FoldCase(oldNick))
		b.remember(oldNick)
		b.members[irc.FoldCase(newNick)] = newNick
	}
}

func (b *Bot) onNames(c *irc.Client, channel, names string) {
	if !b.isOurChannel(channel) {
		return
	}
	for _, n := range strings.Fields(names) {
		n = strings.TrimLeft(n, "@+%&~")
		if !c.IsMe(n) {
			b.addMember(n)
		}
	}
}

// isAnonymousSource reports whether a message comes through an IRCnet
// anonymous (+a) channel, where every sender is "anonymous!anonymous@anonymous.".
// The host matters: anyone can choose that nick and username.
func isAnonymousSource(s irc.Source) bool {
	return strings.EqualFold(s.String(), "anonymous!anonymous@anonymous.")
}

func (b *Bot) onPrivmsg(c *irc.Client, src irc.Source, target, text string) {
	if !b.isOurChannel(target) {
		if c.IsMe(target) {
			// Answering private messages could link the nick to the channel
			// persona, so they are always ignored.
			b.log.Info("ignored private message")
		}
		return
	}

	kind := EventMessage
	if strings.HasPrefix(text, "\x01") {
		inner := strings.Trim(text, "\x01")
		if !strings.HasPrefix(inner, "ACTION ") {
			return // CTCP request to the channel: ignore
		}
		kind = EventAction
		text = strings.TrimPrefix(inner, "ACTION ")
	}

	nicks, ready := b.noteSender(c, src)
	if !ready {
		b.log.Debug("ignored message received before the member list")
		return
	}
	if text = b.scrubber.Redact(text, nicks); text == "" {
		return
	}
	b.emit(kind, text)
}

// noteSender records that src wrote on the channel. It returns the nicks to
// remove from the message, and whether they are known well enough to handle
// it: until the member list is complete, a message may contain a nick the
// filter doesn't know yet. Anonymous channels don't list members.
func (b *Bot) noteSender(c *irc.Client, src irc.Source) (nicks []string, ready bool) {
	anonymous := isAnonymousSource(src)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lastEvent = time.Now()
	if anonymous && !b.anonymous {
		b.anonymous = true
		b.log.Info("channel is anonymous (+a)")
	}
	if !c.IsMe(src.Nick) {
		b.remember(src.Nick) // may not be a known member
	}
	return b.knownNicks(), b.namesDone || anonymous
}
