// Package privacy filters outgoing chat text so the bot never reveals its own
// identity (nick, username, real name, host names, IP addresses) and never
// refers to other users by nick.
//
// The filter is the last line of defence. The first is never giving the
// language model this information at all.
package privacy

import (
	"net"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// Policy decides what happens when other users' nicks appear in outgoing text.
type Policy string

const (
	PolicyDrop   Policy = "drop"   // drop the whole message
	PolicyRedact Policy = "redact" // remove the nick and keep the rest
	PolicyOff    Policy = "off"    // allow nicks
)

// MinTermLen is the length (in bytes) from which an identity term is also
// found inside or next to other text. Shorter terms would match ordinary words
// far too often, so they are matched only as whole words. Member nicks shorter
// than this are not filtered at all.
const MinTermLen = 3

// Identity kinds of the bot's own nicks. These are found even inside longer
// words, in both directions.
const (
	KindNick       = "nick"        // current nick
	KindConfigNick = "config-nick" // configured nicks
)

// Result is the outcome of cleaning a message.
type Result struct {
	Text    string // cleaned text; empty if dropped
	Dropped bool
	Reason  string // why the message was dropped or changed, for logging
}

// Scrubber cleans outgoing text. It is safe for concurrent use.
type Scrubber struct {
	mu       sync.RWMutex
	identity map[string][]foldedText // kind -> terms

	memberPolicy Policy
	minNickLen   int
}

// NewScrubber creates a scrubber. minNickLen is the shortest channel member
// nick that is filtered; it is never below MinTermLen.
func NewScrubber(memberPolicy Policy, minNickLen int) *Scrubber {
	return &Scrubber{
		identity:     make(map[string][]foldedText),
		memberPolicy: memberPolicy,
		minNickLen:   max(minNickLen, MinTermLen),
	}
}

// SetIdentity replaces the identity terms of one kind (e.g. "nick", "host").
// Messages containing any identity term are always dropped. Empty terms are
// ignored; terms shorter than MinTermLen match only as whole words.
func (s *Scrubber) SetIdentity(kind string, terms ...string) {
	var folded []foldedText
	for _, t := range terms {
		t = collapseSpace(stripInvisible(t)) // as the text it is compared with
		t = strings.TrimPrefix(t, "~")       // IRC marks unverified usernames with ~
		if t == "" {
			continue
		}
		f := fold(t)
		if !slices.Contains(folded, f) {
			folded = append(folded, f)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.identity[kind] = folded
}

// Clean normalises text and applies the privacy rules. members are the nicks
// of other users currently known to be on the channel.
func (s *Scrubber) Clean(text string, members []string) Result {
	text = Normalize(text)
	if text == "" {
		return Result{Dropped: true, Reason: "empty"}
	}

	folded := fold(text)

	if kind, found := s.findIdentity(folded); found {
		return Result{Dropped: true, Reason: "identity:" + kind}
	}

	if containsIP(text) {
		return Result{Dropped: true, Reason: "ip-address"}
	}

	if s.memberPolicy == PolicyOff {
		return Result{Text: text}
	}
	return s.cleanMembers(text, folded, members)
}

// findIdentity reports whether the case-folded text contains an identity
// term, and of which kind.
func (s *Scrubber) findIdentity(folded foldedText) (string, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for kind, terms := range s.identity {
		for _, t := range terms {
			if identityTerm(kind, t).in(folded) {
				return kind, true
			}
		}
	}
	return "", false
}

// cleanMembers applies the member nick policy (drop or redact) to text;
// folded is its case-folded form.
func (s *Scrubber) cleanMembers(text string, folded foldedText, members []string) Result {
	changed := false
	for _, t := range s.memberTerms(members) {
		if !t.in(folded) {
			continue
		}
		if s.memberPolicy == PolicyDrop {
			return Result{Dropped: true, Reason: "member-nick"}
		}
		text = t.remove(text)
		folded = fold(text)
		changed = true
	}
	if !changed {
		return Result{Text: text}
	}
	if Normalize(text) == "" {
		return Result{Dropped: true, Reason: "member-nick"}
	}
	// Removing a nick can join the text around it into something protected,
	// so the shorter text goes through every check again.
	res := s.Clean(text, members)
	if !res.Dropped {
		res.Reason = "member-nick-redacted"
	}
	return res
}

// Redact removes identity terms and member nicks from incoming channel text
// before it is passed on to handlers and the language model, so the model
// never learns the bot's nick or anyone else's, even when people write them.
// Unlike Clean it never drops the message and ignores the member policy, and
// it removes the bot's own nicks inside longer words too. The result has no
// formatting or invisible characters, which could otherwise hide a nick.
func (s *Scrubber) Redact(text string, members []string) string {
	terms := s.redactTerms(members)
	text = collapseSpace(stripInvisible(text))
	// Removing one term can join the text around it into another.
	for {
		before := text
		for _, t := range terms {
			text = t.remove(text)
		}
		text = collapseSpace(text)
		if text == before {
			return text
		}
	}
}

// redactTerms lists what Redact removes.
func (s *Scrubber) redactTerms(members []string) []term {
	terms := s.identityTerms()
	return longestFirst(append(terms, s.memberTerms(members)...))
}

// memberTerms lists the member nicks long enough to filter.
func (s *Scrubber) memberTerms(members []string) []term {
	var terms []term
	for _, nick := range members {
		if len(nick) >= s.minNickLen {
			terms = append(terms, wordTerm(fold(nick)))
		}
	}
	return longestFirst(terms)
}

// longestFirst sorts terms so that "pekka_" is removed whole, not as
// "pekka" with "_" left over.
func longestFirst(terms []term) []term {
	slices.SortFunc(terms, func(a, b term) int { return len(b.text) - len(a.text) })
	return terms
}

// identityTerm returns the term for an identity of the given kind. The
// bot's own nicks match anywhere, unless they are very short.
func identityTerm(kind string, text foldedText) term {
	if len(text) < MinTermLen {
		return term{text: text, short: true}
	}
	t := wordTerm(text)
	t.anywhere = t.anywhere || kind == KindNick || kind == KindConfigNick
	return t
}

// identityTerms lists the identity terms.
func (s *Scrubber) identityTerms() []term {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var terms []term
	for kind, ts := range s.identity {
		for _, folded := range ts {
			terms = append(terms, identityTerm(kind, folded))
		}
	}
	return terms
}

func collapseSpace(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// Normalize makes text safe to send as one IRC line: control, formatting and
// invisible characters (including the CTCP marker \x01) are removed, all whitespace
// runs become single spaces, and leading characters that other bots or
// clients treat as commands ('/', '!') are stripped.
func Normalize(text string) string {
	return strings.TrimLeft(collapseSpace(stripInvisible(text)), "/! ")
}

var (
	ipv4Re = regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}\b`)
	ipv6Re = regexp.MustCompile(`[0-9A-Fa-f:.]*:[0-9A-Fa-f:.]*:[0-9A-Fa-f:.%]*`)
)

// containsIP reports whether the text contains anything that parses as an
// IPv4 or IPv6 address.
func containsIP(text string) bool {
	for _, m := range ipv4Re.FindAllString(text, -1) {
		if net.ParseIP(m) != nil {
			return true
		}
	}
	for _, m := range ipv6Re.FindAllString(text, -1) {
		if zone := strings.IndexByte(m, '%'); zone >= 0 {
			m = m[:zone]
		}
		if !strings.ContainsAny(m, "0123456789abcdefABCDEF") {
			continue
		}
		// Sentence punctuation may follow the address ("...is 2001:db8::1.").
		if net.ParseIP(m) != nil || net.ParseIP(strings.TrimRight(m, ".:")) != nil {
			return true
		}
	}
	return false
}
