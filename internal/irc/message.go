// Package irc implements a minimal IRC client.
//
// The package deliberately implements only what the bot needs and never sends
// anything on its own initiative except registration, PONG replies and
// keepalive PINGs. In particular it never answers CTCP requests, so the
// client software, version and local time are not revealed to anyone.
package irc

import (
	"errors"
	"strings"
)

// MaxLineBytes is the maximum length of an IRC line including the trailing CRLF
// (RFC 1459 / RFC 2812). Message tags (IRCv3) are not counted towards it.
const MaxLineBytes = 512

// ErrInvalidMessage is returned when a message cannot be parsed or encoded.
var ErrInvalidMessage = errors.New("invalid IRC message")

// Source is the origin of a message ("nick!user@host" or a server name).
type Source struct {
	Nick string
	User string
	Host string
}

// IsServer reports whether the source looks like a server rather than a user.
func (s Source) IsServer() bool {
	return s.User == "" && s.Host == "" && strings.Contains(s.Nick, ".")
}

// String returns the source in "nick!user@host" form.
func (s Source) String() string {
	var b strings.Builder
	b.WriteString(s.Nick)
	if s.User != "" {
		b.WriteByte('!')
		b.WriteString(s.User)
	}
	if s.Host != "" {
		b.WriteByte('@')
		b.WriteString(s.Host)
	}
	return b.String()
}

// ParseSource parses a "nick!user@host" prefix.
func ParseSource(prefix string) Source {
	var s Source
	rest := prefix
	if i := strings.IndexByte(rest, '@'); i >= 0 {
		s.Host = rest[i+1:]
		rest = rest[:i]
	}
	if i := strings.IndexByte(rest, '!'); i >= 0 {
		s.User = rest[i+1:]
		rest = rest[:i]
	}
	s.Nick = rest
	return s
}

// Message is a single IRC protocol message.
type Message struct {
	Tags    map[string]string
	Prefix  string // raw prefix without the leading ':'
	Command string // upper-cased command or three-digit numeric
	Params  []string
}

// Source returns the parsed prefix.
func (m *Message) Source() Source {
	return ParseSource(m.Prefix)
}

// Param returns the i:th parameter or "" if it does not exist.
func (m *Message) Param(i int) string {
	if i < 0 || i >= len(m.Params) {
		return ""
	}
	return m.Params[i]
}

// Trailing returns the last parameter or "" if there are none.
func (m *Message) Trailing() string {
	if len(m.Params) == 0 {
		return ""
	}
	return m.Params[len(m.Params)-1]
}

// NewMessage builds a message from a command and parameters.
func NewMessage(command string, params ...string) *Message {
	return &Message{Command: strings.ToUpper(command), Params: params}
}

// Parse parses one IRC line. Trailing CR/LF characters are ignored.
func Parse(line string) (*Message, error) {
	line = strings.TrimRight(line, "\r\n")
	m := &Message{}

	if strings.HasPrefix(line, "@") {
		end := strings.IndexByte(line, ' ')
		if end < 0 {
			return nil, ErrInvalidMessage
		}
		m.Tags = parseTags(line[1:end])
		line = strings.TrimLeft(line[end:], " ")
	}

	if strings.HasPrefix(line, ":") {
		end := strings.IndexByte(line, ' ')
		if end < 0 {
			return nil, ErrInvalidMessage
		}
		m.Prefix = line[1:end]
		line = strings.TrimLeft(line[end:], " ")
	}

	for line != "" {
		if line[0] == ':' {
			m.Params = append(m.Params, line[1:])
			break
		}
		end := strings.IndexByte(line, ' ')
		if end < 0 {
			end = len(line)
		}
		token := line[:end]
		line = strings.TrimLeft(line[end:], " ")
		if m.Command == "" {
			m.Command = strings.ToUpper(token)
		} else {
			m.Params = append(m.Params, token)
		}
	}

	if m.Command == "" {
		return nil, ErrInvalidMessage
	}
	return m, nil
}

func parseTags(raw string) map[string]string {
	tags := make(map[string]string)
	for _, part := range strings.Split(raw, ";") {
		if part == "" {
			continue
		}
		key, value, _ := strings.Cut(part, "=")
		tags[key] = unescapeTagValue(value)
	}
	return tags
}

func unescapeTagValue(v string) string {
	if !strings.Contains(v, `\`) {
		return v
	}
	var b strings.Builder
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c != '\\' || i+1 >= len(v) {
			if c != '\\' {
				b.WriteByte(c)
			}
			continue
		}
		i++
		switch v[i] {
		case ':':
			b.WriteByte(';')
		case 's':
			b.WriteByte(' ')
		case 'r':
			b.WriteByte('\r')
		case 'n':
			b.WriteByte('\n')
		default:
			b.WriteByte(v[i])
		}
	}
	return b.String()
}

// Encode serialises the message without the trailing CRLF. Tags are never
// sent by this client. An error is returned if any part contains characters
// that would allow injecting additional protocol lines, or if a middle
// parameter is malformed.
func (m *Message) Encode() (string, error) {
	if m.Command == "" || strings.ContainsAny(m.Command, " \r\n\x00:") {
		return "", ErrInvalidMessage
	}
	if strings.ContainsAny(m.Prefix, " \r\n\x00") {
		return "", ErrInvalidMessage
	}

	var b strings.Builder
	if m.Prefix != "" {
		b.WriteByte(':')
		b.WriteString(m.Prefix)
		b.WriteByte(' ')
	}
	b.WriteString(m.Command)

	for i, p := range m.Params {
		if strings.ContainsAny(p, "\r\n\x00") {
			return "", ErrInvalidMessage
		}
		last := i == len(m.Params)-1
		needsTrailing := p == "" || p[0] == ':' || strings.Contains(p, " ")
		if needsTrailing && !last {
			return "", ErrInvalidMessage
		}
		b.WriteByte(' ')
		if last && needsTrailing {
			b.WriteByte(':')
		}
		b.WriteString(p)
	}

	if b.Len()+2 > MaxLineBytes {
		return "", ErrLineTooLong
	}
	return b.String(), nil
}

// ErrLineTooLong is returned when an encoded message would exceed MaxLineBytes.
var ErrLineTooLong = errors.New("IRC line too long")
