// Package llm is a small client for OpenAI-compatible chat completion APIs
// such as Ollama and LM Studio. Several backends can be configured; they are
// tried in order, and a backend that fails is skipped for a while.
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Message is one chat message.
type Message struct {
	Role    string `json:"role"` // "system", "user" or "assistant"
	Content string `json:"content"`
}

// Backend is one OpenAI-compatible server and model.
type Backend struct {
	Name    string
	BaseURL string // including /v1
	Model   string
	APIKey  string
	// ReasoningEffort is sent as reasoning_effort when Options.Reasoning is
	// on ("" = not sent: the model's default). "none" means this backend
	// never reasons.
	ReasoningEffort string
	// WarmUp makes WarmUp load this backend's model ahead of the first reply.
	WarmUp bool
	// TTL, when set, is sent as LM Studio's "ttl" field: how long the server
	// keeps a model it loaded on demand while idle. Whole seconds.
	TTL time.Duration
}

// Options apply to every request.
type Options struct {
	Timeout     time.Duration
	Temperature float64
	MaxTokens   int
	RetryAfter  time.Duration
	// Reasoning lets models "think" before answering. Off sends
	// reasoning_effort "none" to every backend.
	Reasoning bool
	// ReasoningMaxTokens replaces MaxTokens when Reasoning is on: the
	// thinking counts against the limit.
	ReasoningMaxTokens int
}

// ErrNoBackend is returned when every backend failed or is being skipped.
var ErrNoBackend = errors.New("no LLM backend available")

const maxResponseBytes = 1 << 20

// Client sends chat completion requests. It is safe for concurrent use.
type Client struct {
	backends []Backend
	opts     Options
	http     *http.Client
	log      *slog.Logger

	mu        sync.Mutex
	downUntil map[int]time.Time
	now       func() time.Time
}

// NewClient creates a client for the given backends, tried in order.
func NewClient(backends []Backend, opts Options, log *slog.Logger) *Client {
	transport := &http.Transport{
		Proxy:               nil, // local servers; never route prompts through a proxy
		DialContext:         (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		MaxIdleConnsPerHost: 2,
		IdleConnTimeout:     5 * time.Minute,
	}
	return &Client{
		backends: backends,
		opts:     opts,
		http: &http.Client{
			Transport: transport,
			// A redirect would send the prompt, and on the same host the API
			// key too, to an address the config never allowed (such as plain
			// HTTP). The redirect response is reported as an error instead.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		log:       log,
		downUntil: make(map[int]time.Time),
		now:       time.Now,
	}
}

// Result is a completion and the backend that produced it.
type Result struct {
	Text    string
	Backend string
	Elapsed time.Duration
}

// Complete returns the model's answer with any reasoning removed. An empty
// Text with a nil error means the model produced no answer.
func (c *Client) Complete(ctx context.Context, msgs []Message) (Result, error) {
	var errs []error
	for i, b := range c.backends {
		if c.isDown(i) {
			continue
		}
		start := time.Now()
		text, finish, err := c.complete(ctx, b, msgs, c.maxTokens())
		if err == nil {
			c.markUp(i)
			text = StripReasoning(text)
			if finish == "length" && text == "" {
				c.log.Warn("the token limit ran out before the model wrote a reply",
					"backend", b.Name, "hint", c.tokenLimitHint())
			}
			return Result{Text: text, Backend: b.Name, Elapsed: time.Since(start)}, nil
		}
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		c.log.Warn("LLM backend failed", "backend", b.Name, "err", err)
		c.markDown(i)
		errs = append(errs, fmt.Errorf("%s: %w", b.Name, err))
	}
	return Result{}, errors.Join(append([]error{ErrNoBackend}, errs...)...)
}

// warmUpMessages is the smallest useful request: it makes the server load
// the model and costs one generated token.
var warmUpMessages = []Message{{Role: "user", Content: "ok"}}

// WarmUp asks each backend that has WarmUp set to load its model now, so the
// first reply doesn't wait for it. Unlike Complete it never falls back to
// other backends, so it never loads a model on a server that wasn't chosen
// for it, and a failure doesn't mark the backend down. It returns how many
// backends answered.
func (c *Client) WarmUp(ctx context.Context) int {
	ok := 0
	for _, b := range c.backends {
		if !b.WarmUp {
			continue
		}
		start := time.Now()
		if _, _, err := c.complete(ctx, b, warmUpMessages, 1); err != nil {
			if ctx.Err() != nil {
				return ok
			}
			c.log.Warn("model warm-up failed", "backend", b.Name, "err", err)
			continue
		}
		ok++
		c.log.Info("model warmed up", "backend", b.Name, "model", b.Model,
			"elapsed", time.Since(start).Round(time.Millisecond))
	}
	return ok
}

// HasWarmUp reports whether any backend has WarmUp set.
func (c *Client) HasWarmUp() bool {
	for _, b := range c.backends {
		if b.WarmUp {
			return true
		}
	}
	return false
}

func (c *Client) maxTokens() int {
	if c.opts.Reasoning {
		return c.opts.ReasoningMaxTokens
	}
	return c.opts.MaxTokens
}

func (c *Client) tokenLimitHint() string {
	if c.opts.Reasoning {
		return "the thinking used it up; raise llm.reasoning_max_tokens or lower reasoning_effort"
	}
	return "raise llm.max_tokens; if the model thinks anyway, turn thinking off for it in the server"
}

// reasoningEffort is the reasoning_effort value to send to b ("" = not sent).
func (c *Client) reasoningEffort(b Backend) string {
	if !c.opts.Reasoning || b.ReasoningEffort == "none" {
		return "none"
	}
	return b.ReasoningEffort
}

func (c *Client) isDown(i int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now().Before(c.downUntil[i])
}

func (c *Client) markDown(i int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.downUntil[i] = c.now().Add(c.opts.RetryAfter)
}

func (c *Client) markUp(i int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.downUntil, i)
}

type chatRequest struct {
	Model           string    `json:"model"`
	Messages        []Message `json:"messages"`
	Temperature     float64   `json:"temperature"`
	MaxTokens       int       `json:"max_tokens,omitempty"`
	Stream          bool      `json:"stream"`
	ReasoningEffort string    `json:"reasoning_effort,omitempty"`
	TTL             int64     `json:"ttl,omitempty"` // seconds; LM Studio only
}

type chatResponse struct {
	Choices []struct {
		Message struct {
			Content *string `json:"content"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// complete sends one request and returns the raw answer and finish reason.
func (c *Client) complete(ctx context.Context, b Backend, msgs []Message, maxTokens int) (text, finish string, err error) {
	body, err := json.Marshal(chatRequest{
		Model:           b.Model,
		Messages:        msgs,
		Temperature:     c.opts.Temperature,
		MaxTokens:       maxTokens,
		ReasoningEffort: c.reasoningEffort(b),
		TTL:             int64(b.TTL / time.Second),
	})
	if err != nil {
		return "", "", err
	}

	ctx, cancel := context.WithTimeout(ctx, c.opts.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.BaseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if b.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+b.APIKey)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return "", "", err
	}

	var cr chatResponse
	jsonErr := json.Unmarshal(data, &cr)
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(data))
		if jsonErr == nil && cr.Error != nil {
			msg = cr.Error.Message
		}
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return "", "", fmt.Errorf("HTTP %d: %s", resp.StatusCode, msg)
	}
	if jsonErr != nil {
		return "", "", fmt.Errorf("decoding response: %w", jsonErr)
	}
	if len(cr.Choices) == 0 {
		return "", "", errors.New("response has no choices")
	}
	ch := cr.Choices[0]
	if ch.Message.Content == nil {
		return "", ch.FinishReason, nil
	}
	return *ch.Message.Content, ch.FinishReason, nil
}

var (
	thinkBlockRe = regexp.MustCompile(`(?is)<(think|thinking|reasoning)>.*?</(think|thinking|reasoning)>`)
	thinkOpenRe  = regexp.MustCompile(`(?is)<(think|thinking|reasoning)>.*$`)
)

// StripReasoning removes <think>...</think> style blocks that some models
// put into the answer. An unclosed block (cut off by max_tokens) removes
// everything after it.
func StripReasoning(s string) string {
	s = thinkBlockRe.ReplaceAllString(s, "")
	s = thinkOpenRe.ReplaceAllString(s, "")
	// A stray closing tag means everything before it was reasoning.
	if i := strings.LastIndex(strings.ToLower(s), "</think>"); i >= 0 {
		s = s[i+len("</think>"):]
	}
	return strings.TrimSpace(s)
}
