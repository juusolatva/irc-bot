package chat

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"ircbot/internal/bot"
	"ircbot/internal/config"
	"ircbot/internal/irctest"
)

// fakeLLM answers every request with the next answer in the list and
// records the prompts.
type fakeLLM struct {
	mu      sync.Mutex
	answers []string
	prompts [][]map[string]string
}

func (f *fakeLLM) serve(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []map[string]string `json:"messages"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		f.prompts = append(f.prompts, req.Messages)
		answer := "-"
		if len(f.answers) > 0 {
			answer, f.answers = f.answers[0], f.answers[1:]
		}
		f.mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{"content": answer}}},
		})
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/v1"
}

func (f *fakeLLM) promptCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.prompts)
}

type fakeResponder struct {
	mu   sync.Mutex
	said []string
	err  error
}

func (r *fakeResponder) Say(text string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.said = append(r.said, text)
	return text, r.err
}

func (r *fakeResponder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.said)
}

func newTestHandler(t *testing.T, llmURL string, mutate func(*config.Chat)) *Handler {
	t.Helper()
	cs := chatSettings()
	cs.MinDelay, cs.MaxDelay = 0, 0
	cs.ReplyChance, cs.QuestionChance = 0, 0
	if mutate != nil {
		mutate(&cs)
	}
	lc := config.Default().LLM
	lc.Timeout = 5 * time.Second
	lc.Backends = []config.LLMBackend{{Name: "fake", BaseURL: llmURL, Model: "m"}}
	h := New(cs, lc, slog.New(slog.DiscardHandler))
	h.rand = func() float64 { return 0.5 }
	return h
}

func ev(kind bot.EventKind, text string) bot.Event {
	return bot.Event{Kind: kind, Text: text, Time: time.Now()}
}

func TestHandlerRepliesToWakeWord(t *testing.T) {
	llm := &fakeLLM{answers: []string{"Sinä: no moi, kahvit on keitetty"}}
	h := newTestHandler(t, llm.serve(t), nil)
	r := &fakeResponder{}
	ctx := context.Background()

	h.HandleEvent(ctx, ev(bot.EventJoined, ""), r)
	h.HandleEvent(ctx, ev(bot.EventMessage, "huomenta"), r)
	h.HandleEvent(ctx, ev(bot.EventAction, "haukottelee"), r)
	if llm.promptCount() != 0 {
		t.Fatal("replied without a trigger")
	}
	h.HandleEvent(ctx, ev(bot.EventMessage, "onko kahvia?"), r)

	irctest.WaitFor(t, func() bool { return r.count() == 1 })
	if r.said[0] != "no moi, kahvit on keitetty" {
		t.Errorf("said %q", r.said[0])
	}
	user := llm.prompts[0][1]["content"]
	for _, want := range []string{"Joku: huomenta", "Joku: * haukottelee", "Joku: onko kahvia?", "osoitettu sinulle"} {
		if !strings.Contains(user, want) {
			t.Errorf("prompt lacks %q:\n%s", want, user)
		}
	}

	irctest.WaitFor(t, func() bool { return !h.Status().Busy })
	st := h.Status()
	if st.RepliesLastHour != 1 || st.Generated != 1 || st.LastBackend != "fake" {
		t.Errorf("status = %+v", st)
	}

	// The bot's own line (as echoed by the bot layer) goes into history.
	h.HandleEvent(ctx, ev(bot.EventOwn, "no moi, kahvit on keitetty"), r)
	h.mu.Lock()
	lines := h.history.Recent(time.Now())
	h.mu.Unlock()
	if last := lines[len(lines)-1]; !last.Own {
		t.Errorf("last history line = %+v, want own", last)
	}
}

func TestHandlerModelDeclines(t *testing.T) {
	llm := &fakeLLM{answers: []string{"-"}}
	h := newTestHandler(t, llm.serve(t), nil)
	r := &fakeResponder{}
	h.HandleEvent(context.Background(), ev(bot.EventMessage, "kahvi"), r)
	irctest.WaitFor(t, func() bool { return llm.promptCount() == 1 && !h.Status().Busy })
	if r.count() != 0 {
		t.Errorf("said %q although the model declined", r.said)
	}
	if st := h.Status(); st.Declined != 1 || st.RepliesLastHour != 0 {
		t.Errorf("status = %+v", st)
	}
}

func TestHandlerJudge(t *testing.T) {
	llm := &fakeLLM{answers: []string{"EI", "KYLLÄ", "totta"}}
	h := newTestHandler(t, llm.serve(t), func(c *config.Chat) {
		c.Judge = true
		c.ReplyChance = 1
		c.Cooldown = 0
	})
	r := &fakeResponder{}
	ctx := context.Background()

	h.HandleEvent(ctx, ev(bot.EventMessage, "sataa taas"), r)
	irctest.WaitFor(t, func() bool { return llm.promptCount() == 1 && !h.Status().Busy })
	if r.count() != 0 {
		t.Fatal("replied although the judge said no")
	}

	h.HandleEvent(ctx, ev(bot.EventMessage, "ja tuulee"), r)
	irctest.WaitFor(t, func() bool { return r.count() == 1 })
	if r.said[0] != "totta" {
		t.Errorf("said %q", r.said[0])
	}
	if !strings.Contains(llm.prompts[1][1]["content"], "KYLLÄ tai EI") {
		t.Error("second request was not the judge question")
	}
}

func TestHandlerListenOnlyCountsAsReply(t *testing.T) {
	llm := &fakeLLM{answers: []string{"joo"}}
	h := newTestHandler(t, llm.serve(t), nil)
	r := &fakeResponder{err: bot.ErrListenOnly}
	h.HandleEvent(context.Background(), ev(bot.EventMessage, "kahvi"), r)
	irctest.WaitFor(t, func() bool { return r.count() == 1 && !h.Status().Busy })
	if h.Status().RepliesLastHour != 1 {
		t.Error("listen-only reply not counted for pacing")
	}
}

func TestHandlerBackendDown(t *testing.T) {
	h := newTestHandler(t, "http://127.0.0.1:1/v1", nil)
	r := &fakeResponder{}
	h.HandleEvent(context.Background(), ev(bot.EventMessage, "kahvi"), r)
	irctest.WaitFor(t, func() bool { return h.Status().LastError != "" && !h.Status().Busy })
	if r.count() != 0 {
		t.Error("said something without a backend")
	}
}

func TestHandlerOneReplyAtATimeAndCancel(t *testing.T) {
	llm := &fakeLLM{answers: []string{"eka", "toka"}}
	h := newTestHandler(t, llm.serve(t), nil)
	block := make(chan struct{})
	h.sleep = func(ctx context.Context, d time.Duration) error {
		select {
		case <-block:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	r := &fakeResponder{}
	ctx := context.Background()

	h.HandleEvent(ctx, ev(bot.EventMessage, "kahvi"), r)
	irctest.WaitFor(t, func() bool { return h.Status().Busy })
	// A second trigger while busy is ignored.
	h.HandleEvent(ctx, ev(bot.EventMessage, "kahvi taas"), r)
	// Leaving the channel cancels the pending reply.
	h.HandleEvent(ctx, ev(bot.EventLeft, ""), r)
	irctest.WaitFor(t, func() bool { return !h.Status().Busy })
	close(block)
	time.Sleep(50 * time.Millisecond)
	if r.count() != 0 || llm.promptCount() != 0 {
		t.Errorf("cancelled reply still sent: said=%q prompts=%d", r.said, llm.promptCount())
	}
	if h.Status().HistoryLines != 0 {
		t.Error("history not cleared on leave")
	}
}

func TestHandlerSetEnabledAndReconfigure(t *testing.T) {
	llm := &fakeLLM{answers: []string{"moi"}}
	url := llm.serve(t)
	h := newTestHandler(t, url, nil)
	r := &fakeResponder{}

	h.SetEnabled(false)
	h.HandleEvent(context.Background(), ev(bot.EventMessage, "kahvi"), r)
	time.Sleep(50 * time.Millisecond)
	if llm.promptCount() != 0 {
		t.Fatal("disabled chat called the model")
	}

	cs := chatSettings()
	cs.MinDelay, cs.MaxDelay = 0, 0
	cs.WakeWords = []string{"tee"}
	lc := config.Default().LLM
	lc.Backends = []config.LLMBackend{{Name: "uusi", BaseURL: url, Model: "m2"}}
	h.Reconfigure(cs, lc)

	if st := h.Status(); !st.Enabled || st.Model != "uusi/m2" || st.WakeWords[0] != "tee" {
		t.Errorf("status after reconfigure = %+v", st)
	}
	h.HandleEvent(context.Background(), ev(bot.EventMessage, "teetä?"), r)
	irctest.WaitFor(t, func() bool { return r.count() == 1 })
}

func TestHandlerQueuesWakeWordWhileBusy(t *testing.T) {
	llm := &fakeLLM{answers: []string{"eka", "toka", "kolmas"}}
	h := newTestHandler(t, llm.serve(t), func(c *config.Chat) {
		c.ReplyChance, c.FollowUpChance = 1, 1
		c.Cooldown, c.ShortCooldown = 0, 0
	})
	// arm makes the next sleep (the "reading" delay) block until released.
	var mu sync.Mutex
	var blocker chan struct{}
	arm := func() chan struct{} {
		c := make(chan struct{})
		mu.Lock()
		blocker = c
		mu.Unlock()
		return c
	}
	h.sleep = func(ctx context.Context, d time.Duration) error {
		mu.Lock()
		b := blocker
		blocker = nil
		mu.Unlock()
		if b != nil {
			select {
			case <-b:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}
	r := &fakeResponder{}
	ctx := context.Background()

	// 1. A wake word arriving before the prompt snapshot is answered once.
	release := arm()
	h.HandleEvent(ctx, ev(bot.EventMessage, "sataa taas"), r)
	irctest.WaitFor(t, func() bool { return h.Status().Busy })
	h.HandleEvent(ctx, ev(bot.EventMessage, "kahvi, kuuletko?"), r)
	close(release)
	irctest.WaitFor(t, func() bool { return r.count() == 1 && !h.Status().Busy })
	time.Sleep(50 * time.Millisecond)
	if r.count() != 1 || llm.promptCount() != 1 {
		t.Fatalf("wake word seen by the first reply but answered again: %q", r.said)
	}

	// 2. A wake word arriving after the snapshot gets its own reply afterwards.
	release = arm()
	h.HandleEvent(ctx, ev(bot.EventMessage, "mitä nyt?"), r)
	irctest.WaitFor(t, func() bool { return h.Status().Busy })
	close(release)
	irctest.WaitFor(t, func() bool { return llm.promptCount() == 2 })
	h.HandleEvent(ctx, ev(bot.EventMessage, "kahvi hei"), r)
	deadline := time.Now().Add(3 * time.Second)
	for llm.promptCount() != 3 || r.count() != 3 {
		if time.Now().After(deadline) {
			t.Fatalf("prompts=%d said=%q status=%+v", llm.promptCount(), r.said, h.Status())
		}
		time.Sleep(5 * time.Millisecond)
	}
	llm.mu.Lock()
	defer llm.mu.Unlock()
	if !strings.Contains(llm.prompts[2][1]["content"], "Joku: kahvi hei") {
		t.Error("queued reply prompt lacks the wake-word line")
	}
}

// A wake word queued behind another reply is held to the same limits as any
// other; the short cooldown delays the answer instead of dropping it.
func TestQueuedWakeWordObeysLimits(t *testing.T) {
	const cooldown = 5 * time.Second
	tests := map[string]struct {
		mutate  func(*config.Chat)
		replies int
	}{
		"allowed":      {func(*config.Chat) {}, 2},
		"hourly limit": {func(c *config.Chat) { c.MaxRepliesPerHour = 1 }, 1},
		"chance":       {func(c *config.Chat) { c.WakeWordChance = 0 }, 1},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			llm := &fakeLLM{answers: []string{"eka", "toka"}}
			h := newTestHandler(t, llm.serve(t), func(c *config.Chat) {
				c.ReplyChance, c.WakeWordChance = 1, 1
				c.ShortCooldown = cooldown
				tt.mutate(c)
			})
			clock := &fakeClock{now: time.Now()}
			h.now, h.sleep = clock.Now, clock.Sleep
			ctx := context.Background()
			// The wake word arrives while the first reply is being sent,
			// after its prompt was made.
			r := &sayHook{}
			var said []time.Time
			r.hook = func() {
				said = append(said, clock.Now())
				if len(said) == 1 {
					h.HandleEvent(ctx, ev(bot.EventMessage, "kahvi hei"), r)
				}
			}
			h.HandleEvent(ctx, ev(bot.EventMessage, "sataa taas"), r)

			// finishReply starts the follow-up before it lets go of the
			// lock, so "not busy" means everything is done.
			irctest.WaitFor(t, func() bool { return !h.Status().Busy })
			if len(said) != tt.replies || llm.promptCount() != tt.replies {
				t.Fatalf("replies = %d, prompts = %d, want %d", len(said), llm.promptCount(), tt.replies)
			}
			if len(said) == 2 && said[1].Sub(said[0]) < cooldown {
				t.Errorf("answered after %v, want at least %v", said[1].Sub(said[0]), cooldown)
			}
		})
	}
}

// fakeClock is a clock that only Sleep moves.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(max(0, d))
	return ctx.Err()
}

// sayHook calls hook for every line said.
type sayHook struct{ hook func() }

func (r *sayHook) Say(text string) (string, error) {
	r.hook()
	return text, nil
}

func TestHandlerWarmUp(t *testing.T) {
	f := &fakeLLM{}
	url := f.serve(t)
	h := newTestHandler(t, url, nil)
	ctx := context.Background()

	// The test backend has no warm_up: nothing is sent.
	<-h.WarmUp(ctx)
	if f.promptCount() != 0 {
		t.Fatal("warmed up a backend without warm_up")
	}

	lc := config.Default().LLM
	lc.Timeout = 5 * time.Second
	lc.Backends = []config.LLMBackend{{Name: "fake", BaseURL: url, Model: "m", WarmUp: true}}
	cs := chatSettings()
	cs.Enabled = false
	h.Reconfigure(cs, lc)
	<-h.WarmUp(ctx)
	if f.promptCount() != 0 {
		t.Fatal("warmed up while chat is disabled")
	}

	h.SetEnabled(true)
	<-h.WarmUp(ctx)
	if f.promptCount() != 1 {
		t.Fatalf("warm-up requests = %d, want 1", f.promptCount())
	}
}

func TestHandlerRetriesGarbledReply(t *testing.T) {
	llm := &fakeLLM{answers: []string{"aika kovaa मीटtiä", "aika kovaa lihaa"}}
	h := newTestHandler(t, llm.serve(t), nil)
	r := &fakeResponder{}
	ctx := context.Background()

	h.HandleEvent(ctx, ev(bot.EventMessage, "kahvia ja pihviä"), r)
	irctest.WaitFor(t, func() bool { return r.count() == 1 })
	if r.said[0] != "aika kovaa lihaa" || llm.promptCount() != 2 {
		t.Errorf("said %q after %d requests", r.said[0], llm.promptCount())
	}
}

func TestHandlerDropsReplyGarbledTwice(t *testing.T) {
	llm := &fakeLLM{answers: []string{"kovaa मीटtiä", "привет kahvi"}}
	h := newTestHandler(t, llm.serve(t), nil)
	r := &fakeResponder{}
	ctx := context.Background()

	h.HandleEvent(ctx, ev(bot.EventMessage, "kahvia?"), r)
	irctest.WaitFor(t, func() bool { return !h.Status().Busy && llm.promptCount() == 2 })
	if r.count() != 0 {
		t.Errorf("sent a garbled reply: %q", r.said)
	}
	if st := h.Status(); st.Declined != 1 {
		t.Errorf("declined = %d, want 1", st.Declined)
	}
}

func TestHandlerSendFailures(t *testing.T) {
	for _, tt := range []struct {
		err      error
		filtered int64
	}{
		{bot.ErrFiltered, 1},
		{bot.ErrNotJoined, 0},
	} {
		llm := &fakeLLM{answers: []string{"joo"}}
		h := newTestHandler(t, llm.serve(t), nil)
		r := &fakeResponder{err: tt.err}
		h.HandleEvent(context.Background(), ev(bot.EventMessage, "kahvi"), r)
		irctest.WaitFor(t, func() bool { return r.count() == 1 && !h.Status().Busy })
		if st := h.Status(); st.Filtered != tt.filtered || st.RepliesLastHour != 0 {
			t.Errorf("%v: status = %+v, want filtered %d and no reply counted", tt.err, st, tt.filtered)
		}
	}
}

func TestHandlerJudgeErrorMeansNo(t *testing.T) {
	// Fails the judge's question, but would answer a request for a reply.
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "KYLLÄ tai EI") {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Write([]byte(`{"choices":[{"message":{"content":"joo"}}]}`))
	}))
	defer srv.Close()
	h := newTestHandler(t, srv.URL, func(c *config.Chat) {
		c.Judge = true
		c.ReplyChance = 1
	})
	lc := config.Default().LLM
	lc.RetryAfter = 0 // keep using the backend after the failure
	lc.Backends = []config.LLMBackend{{Name: "fake", BaseURL: srv.URL, Model: "m"}}
	h.Reconfigure(h.settings, lc)

	r := &fakeResponder{}
	h.HandleEvent(context.Background(), ev(bot.EventMessage, "sataa taas"), r)
	irctest.WaitFor(t, func() bool { return h.Status().LastError != "" && !h.Status().Busy })
	if n := requests.Load(); n != 1 || r.count() != 0 {
		t.Errorf("%d requests, said %q; want only the judge request and no reply", n, r.said)
	}
}

// Turning chat off while the bot is "typing" drops the finished reply.
func TestHandlerDisableWhileTyping(t *testing.T) {
	llm := &fakeLLM{answers: []string{"joo"}}
	h := newTestHandler(t, llm.serve(t), func(c *config.Chat) {
		c.MaxDelay = time.Hour
		c.TypingSpeed = 0.001
	})
	r := &fakeResponder{}
	h.HandleEvent(context.Background(), ev(bot.EventMessage, "kahvi"), r)
	irctest.WaitFor(t, func() bool { return h.Status().Generated == 1 })
	h.SetEnabled(false)
	irctest.WaitFor(t, func() bool { return !h.Status().Busy })
	if r.count() != 0 {
		t.Errorf("said %q after chat was turned off", r.said)
	}
	if st := h.Status(); st.LastError != "" {
		t.Errorf("cancelling was recorded as an error: %q", st.LastError)
	}
}

func TestHandlerSystemPromptUsesPersona(t *testing.T) {
	h := newTestHandler(t, "http://127.0.0.1:1/v1", func(c *config.Chat) { c.Persona = "Olet merirosvo." })
	if got := h.SystemPrompt(); !strings.Contains(got, "Olet merirosvo.") {
		t.Errorf("prompt lacks the persona:\n%s", got)
	}
}

func TestSleepCtx(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // fake clock
		start := time.Now()
		if err := sleepCtx(t.Context(), time.Minute); err != nil {
			t.Errorf("sleepCtx = %v", err)
		}
		if d := time.Since(start); d != time.Minute {
			t.Errorf("slept %v, want 1m", d)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		for _, d := range []time.Duration{0, time.Hour} {
			if err := sleepCtx(ctx, d); !errors.Is(err, context.Canceled) {
				t.Errorf("sleepCtx(cancelled, %v) = %v, want context.Canceled", d, err)
			}
		}
	})
}
