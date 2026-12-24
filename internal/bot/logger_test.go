package bot

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
)

func TestLogHandler(t *testing.T) {
	for kind, want := range map[EventKind]string{
		EventMessage:  "kind=message text=moi",
		EventAction:   "kind=action text=moi",
		EventOwn:      "kind=own text=moi",
		EventJoined:   "kind=joined\n",
		EventLeft:     "kind=left\n",
		EventKind(99): "kind=unknown\n",
	} {
		var logs bytes.Buffer
		LogHandler{Log: slog.New(slog.NewTextHandler(&logs, nil))}.HandleEvent(
			context.Background(), Event{Kind: kind, Text: "moi"}, nil)
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log = %q, want %q", logs.String(), want)
		}
	}
}
