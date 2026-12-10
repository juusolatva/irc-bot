package bot

import (
	"context"
	"log/slog"
)

// LogHandler writes channel events to the log. It is useful on its own in
// phase 1 to check that the bot sees the channel, and in listen-only mode
// for following the conversation.
type LogHandler struct {
	Log *slog.Logger
}

func (h LogHandler) HandleEvent(_ context.Context, ev Event, _ Responder) {
	switch ev.Kind {
	case EventMessage, EventAction, EventOwn:
		h.Log.Info("channel", "kind", ev.Kind.String(), "text", ev.Text)
	default:
		h.Log.Info("channel", "kind", ev.Kind.String())
	}
}
