package bot

import (
	"slices"
	"strings"
	"time"

	"ircbot/internal/irc"
)

const (
	// recentNickAge is how long a nick is filtered after it was last seen:
	// people still talk about someone who has just left.
	recentNickAge = 24 * time.Hour
	// maxRecentNicks bounds the memory used; the oldest are forgotten first.
	maxRecentNicks = 1000
)

// recentNick is a nick seen on the channel that may not be a member now:
// someone who left or changed nick, or who writes from outside the channel.
type recentNick struct {
	nick string
	seen time.Time
}

func (b *Bot) addMember(nick string) {
	if nick == "" || strings.EqualFold(nick, "anonymous") {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.members[irc.FoldCase(nick)] = nick
}

func (b *Bot) removeMember(nick string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := irc.FoldCase(nick)
	if _, ok := b.members[key]; ok {
		delete(b.members, key)
		b.remember(nick)
	}
}

// clearMembers empties the member list until the server sends a new one. The caller holds b.mu.
func (b *Bot) clearMembers() {
	for _, nick := range b.members {
		b.remember(nick)
	}
	b.members = make(map[string]string)
	b.namesDone = false
}

// remember keeps filtering nick for recentNickAge. The caller holds b.mu.
func (b *Bot) remember(nick string) {
	if nick == "" || strings.EqualFold(nick, "anonymous") {
		return
	}
	key := irc.FoldCase(nick)
	if _, ok := b.recent[key]; !ok && len(b.recent) >= maxRecentNicks {
		b.forgetOldest()
	}
	b.recent[key] = recentNick{nick: nick, seen: b.now()}
}

func (b *Bot) forgetOldest() {
	oldest := ""
	for key, r := range b.recent {
		if oldest == "" || r.seen.Before(b.recent[oldest].seen) {
			oldest = key
		}
	}
	delete(b.recent, oldest)
}

// knownNicks returns the nicks to filter: the members and the recently seen.
// The caller holds b.mu.
func (b *Bot) knownNicks() []string {
	nicks := make([]string, 0, len(b.members)+len(b.recent))
	for _, nick := range b.members {
		nicks = append(nicks, nick)
	}
	now := b.now()
	for key, r := range b.recent {
		if now.Sub(r.seen) > recentNickAge {
			delete(b.recent, key)
		} else if _, member := b.members[key]; !member {
			nicks = append(nicks, r.nick)
		}
	}
	return nicks
}

// MemberNicks returns the known nicks on the channel, sorted. Intended for
// tests and diagnostics only; never pass these to a language model.
func (b *Bot) MemberNicks() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var nicks []string
	for _, n := range b.members {
		nicks = append(nicks, n)
	}
	slices.Sort(nicks)
	return nicks
}
