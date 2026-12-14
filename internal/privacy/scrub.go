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
	"unicode"

	"ircbot/internal/irc"
)

// Policy decides what happens when other users' nicks appear in outgoing text.
type Policy string

const (
	PolicyDrop   Policy = "drop"   // drop the whole message
	PolicyRedact Policy = "redact" // remove the nick and keep the rest
	PolicyOff    Policy = "off"    // allow nicks
)

// MinTermLen is the minimum length of an identity term. Shorter terms would
// match ordinary words far too often.
const MinTermLen = 3

// Result is the outcome of cleaning a message.
type Result struct {
	Text    string // cleaned text; empty if dropped
	Dropped bool
	Reason  string // why the message was dropped or changed, for logging
}

// Scrubber cleans outgoing text. It is safe for concurrent use.
type Scrubber struct {
	mu       sync.RWMutex
	identity map[string][]string // kind -> folded terms

	memberPolicy Policy
	minNickLen   int
}

// NewScrubber creates a scrubber. minNickLen is the shortest channel member
// nick that is filtered; it is never below MinTermLen.
func NewScrubber(memberPolicy Policy, minNickLen int) *Scrubber {
	return &Scrubber{
		identity:     make(map[string][]string),
		memberPolicy: memberPolicy,
		minNickLen:   max(minNickLen, MinTermLen),
	}
}

// SetIdentity replaces the identity terms of one kind (e.g. "nick", "host").
// Messages containing any identity term are always dropped. Empty terms and
// terms shorter than MinTermLen are ignored.
func (s *Scrubber) SetIdentity(kind string, terms ...string) {
	var folded []string
	for _, t := range terms {
		t = strings.TrimSpace(t)
		t = strings.TrimPrefix(t, "~") // IRC marks unverified usernames with ~
		if len(t) < MinTermLen {
			continue
		}
		f := irc.FoldCase(t)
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

	folded := irc.FoldCase(text)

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
func (s *Scrubber) findIdentity(folded string) (string, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for kind, terms := range s.identity {
		for _, term := range terms {
			if containsTerm(folded, term) {
				return kind, true
			}
		}
	}
	return "", false
}

// cleanMembers applies the member nick policy (drop or redact) to text;
// folded is its case-folded form.
func (s *Scrubber) cleanMembers(text, folded string, members []string) Result {
	changed := false
	for _, nick := range members {
		if len(nick) < s.minNickLen {
			continue
		}
		term := irc.FoldCase(nick)
		if !containsTerm(folded, term) {
			continue
		}
		if s.memberPolicy == PolicyDrop {
			return Result{Dropped: true, Reason: "member-nick"}
		}
		text = removeTerm(text, folded, term)
		folded = irc.FoldCase(text)
		changed = true
	}
	if !changed {
		return Result{Text: text}
	}
	text = Normalize(text)
	if text == "" {
		return Result{Dropped: true, Reason: "member-nick"}
	}
	return Result{Text: text, Reason: "member-nick-redacted"}
}

// Redact removes identity terms and member nicks from incoming channel text
// before it is passed on to handlers and the language model, so the model
// never learns the bot's nick or anyone else's, even when people write them.
// Unlike Clean it never drops the message and ignores the member policy.
func (s *Scrubber) Redact(text string, members []string) string {
	var terms []string
	s.mu.RLock()
	for _, ts := range s.identity {
		terms = append(terms, ts...)
	}
	s.mu.RUnlock()
	for _, nick := range members {
		if len(nick) >= s.minNickLen {
			terms = append(terms, irc.FoldCase(nick))
		}
	}

	changed := false
	for _, term := range terms {
		folded := irc.FoldCase(text)
		if !containsTerm(folded, term) {
			continue
		}
		changed = true
		if isNickLike(term) {
			text = removeTerm(text, folded, term)
			continue
		}
		// Not a nick (host name, real name): remove every occurrence.
		var b strings.Builder
		pos := 0
		for {
			i := strings.Index(folded[pos:], term)
			if i < 0 {
				break
			}
			b.WriteString(text[pos : pos+i])
			pos += i + len(term)
		}
		b.WriteString(text[pos:])
		text = b.String()
	}
	if !changed {
		return text
	}
	return strings.Join(strings.Fields(text), " ")
}

// Normalize makes text safe to send as one IRC line: control and formatting
// characters (including the CTCP marker \x01) are removed, all whitespace
// runs become single spaces, and leading characters that other bots or
// clients treat as commands ('/', '!') are stripped.
func Normalize(text string) string {
	var b strings.Builder
	space := false
	for _, r := range text {
		switch {
		case unicode.IsSpace(r):
			space = true
			continue
		case unicode.IsControl(r), r == '\u200b', r == '\ufeff', r == '\u2028', r == '\u2029':
			continue
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteRune(r)
	}
	return strings.TrimLeft(b.String(), "/! ")
}

// containsTerm reports whether term occurs in folded text. Terms made only of
// nick characters must stand alone (not be part of a longer nick-like word);
// other terms (host names, real names with spaces) match anywhere.
func containsTerm(folded, term string) bool {
	if !isNickLike(term) {
		return strings.Contains(folded, term)
	}
	return indexWord(folded, term, 0) >= 0
}

func indexWord(folded, term string, from int) int {
	for from <= len(folded) {
		i := strings.Index(folded[from:], term)
		if i < 0 {
			return -1
		}
		i += from
		end := i + len(term)
		before := i == 0 || !irc.IsNickChar(rune(folded[i-1]))
		after := end == len(folded) || !irc.IsNickChar(rune(folded[end]))
		if before && after {
			return i
		}
		from = i + 1
	}
	return -1
}

// removeTerm removes every stand-alone occurrence of term from text, along
// with an addressing suffix such as "nick:" or "nick,". folded must be
// irc.FoldCase(text); folding only changes ASCII bytes, so offsets match.
func removeTerm(text, folded, term string) string {
	var b strings.Builder
	pos := 0
	for {
		i := indexWord(folded, term, pos)
		if i < 0 {
			break
		}
		b.WriteString(text[pos:i])
		pos = i + len(term)
		if pos < len(text) && (text[pos] == ':' || text[pos] == ',') {
			pos++
		}
	}
	b.WriteString(text[pos:])
	return b.String()
}

func isNickLike(term string) bool {
	for _, r := range term {
		if !irc.IsNickChar(r) {
			return false
		}
	}
	return term != ""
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
