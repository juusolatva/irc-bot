package main

import (
	"fmt"
	"io"
	"strings"
	"unicode"
)

// safeWriter makes text safe to show in a terminal. Some of what ircbotctl
// prints comes from the IRC server or an LLM backend, and escape sequences
// in it could change the terminal's state or hide text. Every Write must
// hold whole characters, as those of the fmt package do.
type safeWriter struct{ w io.Writer }

func (s safeWriter) Write(p []byte) (int, error) {
	if _, err := io.WriteString(s.w, escapeControls(string(p))); err != nil {
		return 0, err
	}
	return len(p), nil
}

// escapeControls writes control and invisible formatting characters
// (including C1 controls and text direction marks) as visible escapes such
// as \x1b. Line feeds and tabs stay.
func escapeControls(text string) string {
	var b strings.Builder
	for _, r := range text {
		switch {
		case r == '\n' || r == '\t' || !unicode.In(r, unicode.Cc, unicode.Cf):
			b.WriteRune(r)
		case r < 0x100:
			fmt.Fprintf(&b, `\x%02x`, r)
		default:
			fmt.Fprintf(&b, `\u%04x`, r)
		}
	}
	return b.String()
}
