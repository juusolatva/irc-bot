package chat

import (
	"strings"
	"time"
	"unicode"

	"ircbot/internal/config"
)

// Trigger is why the bot decided to reply.
type Trigger int

const (
	TriggerNone     Trigger = iota
	TriggerRandom           // ordinary message, random chance
	TriggerQuestion         // message containing a question
	TriggerWakeWord         // message containing a wake word
	TriggerFollowUp         // message shortly after the bot spoke
)

func (t Trigger) String() string {
	return [...]string{"none", "random", "question", "wake-word", "follow-up"}[t]
}

// Gate decides whether to reply to a message. It is not safe for concurrent
// use; the Handler guards it.
type Gate struct {
	rand func() float64

	lastReply        time.Time
	replies          []time.Time // within the last hour
	othersSinceReply int
}

// NewGate creates a gate using rnd for random decisions (values in [0,1)).
func NewGate(rnd func() float64) *Gate {
	return &Gate{rand: rnd}
}

// Decide is called for every message from someone else. It returns the
// trigger (TriggerNone for no reply) and, for logging, the reason.
func (g *Gate) Decide(s *config.Chat, text string, now time.Time) (Trigger, string) {
	since := time.Duration(1<<63 - 1)
	if !g.lastReply.IsZero() {
		since = now.Sub(g.lastReply)
	}
	// Messages within the short cooldown don't use up the follow-up slots:
	// people answer fast, and those answers can't get a reply yet anyway.
	// They are still in the history the model sees.
	if since >= s.ShortCooldown {
		g.othersSinceReply++
	}
	if !s.Enabled {
		return TriggerNone, "disabled"
	}
	if g.RepliesLastHour(now) >= s.MaxRepliesPerHour {
		return TriggerNone, "hourly limit"
	}

	if HasWakeWord(text, s.WakeWords) {
		if since < s.ShortCooldown {
			return TriggerNone, "short cooldown"
		}
		return g.roll(s.WakeWordChance, TriggerWakeWord)
	}

	// The first messages right after the bot spoke are likely replies to it.
	if !g.lastReply.IsZero() && since < s.ShortCooldown {
		return TriggerNone, "short cooldown"
	}
	if !g.lastReply.IsZero() && since <= s.FollowUpWindow && g.othersSinceReply <= 2 {
		return g.roll(s.FollowUpChance, TriggerFollowUp)
	}

	if since < s.Cooldown {
		return TriggerNone, "cooldown"
	}
	if strings.Contains(text, "?") {
		return g.roll(max(s.ReplyChance, s.QuestionChance), TriggerQuestion)
	}
	return g.roll(s.ReplyChance, TriggerRandom)
}

// DecideQueued decides about a wake word that arrived while another reply was
// being prepared. The limits are those of Decide, but the short cooldown, which
// that reply has usually just started, delays the answer instead of refusing
// it: wait is what is left of it.
func (g *Gate) DecideQueued(s *config.Chat, now time.Time) (t Trigger, wait time.Duration, reason string) {
	if !s.Enabled {
		return TriggerNone, 0, "disabled"
	}
	if g.RepliesLastHour(now) >= s.MaxRepliesPerHour {
		return TriggerNone, 0, "hourly limit"
	}
	if !g.lastReply.IsZero() {
		wait = max(0, s.ShortCooldown-now.Sub(g.lastReply))
	}
	t, reason = g.roll(s.WakeWordChance, TriggerWakeWord)
	return t, wait, reason
}

func (g *Gate) roll(p float64, t Trigger) (Trigger, string) {
	if g.rand() < p {
		return t, t.String()
	}
	return TriggerNone, "chance (" + t.String() + ")"
}

// Record notes that the bot replied at now.
func (g *Gate) Record(now time.Time) {
	g.lastReply = now
	g.othersSinceReply = 0
	g.replies = append(g.replies, now)
}

// RepliesLastHour counts replies in the hour before now.
func (g *Gate) RepliesLastHour(now time.Time) int {
	keep := g.replies[:0]
	for _, t := range g.replies {
		if now.Sub(t) < time.Hour {
			keep = append(keep, t)
		}
	}
	g.replies = keep
	return len(g.replies)
}

// LastReply returns when the bot last replied.
func (g *Gate) LastReply() time.Time { return g.lastReply }

// HasWakeWord reports whether text contains one of the wake words at the
// start of a word, case-insensitively. Matching word starts lets Finnish
// inflected forms match ("kahvi" matches "kahvia" and "kahville"). Wake
// words containing spaces are matched as plain substrings.
func HasWakeWord(text string, wakeWords []string) bool {
	if len(wakeWords) == 0 {
		return false
	}
	lower := strings.ToLower(text)
	words := strings.FieldsFunc(lower, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	for _, w := range wakeWords {
		w = strings.ToLower(strings.TrimSpace(w))
		if w == "" {
			continue
		}
		if strings.ContainsRune(w, ' ') {
			if strings.Contains(lower, w) {
				return true
			}
			continue
		}
		for _, word := range words {
			if strings.HasPrefix(word, w) {
				return true
			}
		}
	}
	return false
}
