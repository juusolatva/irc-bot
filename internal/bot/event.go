package bot

import (
	"context"
	"errors"
	"time"
)

// EventKind identifies what happened on the channel.
type EventKind int

const (
	// EventMessage is an ordinary channel message from someone else.
	EventMessage EventKind = iota
	// EventAction is a /me action from someone else.
	EventAction
	// EventOwn is a message the bot itself sent to the channel (from a
	// handler or from the control socket).
	EventOwn
	// EventJoined means the bot is now on the channel.
	EventJoined
	// EventLeft means the bot is no longer on the channel (kick, part or
	// disconnect).
	EventLeft
)

func (k EventKind) String() string {
	switch k {
	case EventMessage:
		return "message"
	case EventAction:
		return "action"
	case EventOwn:
		return "own"
	case EventJoined:
		return "joined"
	case EventLeft:
		return "left"
	}
	return "unknown"
}

// Event is something that happened on the bot's channel.
//
// By design an Event carries no information about who sent a message: no
// nick, username or host. Handlers (and through them, the language model)
// therefore cannot refer to or reveal anyone's identity, and they behave the
// same on anonymous and ordinary channels.
type Event struct {
	Kind EventKind
	Text string
	Time time.Time
}

// Responder lets a handler talk on the channel.
type Responder interface {
	// Say sends text to the channel after privacy filtering. It returns the
	// text that was actually sent, which may differ from the input.
	Say(text string) (string, error)
}

// Handler reacts to channel events. Events are delivered one at a time from
// a single goroutine, in order; a slow handler delays later events but never
// the IRC connection itself. Long-running work (such as a language model
// call) should still be done asynchronously so events are not dropped.
type Handler interface {
	HandleEvent(ctx context.Context, ev Event, r Responder)
}

// HandlerFunc adapts a function to the Handler interface.
type HandlerFunc func(ctx context.Context, ev Event, r Responder)

func (f HandlerFunc) HandleEvent(ctx context.Context, ev Event, r Responder) { f(ctx, ev, r) }

// Errors returned by Say.
var (
	ErrListenOnly = errors.New("listen-only mode: message not sent")
	ErrFiltered   = errors.New("message dropped by privacy filter")
	ErrNotJoined  = errors.New("not on the channel")
)
