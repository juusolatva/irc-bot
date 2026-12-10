// Package chat is the chatbot: it keeps a short anonymous history of the
// channel, decides when to say something, asks a language model for the
// message and sends it with a human-like delay.
package chat

import "time"

// Line is one remembered channel line. There is deliberately no sender.
type Line struct {
	Own    bool // said by the bot
	Action bool // a /me action
	Text   string
	Time   time.Time
	Seq    uint64 // increasing number assigned by the Handler
}

// History is a bounded, time-limited list of recent channel lines. It is not
// safe for concurrent use; the Handler guards it.
type History struct {
	maxLines int
	maxAge   time.Duration
	lines    []Line
}

// NewHistory keeps at most maxLines lines, none older than maxAge.
func NewHistory(maxLines int, maxAge time.Duration) *History {
	return &History{maxLines: max(maxLines, 1), maxAge: maxAge}
}

// Configure changes the limits; extra lines are dropped on the next Add.
func (h *History) Configure(maxLines int, maxAge time.Duration) {
	h.maxLines = max(maxLines, 1)
	h.maxAge = maxAge
	h.trim()
}

// Add appends a line.
func (h *History) Add(l Line) {
	h.lines = append(h.lines, l)
	h.trim()
}

func (h *History) trim() {
	if extra := len(h.lines) - h.maxLines; extra > 0 {
		h.lines = append(h.lines[:0:0], h.lines[extra:]...)
	}
}

// Recent returns the lines that are not older than maxAge at now.
func (h *History) Recent(now time.Time) []Line {
	var out []Line
	for _, l := range h.lines {
		if h.maxAge <= 0 || now.Sub(l.Time) <= h.maxAge {
			out = append(out, l)
		}
	}
	return out
}

// Clear forgets everything.
func (h *History) Clear() { h.lines = nil }

// Len returns the number of stored lines.
func (h *History) Len() int { return len(h.lines) }
