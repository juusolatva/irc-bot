package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

// EnvLLMAPIKey is used as the API key for backends that don't set one.
const EnvLLMAPIKey = "IRCBOT_LLM_API_KEY"

// maxPromptTextBytes limits the persona and the instructions; they go into
// every prompt.
const maxPromptTextBytes = 16 * 1024

type LLM struct {
	// Timeout covers one request, including loading the model on first use.
	Timeout     time.Duration `toml:"timeout"`
	Temperature float64       `toml:"temperature"`
	MaxTokens   int           `toml:"max_tokens"`
	// RetryAfter is how long a failed backend is skipped before trying it again.
	RetryAfter time.Duration `toml:"retry_after"`
	// Reasoning lets models "think" before answering. Off (the default)
	// sends reasoning_effort "none" to every backend: replies come faster
	// and thinking adds little to short chat lines.
	Reasoning bool `toml:"reasoning"`
	// ReasoningMaxTokens replaces MaxTokens when Reasoning is on, because
	// the thinking counts against the limit.
	ReasoningMaxTokens int          `toml:"reasoning_max_tokens"`
	Backends           []LLMBackend `toml:"backend"`
}

type LLMBackend struct {
	Name    string `toml:"name"`
	BaseURL string `toml:"base_url"` // e.g. http://localhost:11434/v1
	Model   string `toml:"model"`
	APIKey  string `toml:"api_key"`
	// ReasoningEffort is sent as reasoning_effort when llm.reasoning is on,
	// e.g. "low", "medium" or "high" ("" = not sent: the model's default).
	// "none" means this backend never reasons. With llm.reasoning off,
	// "none" is always sent.
	ReasoningEffort string `toml:"reasoning_effort"`
	// WarmUp loads the model when the bot starts, when the config is
	// reloaded and when chat is turned on, instead of on the first reply.
	// Off by default: a shared server (e.g. Ollama used by other software)
	// should only load the model when a reply actually needs it.
	WarmUp bool `toml:"warm_up"`
	// TTL is sent as LM Studio's "ttl" field: how long LM Studio keeps the
	// model loaded while idle, if it loaded it on demand. 0 = not sent.
	TTL time.Duration `toml:"ttl"`
}

type Chat struct {
	Enabled bool `toml:"enabled"`

	// WakeWords make a reply likely. Matched case-insensitively at the start
	// of a word, so Finnish inflections match too ("kahvi" matches "kahvia").
	WakeWords []string `toml:"wake_words"`

	ReplyChance    float64       `toml:"reply_chance"`     // any message
	QuestionChance float64       `toml:"question_chance"`  // message with '?'
	WakeWordChance float64       `toml:"wake_word_chance"` // message with a wake word
	FollowUpChance float64       `toml:"follow_up_chance"` // shortly after the bot spoke
	FollowUpWindow time.Duration `toml:"follow_up_window"`

	Cooldown          time.Duration `toml:"cooldown"`       // between random replies
	ShortCooldown     time.Duration `toml:"short_cooldown"` // for wake words and follow-ups
	MaxRepliesPerHour int           `toml:"max_replies_per_hour"`

	HistoryLines  int           `toml:"history_lines"`
	HistoryMaxAge time.Duration `toml:"history_max_age"`

	MinDelay      time.Duration `toml:"min_delay"`
	MaxDelay      time.Duration `toml:"max_delay"`
	TypingSpeed   float64       `toml:"typing_speed"` // characters per second
	MaxReplyChars int           `toml:"max_reply_chars"`

	// AllowedScripts are the Unicode scripts (unicode.Scripts names) letters
	// in a reply may use. A reply with other letters is garbled: the model is
	// asked once more, then the reply is dropped.
	AllowedScripts []string `toml:"allowed_scripts"`

	// Judge asks the model whether to reply before replying to random and
	// question triggers. Costs an extra model call.
	Judge bool `toml:"judge"`

	// Persona replaces the built-in persona ("" = built-in). It can be
	// written inline or read from PersonaFile, not both. The anonymity rules
	// are always added.
	Persona string `toml:"persona"`
	// PersonaFile is read into Persona. Relative paths are relative to the
	// config file.
	PersonaFile string `toml:"persona_file"`
	// Instructions are added after the persona, built-in or custom, e.g. to
	// tone down a trait without rewriting the whole persona.
	Instructions string `toml:"instructions"`
}

func defaultLLM() LLM {
	return LLM{
		Timeout:     2 * time.Minute,
		Temperature: 0.8,
		MaxTokens:   200,
		RetryAfter:  time.Minute,

		ReasoningMaxTokens: 2000,
	}
}

func defaultChat() Chat {
	return Chat{
		Enabled:           false,
		ReplyChance:       0.03,
		QuestionChance:    0.15,
		WakeWordChance:    0.9,
		FollowUpChance:    0.4,
		FollowUpWindow:    2 * time.Minute,
		Cooldown:          5 * time.Minute,
		ShortCooldown:     5 * time.Second,
		MaxRepliesPerHour: 8,
		HistoryLines:      30,
		HistoryMaxAge:     time.Hour,
		MinDelay:          4 * time.Second,
		MaxDelay:          45 * time.Second,
		TypingSpeed:       7,
		MaxReplyChars:     300,
		AllowedScripts:    []string{"Latin"},
	}
}

// loadChat finishes the [llm] and [chat] sections after decoding: applies
// the API key from the environment and loads the persona file.
func (c *Config) loadChat(configPath string) error {
	key := os.Getenv(EnvLLMAPIKey)
	for i := range c.LLM.Backends {
		b := &c.LLM.Backends[i]
		if b.APIKey == "" {
			b.APIKey = key
		}
		b.BaseURL = strings.TrimRight(b.BaseURL, "/")
		if b.Name == "" {
			if u, err := url.Parse(b.BaseURL); err == nil {
				b.Name = u.Host
			}
		}
	}

	c.Chat.Persona = strings.TrimSpace(c.Chat.Persona)
	c.Chat.Instructions = strings.TrimSpace(c.Chat.Instructions)
	if c.Chat.PersonaFile == "" {
		return nil
	}
	if c.Chat.Persona != "" {
		return errors.New("set either chat.persona or chat.persona_file, not both")
	}
	return c.loadPersonaFile(configPath)
}

// loadPersonaFile reads chat.persona_file, relative to the config file's
// directory, into chat.persona.
func (c *Config) loadPersonaFile(configPath string) error {
	path := c.Chat.PersonaFile
	if !filepath.IsAbs(path) {
		path = filepath.Join(filepath.Dir(configPath), path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("chat.persona_file: %w", err)
	}
	if len(data) > maxPromptTextBytes {
		return fmt.Errorf("chat.persona_file is larger than %d bytes", maxPromptTextBytes)
	}
	c.Chat.Persona = strings.TrimSpace(string(data))
	if c.Chat.Persona == "" {
		return errors.New("chat.persona_file is empty")
	}
	return nil
}

func (c *Config) validateChat(add func(string, ...any)) {
	if c.Chat.Enabled && len(c.LLM.Backends) == 0 {
		add("chat.enabled needs at least one [[llm.backend]]")
	}
	validateLLM(c.LLM, add)
	validateChances(c.Chat, add)
	validateScripts(c.Chat.AllowedScripts, add)
	validateChatLimits(c.Chat, add)
	nicks := c.Identity.nicks()
	validateWakeWords(c.Chat.WakeWords, nicks, add)
	validatePromptTexts(c.Chat, nicks, add)
}

func validateLLM(l LLM, add func(string, ...any)) {
	for i, b := range l.Backends {
		validateBackend(i, b, add)
	}
	if l.Timeout <= 0 {
		add("llm.timeout must be positive")
	}
	if l.Temperature < 0 || l.Temperature > 2 {
		add("llm.temperature must be between 0 and 2")
	}
	if l.MaxTokens < 16 {
		add("llm.max_tokens must be at least 16")
	}
	if l.ReasoningMaxTokens < l.MaxTokens {
		add("llm.reasoning_max_tokens must be at least llm.max_tokens")
	}
}

// warnings lists non-fatal problems with the backends.
func (l LLM) warnings() []string {
	var w []string
	for i, b := range l.Backends {
		if l.Reasoning && b.ReasoningEffort == "none" {
			w = append(w, fmt.Sprintf("llm.reasoning is on, but llm.backend[%d] (%s) has reasoning_effort = \"none\" and won't reason", i, b.Name))
		}
		if b.unencrypted() {
			w = append(w, fmt.Sprintf("llm.backend[%d] (%s) uses plain HTTP to another machine: the channel text sent to it is unencrypted", i, b.Name))
		}
	}
	return w
}

func validateBaseURL(i int, b LLMBackend, add func(string, ...any)) {
	u, err := url.Parse(b.BaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		add("llm.backend[%d].base_url %q must be an http(s) URL", i, b.BaseURL)
	}
	if b.APIKey != "" && b.unencrypted() {
		add("llm.backend[%d].base_url: an API key (api_key or %s) would be sent unencrypted to another machine; use https or remove the key", i, EnvLLMAPIKey)
	}
}

func validateBackend(i int, b LLMBackend, add func(string, ...any)) {
	validateBaseURL(i, b, add)
	if b.Model == "" {
		add("llm.backend[%d].model is required", i)
	}
	if strings.ContainsAny(b.ReasoningEffort, " \t\r\n") {
		add("llm.backend[%d].reasoning_effort is invalid", i)
	}
	if b.TTL != 0 && b.TTL < time.Second {
		add("llm.backend[%d].ttl must be 0 (not sent) or at least 1s", i)
	}
}

// unencrypted reports whether requests to b cross the network in clear text:
// plain HTTP to anything but this machine.
func (b LLMBackend) unencrypted() bool {
	u, err := url.Parse(b.BaseURL)
	if err != nil || u.Scheme != "http" {
		return false
	}
	host := u.Hostname()
	return !strings.EqualFold(host, "localhost") && !net.ParseIP(host).IsLoopback()
}

func validateChances(ch Chat, add func(string, ...any)) {
	for name, p := range map[string]float64{
		"reply_chance": ch.ReplyChance, "question_chance": ch.QuestionChance,
		"wake_word_chance": ch.WakeWordChance, "follow_up_chance": ch.FollowUpChance,
	} {
		if p < 0 || p > 1 {
			add("chat.%s must be between 0 and 1", name)
		}
	}
}

func validateScripts(scripts []string, add func(string, ...any)) {
	if len(scripts) == 0 {
		add("chat.allowed_scripts needs at least one script, e.g. [\"Latin\"]")
	}
	for _, name := range scripts {
		if unicode.Scripts[name] == nil {
			add("chat.allowed_scripts entry %q is not a Unicode script name (e.g. \"Latin\", \"Cyrillic\")", name)
		}
	}
}

func validateChatLimits(ch Chat, add func(string, ...any)) {
	if ch.MaxRepliesPerHour < 1 {
		add("chat.max_replies_per_hour must be at least 1")
	}
	if ch.HistoryLines < 1 {
		add("chat.history_lines must be at least 1")
	}
	if ch.MinDelay < 0 || ch.MaxDelay < ch.MinDelay {
		add("chat.min_delay must be >= 0 and <= chat.max_delay")
	}
	if ch.TypingSpeed <= 0 {
		add("chat.typing_speed must be positive")
	}
	if ch.MaxReplyChars < 20 {
		add("chat.max_reply_chars must be at least 20")
	}
}

// validateWakeWords checks the wake words. People use them openly, so they
// must not give away the nick.
func validateWakeWords(words, nicks []string, add func(string, ...any)) {
	for _, w := range words {
		w = strings.ToLower(strings.TrimSpace(w))
		if len([]rune(w)) < 2 {
			add("chat.wake_words entry %q is too short", w)
			continue
		}
		for _, n := range nicks {
			n = strings.ToLower(n)
			if n != "" && (strings.Contains(n, w) || strings.Contains(w, n)) {
				add("chat.wake_words entry %q overlaps the nick %q and would reveal it; choose an unrelated nick or wake word", w, n)
			}
		}
	}
}

// validatePromptTexts checks the persona and instructions. The prompt must
// never tell the model its own nick.
func validatePromptTexts(ch Chat, nicks []string, add func(string, ...any)) {
	for name, text := range map[string]string{"persona": ch.Persona, "instructions": ch.Instructions} {
		if len(text) > maxPromptTextBytes {
			add("chat.%s is larger than %d bytes", name, maxPromptTextBytes)
		}
		lower := strings.ToLower(text)
		for _, n := range nicks {
			n = strings.ToLower(n)
			if len([]rune(n)) >= minPromptNickLen && strings.Contains(lower, n) {
				add("chat.%s contains the nick %q; the model must not know it", name, n)
			}
		}
	}
}

// minPromptNickLen is the shortest nick the persona and instructions are
// checked for; shorter ones would match ordinary words.
const minPromptNickLen = 3
