// Package config loads the bot configuration from a TOML file.
package config

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"ircbot/internal/irc"
	"ircbot/internal/privacy"
)

// Environment variables that override secrets from the config file, so they
// do not need to be stored on disk.
const (
	EnvServerPass = "IRCBOT_SERVER_PASSWORD"
	EnvChannelKey = "IRCBOT_CHANNEL_KEY"
)

type Config struct {
	Server   Server   `toml:"server"`
	Identity Identity `toml:"identity"`
	Channel  Channel  `toml:"channel"`
	Bot      Bot      `toml:"bot"`
	Flood    Flood    `toml:"flood"`
	Privacy  Privacy  `toml:"privacy"`
	Control  Control  `toml:"control"`
	Log      Log      `toml:"log"`
	LLM      LLM      `toml:"llm"`
	Chat     Chat     `toml:"chat"`
}

type Server struct {
	Host           string        `toml:"host"`
	Port           int           `toml:"port"`
	TLS            bool          `toml:"tls"`
	TLSVerify      bool          `toml:"tls_verify"` // check the server certificate
	Password       string        `toml:"password"`
	ConnectTimeout time.Duration `toml:"connect_timeout"`
	PingInterval   time.Duration `toml:"ping_interval"`
	PingTimeout    time.Duration `toml:"ping_timeout"`
	ReconnectMin   time.Duration `toml:"reconnect_min"`
	ReconnectMax   time.Duration `toml:"reconnect_max"`
}

type Identity struct {
	Nick     string   `toml:"nick"`
	AltNicks []string `toml:"alt_nicks"`
	Username string   `toml:"username"`
	Realname string   `toml:"realname"`
}

type Channel struct {
	Name        string        `toml:"name"`
	Key         string        `toml:"key"`
	RejoinDelay time.Duration `toml:"rejoin_delay"`
}

type Bot struct {
	// ListenOnly makes the bot log what it would say instead of saying it.
	ListenOnly  bool   `toml:"listen_only"`
	QuitMessage string `toml:"quit_message"`
	// MaxLines caps how many IRC lines one reply may be split into.
	MaxLines int `toml:"max_lines"`
}

type Flood struct {
	Burst    int           `toml:"burst"`
	Interval time.Duration `toml:"interval"`
}

type Privacy struct {
	MemberNickPolicy privacy.Policy `toml:"member_nick_policy"`
	MinNickLength    int            `toml:"min_nick_length"`
	// ProtectSystemIdentity adds this machine's host name and the local
	// login name to the terms the bot must never say.
	ProtectSystemIdentity bool     `toml:"protect_system_identity"`
	ExtraTerms            []string `toml:"extra_terms"`
}

type Control struct {
	Enabled bool   `toml:"enabled"`
	Socket  string `toml:"socket"`
}

type Log struct {
	Level  string `toml:"level"`
	Format string `toml:"format"`
}

// Default returns the configuration used for keys missing from the file.
func Default() Config {
	return Config{
		Server: Server{
			Port:           6697,
			TLS:            true,
			TLSVerify:      true,
			ConnectTimeout: 30 * time.Second,
			PingInterval:   2 * time.Minute,
			PingTimeout:    time.Minute,
			ReconnectMin:   30 * time.Second,
			ReconnectMax:   10 * time.Minute,
		},
		Identity: Identity{
			Username: "irc",
			Realname: "-",
		},
		Channel: Channel{RejoinDelay: time.Minute},
		Bot:     Bot{ListenOnly: true, MaxLines: 2},
		Flood:   Flood{Burst: 4, Interval: 2 * time.Second},
		Privacy: Privacy{
			MemberNickPolicy:      privacy.PolicyDrop,
			MinNickLength:         3,
			ProtectSystemIdentity: true,
		},
		Control: Control{Enabled: true, Socket: DefaultSocketPath()},
		Log:     Log{Level: "info", Format: "text"},
		LLM:     defaultLLM(),
		Chat:    defaultChat(),
	}
}

// DefaultSocketPath returns the control socket location: inside
// $XDG_RUNTIME_DIR, which is private to the user, or a per-user directory
// under the temp dir as a fallback.
func DefaultSocketPath() string {
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
		return filepath.Join(dir, "ircbot", "control.sock")
	}
	return filepath.Join(os.TempDir(), fmt.Sprintf("ircbot-%d", os.Getuid()), "control.sock")
}

// Load reads and validates the configuration file. The returned warnings are
// non-fatal problems the caller should log.
func Load(path string) (*Config, []string, error) {
	cfg := Default()
	md, err := toml.DecodeFile(path, &cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("reading config %s: %w", path, err)
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		return nil, nil, fmt.Errorf("unknown keys in %s: %q", path, undecoded)
	}

	fileSecrets := cfg.Server.Password != "" || cfg.Channel.Key != ""
	if v := os.Getenv(EnvServerPass); v != "" {
		cfg.Server.Password = v
	}
	if v := os.Getenv(EnvChannelKey); v != "" {
		cfg.Channel.Key = v
	}
	cfg.Control.Socket = os.ExpandEnv(cfg.Control.Socket)
	if err := cfg.loadChat(path); err != nil {
		return nil, nil, fmt.Errorf("invalid config %s: %w", path, err)
	}

	if err := cfg.Validate(); err != nil {
		return nil, nil, fmt.Errorf("invalid config %s: %w", path, err)
	}
	return &cfg, cfg.warnings(path, fileSecrets), nil
}

// Validate checks that the configuration is usable.
func (c *Config) Validate() error {
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	if c.Server.Host == "" {
		add("server.host is required")
	}
	if c.Server.Port < 1 || c.Server.Port > 65535 {
		add("server.port %d is out of range", c.Server.Port)
	}
	validateIdentity(c.Identity, add)
	c.validateOther(add)
	c.validateChat(add)
	return errors.Join(errs...)
}

func validateIdentity(id Identity, add func(string, ...any)) {
	for _, n := range id.nicks() {
		if !validNick(n) {
			add("invalid nick %q", n)
		}
	}
	if id.Username == "" || strings.ContainsAny(id.Username, " @!\r\n\x00") {
		add("invalid identity.username %q", id.Username)
	}
	if id.Realname == "" || strings.ContainsAny(id.Realname, "\r\n\x00") {
		add("invalid identity.realname %q", id.Realname)
	}
}

// validateOther checks the [channel], [bot], [privacy], [flood], [control]
// and [log] sections.
func (c *Config) validateOther(add func(string, ...any)) {
	if !validChannel(c.Channel.Name) {
		add("invalid channel.name %q (must start with #, &, ! or +)", c.Channel.Name)
	}
	if strings.ContainsAny(c.Channel.Key, " ,\r\n\x00") {
		add("channel.key contains invalid characters")
	}
	if c.Bot.MaxLines < 1 {
		add("bot.max_lines must be at least 1")
	}
	if strings.ContainsAny(c.Bot.QuitMessage, "\r\n\x00") {
		add("bot.quit_message contains invalid characters")
	}
	if !slices.Contains([]privacy.Policy{privacy.PolicyDrop, privacy.PolicyRedact, privacy.PolicyOff}, c.Privacy.MemberNickPolicy) {
		add("privacy.member_nick_policy must be drop, redact or off")
	}
	if c.Flood.Burst < 1 {
		add("flood.burst must be at least 1")
	}
	if c.Control.Enabled && c.Control.Socket == "" {
		add("control.socket is required when control is enabled")
	}
	if !slices.Contains([]string{"debug", "info", "warn", "error"}, c.Log.Level) {
		add("log.level must be debug, info, warn or error")
	}
	if !slices.Contains([]string{"text", "json"}, c.Log.Format) {
		add("log.format must be text or json")
	}
}

func (c *Config) warnings(path string, fileSecrets bool) []string {
	var w []string
	if !c.Server.TLS {
		w = append(w, "server.tls is off: the connection and channel traffic are unencrypted")
	} else if !c.Server.TLSVerify {
		w = append(w, "server.tls_verify is off: the server certificate is not checked")
	}
	if c.Privacy.MemberNickPolicy == privacy.PolicyOff {
		w = append(w, "privacy.member_nick_policy is off: replies may mention other users' nicks")
	}
	w = append(w, c.shortTermWarnings()...)
	w = append(w, c.LLM.warnings()...)
	if info, err := os.Stat(path); err == nil && fileSecrets && info.Mode().Perm()&0o077 != 0 {
		w = append(w, fmt.Sprintf("%s contains a password or key but is readable by other users (chmod 600 it, or use %s / %s)", path, EnvServerPass, EnvChannelKey))
	}
	return w
}

// shortTermWarnings lists the configured identity terms that are so short that
// they block replies as ordinary words, and aren't found inside longer ones.
func (c *Config) shortTermWarnings() []string {
	def := Default().Identity
	terms := map[string][]string{
		"identity.nick":       {c.Identity.Nick},
		"identity.alt_nicks":  c.Identity.AltNicks,
		"privacy.extra_terms": c.Privacy.ExtraTerms,
	}
	if c.Identity.Username != def.Username {
		terms["identity.username"] = []string{c.Identity.Username}
	}
	if c.Identity.Realname != def.Realname {
		terms["identity.realname"] = []string{c.Identity.Realname}
	}
	var w []string
	for _, key := range slices.Sorted(maps.Keys(terms)) {
		if slices.ContainsFunc(terms[key], func(t string) bool { return len(t) < privacy.MinTermLen }) {
			w = append(w, fmt.Sprintf("%s has a value shorter than %d characters: every reply with it as a word is dropped, and it is not recognised inside longer words", key, privacy.MinTermLen))
		}
	}
	return w
}

func validNick(n string) bool {
	if n == "" || strings.ContainsAny(n[:1], "0123456789-") {
		return false
	}
	for _, r := range n {
		if !irc.IsNickChar(r) {
			return false
		}
	}
	return true
}

func validChannel(name string) bool {
	if len(name) < 2 || !strings.ContainsRune("#&!+", rune(name[0])) {
		return false
	}
	return !strings.ContainsAny(name, " ,\x07\r\n\x00")
}

// nicks returns the configured nick followed by the alternative nicks.
func (id Identity) nicks() []string {
	return append([]string{id.Nick}, id.AltNicks...)
}
