package chat

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"
	"unicode/utf8"

	"ircbot/internal/bot"
	"ircbot/internal/config"
	"ircbot/internal/llm"
)

// Handler is the chatbot. It implements bot.Handler.
type Handler struct {
	log *slog.Logger

	// Replaceable in tests.
	now   func() time.Time
	rand  func() float64
	sleep func(ctx context.Context, d time.Duration) error

	mu       sync.Mutex
	settings config.Chat
	client   *llm.Client
	model    string
	history  *History
	gate     *Gate
	busy     bool
	warming  bool
	cancel   context.CancelFunc // cancels the pending reply
	stats    stats

	seq       uint64 // last assigned Line.Seq
	seenSeq   uint64 // newest line included in a reply prompt
	queuedSeq uint64 // wake-word line that arrived while busy (0 = none)
}

type stats struct {
	lastBackend string
	lastLatency time.Duration
	lastError   string
	lastErrorAt time.Time
	generated   int64
	declined    int64 // model answered "-" or nothing
	filtered    int64
}

// New creates the chatbot from the [chat] and [llm] configuration.
func New(chatCfg config.Chat, llmCfg config.LLM, log *slog.Logger) *Handler {
	h := &Handler{
		log:   log,
		now:   time.Now,
		rand:  rand.Float64,
		sleep: sleepCtx,
	}
	h.history = NewHistory(chatCfg.HistoryLines, chatCfg.HistoryMaxAge)
	h.gate = NewGate(func() float64 { return h.rand() })
	h.Reconfigure(chatCfg, llmCfg)
	return h
}

// Reconfigure applies new settings at runtime. History and reply statistics
// are kept.
func (h *Handler) Reconfigure(chatCfg config.Chat, llmCfg config.LLM) {
	backends := make([]llm.Backend, len(llmCfg.Backends))
	for i, b := range llmCfg.Backends {
		backends[i] = llm.Backend{
			Name: b.Name, BaseURL: b.BaseURL, Model: b.Model,
			APIKey: b.APIKey, ReasoningEffort: b.ReasoningEffort,
			WarmUp: b.WarmUp, TTL: b.TTL,
		}
	}
	client := llm.NewClient(backends, llm.Options{
		Timeout:     llmCfg.Timeout,
		Temperature: llmCfg.Temperature,
		MaxTokens:   llmCfg.MaxTokens,
		RetryAfter:  llmCfg.RetryAfter,

		Reasoning:          llmCfg.Reasoning,
		ReasoningMaxTokens: llmCfg.ReasoningMaxTokens,
	}, h.log.With("component", "llm"))

	model := ""
	if len(backends) > 0 {
		model = backends[0].Name + "/" + backends[0].Model
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	h.settings = chatCfg
	h.client = client
	h.model = model
	h.history.Configure(chatCfg.HistoryLines, chatCfg.HistoryMaxAge)
}

// WarmUp loads the model in the background on the backends that have
// warm_up set, so the first reply doesn't wait for it. It does nothing when
// chat is disabled, no backend has warm_up, or a warm-up is already running.
// The returned channel is closed when the warm-up is done (at once if none
// was started).
func (h *Handler) WarmUp(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	h.mu.Lock()
	client, enabled, warming := h.client, h.settings.Enabled, h.warming
	start := enabled && !warming && client.HasWarmUp()
	if start {
		h.warming = true
	}
	h.mu.Unlock()
	if !start {
		close(done)
		return done
	}
	go func() {
		defer close(done)
		client.WarmUp(ctx)
		h.mu.Lock()
		h.warming = false
		h.mu.Unlock()
	}()
	return done
}

// SetEnabled turns replying on or off at runtime. When turned off, a reply
// being prepared is cancelled.
func (h *Handler) SetEnabled(on bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.settings.Enabled = on
	if !on && h.cancel != nil {
		h.cancel()
	}
	h.log.Info("chat enabled changed", "enabled", on)
}

// Status is a snapshot for the control interface.
type Status struct {
	Enabled         bool      `json:"enabled"`
	Model           string    `json:"model"`
	WakeWords       []string  `json:"wake_words"`
	Busy            bool      `json:"busy"`
	HistoryLines    int       `json:"history_lines"`
	RepliesLastHour int       `json:"replies_last_hour"`
	MaxPerHour      int       `json:"max_replies_per_hour"`
	LastReply       time.Time `json:"last_reply,omitzero"`
	LastBackend     string    `json:"last_backend,omitempty"`
	LastLatency     string    `json:"last_latency,omitempty"`
	LastError       string    `json:"last_error,omitempty"`
	LastErrorAt     time.Time `json:"last_error_at,omitzero"`
	Generated       int64     `json:"generated"`
	Declined        int64     `json:"declined"`
	Filtered        int64     `json:"filtered"`
}

// Status returns the current state.
func (h *Handler) Status() Status {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := Status{
		Enabled:         h.settings.Enabled,
		Model:           h.model,
		WakeWords:       h.settings.WakeWords,
		Busy:            h.busy,
		HistoryLines:    h.history.Len(),
		RepliesLastHour: h.gate.RepliesLastHour(h.now()),
		MaxPerHour:      h.settings.MaxRepliesPerHour,
		LastReply:       h.gate.LastReply(),
		LastBackend:     h.stats.lastBackend,
		LastError:       h.stats.lastError,
		LastErrorAt:     h.stats.lastErrorAt,
		Generated:       h.stats.generated,
		Declined:        h.stats.declined,
		Filtered:        h.stats.filtered,
	}
	if h.stats.lastLatency > 0 {
		st.LastLatency = h.stats.lastLatency.Round(100 * time.Millisecond).String()
	}
	return st
}

// SystemPrompt returns the system prompt built from the current settings.
func (h *Handler) SystemPrompt() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return SystemPrompt(PromptFrom(h.settings))
}

// HandleEvent implements bot.Handler. It never blocks on the model.
func (h *Handler) HandleEvent(ctx context.Context, ev bot.Event, r bot.Responder) {
	h.mu.Lock()
	defer h.mu.Unlock()

	switch ev.Kind {
	case bot.EventMessage, bot.EventAction:
		h.seq++
		h.history.Add(Line{Action: ev.Kind == bot.EventAction, Text: ev.Text, Time: ev.Time, Seq: h.seq})
		if h.busy {
			// Someone addressing the bot must not be ignored just because a
			// reply is being prepared: answer afterwards unless the reply in
			// progress already saw this line.
			if h.settings.Enabled && HasWakeWord(ev.Text, h.settings.WakeWords) {
				h.queuedSeq = h.seq
				h.log.Debug("wake word while busy, queued")
			}
			return
		}
		trigger, reason := h.gate.Decide(&h.settings, ev.Text, h.now())
		if trigger == TriggerNone {
			h.log.Debug("not replying", "reason", reason)
			return
		}
		h.startReply(ctx, replyJob{trigger: trigger}, r)

	case bot.EventOwn:
		h.seq++
		h.history.Add(Line{Own: true, Text: ev.Text, Time: ev.Time, Seq: h.seq})

	case bot.EventLeft, bot.EventJoined:
		// A new session on the channel: old context no longer applies.
		h.history.Clear()
		h.queuedSeq = 0
		if h.cancel != nil {
			h.cancel()
		}
	}
}

// replyJob is a reply the gate has allowed.
type replyJob struct {
	trigger  Trigger
	minDelay time.Duration // wait at least this long before reading the channel
}

// startReply launches a reply goroutine. h.mu must be held.
func (h *Handler) startReply(ctx context.Context, job replyJob, r bot.Responder) {
	h.busy = true
	rctx, cancel := context.WithCancel(ctx)
	h.cancel = cancel
	h.log.Info("preparing reply", "trigger", job.trigger)
	go h.reply(ctx, rctx, job, r)
}

// reply prepares and sends one reply. parent is the bot's context, used to
// start a queued follow-up reply; ctx is cancelled to abandon this reply.
func (h *Handler) reply(parent, ctx context.Context, job replyJob, r bot.Responder) {
	defer h.finishReply(parent, ctx, r)

	h.mu.Lock()
	s := h.settings
	client := h.client
	h.mu.Unlock()

	start := h.now()
	// "Reading" time before answering; new lines may arrive meanwhile and
	// are included in the prompt.
	readDelay := max(job.minDelay, time.Duration(float64(s.MinDelay)*(1+0.5*h.rand())))
	if err := h.sleep(ctx, readDelay); err != nil {
		return
	}

	h.mu.Lock()
	lines := h.history.Recent(h.now())
	if len(lines) > 0 {
		h.seenSeq = max(h.seenSeq, lines[len(lines)-1].Seq)
	}
	h.mu.Unlock()

	if s.Judge && (job.trigger == TriggerRandom || job.trigger == TriggerQuestion) && !h.judgeApproves(ctx, client, s, lines) {
		return
	}

	res, text, err := h.generate(ctx, client, s, ReplyMessages(PromptFrom(s), lines, job.trigger))
	if err != nil {
		h.recordError(err)
		return
	}
	h.recordGenerated(res, text)
	if text == "" {
		h.log.Info("model chose not to reply", "backend", res.Backend)
		return
	}

	// "Typing" time, proportional to the length, within max_delay overall.
	typing := time.Duration(float64(utf8.RuneCountInString(text)) / s.TypingSpeed * float64(time.Second) * (0.8 + 0.4*h.rand()))
	target := min(readDelay+typing, s.MaxDelay)
	if wait := target - h.now().Sub(start); wait > 0 {
		if err := h.sleep(ctx, wait); err != nil {
			return
		}
	}
	h.send(r, text)
}

// finishReply ends a reply started by startReply, and starts a follow-up
// reply if a wake word arrived after the lines this reply was based on and the
// reply limits allow it.
func (h *Handler) finishReply(parent, ctx context.Context, r bot.Responder) {
	// Check before releasing our own context below, which cancels it.
	abandoned := ctx.Err() != nil
	h.mu.Lock()
	defer h.mu.Unlock()
	h.busy = false
	if h.cancel != nil {
		h.cancel()
		h.cancel = nil
	}
	queued := h.queuedSeq > h.seenSeq
	h.queuedSeq = 0
	if !queued || abandoned || parent.Err() != nil {
		return
	}
	trigger, wait, reason := h.gate.DecideQueued(&h.settings, h.now())
	if trigger == TriggerNone {
		h.log.Debug("not replying to the queued wake word", "reason", reason)
		return
	}
	h.startReply(parent, replyJob{trigger: trigger, minDelay: wait}, r)
}

// judgeApproves asks the model whether replying to lines is a good idea.
// Errors count as no.
func (h *Handler) judgeApproves(ctx context.Context, client *llm.Client, s config.Chat, lines []Line) bool {
	res, err := client.Complete(ctx, JudgeMessages(PromptFrom(s), lines))
	if err != nil {
		h.recordError(err)
		return false
	}
	if !JudgeSaysYes(res.Text) {
		h.log.Info("judge decided not to reply")
		return false
	}
	return true
}

// recordGenerated updates the statistics after the model has answered;
// an empty text means it declined to reply.
func (h *Handler) recordGenerated(res llm.Result, text string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stats.lastBackend = res.Backend
	h.stats.lastLatency = res.Elapsed
	if text == "" {
		h.stats.declined++
	} else {
		h.stats.generated++
	}
}

// send says the reply on the channel and records the outcome.
func (h *Handler) send(r bot.Responder, text string) {
	_, err := r.Say(text)
	switch {
	case err == nil, errors.Is(err, bot.ErrListenOnly):
		// In listen-only mode the reply counts as sent, so the pacing seen
		// in the log matches what would happen live.
		h.mu.Lock()
		h.gate.Record(h.now())
		h.mu.Unlock()
	case errors.Is(err, bot.ErrFiltered):
		h.mu.Lock()
		h.stats.filtered++
		h.mu.Unlock()
	default:
		h.log.Warn("could not send reply", "err", err)
	}
}

func (h *Handler) recordError(err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	h.log.Warn("LLM request failed", "err", err)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stats.lastError = err.Error()
	h.stats.lastErrorAt = h.now()
}

// generate asks for a reply and cleans it. A reply with letters from an
// unexpected script is garbled; the model is asked once more, and if that
// answer is garbled too, the reply is empty (the bot says nothing).
func (h *Handler) generate(ctx context.Context, client *llm.Client, s config.Chat, msgs []llm.Message) (llm.Result, string, error) {
	var res llm.Result
	for attempt := 1; attempt <= 2; attempt++ {
		var err error
		res, err = client.Complete(ctx, msgs)
		if err != nil {
			return res, "", err
		}
		text := CleanReply(res.Text, s.MaxReplyChars)
		r, foreign := ForeignLetter(text, s.AllowedScripts)
		if !foreign {
			return res, text, nil
		}
		// The text is model output about the channel; only log it at debug.
		h.log.Info("reply has letters from an unexpected script",
			"char", string(r), "attempt", attempt, "backend", res.Backend)
		h.log.Debug("garbled reply text", "text", text)
	}
	return res, "", nil
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
