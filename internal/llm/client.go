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
	Name            string
	BaseURL         string // including /v1
	Model           string
	APIKey          string
	ReasoningEffort string
}

// Options apply to every request.
type Options struct {
	Timeout     time.Duration
	Temperature float64
	MaxTokens   int
	RetryAfter  time.Duration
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
		backends:  backends,
		opts:      opts,
		http:      &http.Client{Transport: transport},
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
		text, err := c.complete(ctx, b, msgs)
		if err == nil {
			c.markUp(i)
			return Result{Text: StripReasoning(text), Backend: b.Name, Elapsed: time.Since(start)}, nil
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

func (c *Client) complete(ctx context.Context, b Backend, msgs []Message) (string, error) {
	body, err := json.Marshal(chatRequest{
		Model:           b.Model,
		Messages:        msgs,
		Temperature:     c.opts.Temperature,
		MaxTokens:       c.opts.MaxTokens,
		ReasoningEffort: b.ReasoningEffort,
	})
	if err != nil {
		return "", err
	}

	ctx, cancel := context.WithTimeout(ctx, c.opts.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.BaseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if b.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+b.APIKey)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return "", err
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
		return "", fmt.Errorf("HTTP %d: %s", resp.StatusCode, msg)
	}
	if jsonErr != nil {
		return "", fmt.Errorf("decoding response: %w", jsonErr)
	}
	if len(cr.Choices) == 0 {
		return "", errors.New("response has no choices")
	}
	ch := cr.Choices[0]
	if ch.Message.Content == nil {
		return "", nil
	}
	if ch.FinishReason == "length" {
		c.log.Debug("LLM answer hit max_tokens", "backend", b.Name)
	}
	return *ch.Message.Content, nil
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
