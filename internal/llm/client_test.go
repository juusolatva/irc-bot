package llm

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testOpts() Options {
	return Options{Timeout: 2 * time.Second, Temperature: 0.7, MaxTokens: 100, RetryAfter: time.Minute}
}

func discard() *slog.Logger { return slog.New(slog.DiscardHandler) }

// fakeAPI answers chat completions with the given content (nil = null).
func fakeAPI(t *testing.T, status int, content *string, check func(*http.Request, chatRequest)) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/v1/chat/completions" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("bad request body: %v", err)
		}
		if check != nil {
			check(r, req)
		}
		w.WriteHeader(status)
		if status != http.StatusOK {
			w.Write([]byte(`{"error":{"message":"model not found"}}`))
			return
		}
		resp := map[string]any{"choices": []any{map[string]any{
			"message":       map[string]any{"role": "assistant", "content": content, "reasoning_content": "secret thoughts"},
			"finish_reason": "stop",
		}}}
		json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func ptr(s string) *string { return &s }

func TestComplete(t *testing.T) {
	srv, _ := fakeAPI(t, 200, ptr("<think>hmm</think>\nmoi vaan"), func(r *http.Request, req chatRequest) {
		if req.Model != "gemma" || req.ReasoningEffort != "none" || req.Stream || req.MaxTokens != 100 {
			t.Errorf("request = %+v", req)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer k" {
			t.Errorf("auth header = %q", got)
		}
		if len(req.Messages) != 2 || req.Messages[0].Role != "system" {
			t.Errorf("messages = %+v", req.Messages)
		}
	})
	c := NewClient([]Backend{{Name: "a", BaseURL: srv.URL + "/v1", Model: "gemma", APIKey: "k", ReasoningEffort: "none"}}, testOpts(), discard())
	res, err := c.Complete(context.Background(), []Message{{"system", "s"}, {"user", "u"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "moi vaan" || res.Backend != "a" {
		t.Errorf("result = %+v", res)
	}
}

func TestOmitsReasoningEffortWhenUnset(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var raw map[string]any
		json.NewDecoder(r.Body).Decode(&raw)
		if _, ok := raw["reasoning_effort"]; ok {
			t.Error("reasoning_effort sent although not configured")
		}
		w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer srv.Close()
	c := NewClient([]Backend{{BaseURL: srv.URL, Model: "m"}}, testOpts(), discard())
	if _, err := c.Complete(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
}

func TestNullContentIsEmptyAnswer(t *testing.T) {
	srv, _ := fakeAPI(t, 200, nil, nil)
	c := NewClient([]Backend{{BaseURL: srv.URL + "/v1", Model: "m"}}, testOpts(), discard())
	res, err := c.Complete(context.Background(), nil)
	if err != nil || res.Text != "" {
		t.Errorf("got %+v, %v; want empty answer", res, err)
	}
}

func TestFailoverAndSkip(t *testing.T) {
	bad, badCalls := fakeAPI(t, 500, nil, nil)
	good, goodCalls := fakeAPI(t, 200, ptr("varalta"), nil)
	c := NewClient([]Backend{
		{Name: "bad", BaseURL: bad.URL + "/v1", Model: "m"},
		{Name: "good", BaseURL: good.URL + "/v1", Model: "m"},
	}, testOpts(), discard())
	now := time.Unix(1000, 0)
	c.now = func() time.Time { return now }

	for i := 0; i < 3; i++ {
		res, err := c.Complete(context.Background(), nil)
		if err != nil || res.Backend != "good" || res.Text != "varalta" {
			t.Fatalf("call %d: %+v, %v", i, res, err)
		}
	}
	if badCalls.Load() != 1 {
		t.Errorf("failed backend called %d times, want 1 (then skipped)", badCalls.Load())
	}
	if goodCalls.Load() != 3 {
		t.Errorf("good backend called %d times", goodCalls.Load())
	}

	now = now.Add(2 * time.Minute)
	c.Complete(context.Background(), nil)
	if badCalls.Load() != 2 {
		t.Error("failed backend not retried after retry_after")
	}
}

func TestAllBackendsFail(t *testing.T) {
	bad, _ := fakeAPI(t, 404, nil, nil)
	c := NewClient([]Backend{
		{Name: "bad", BaseURL: bad.URL + "/v1", Model: "m"},
		{Name: "unreachable", BaseURL: "http://127.0.0.1:1/v1", Model: "m"},
	}, testOpts(), discard())
	_, err := c.Complete(context.Background(), nil)
	if !errors.Is(err, ErrNoBackend) {
		t.Fatalf("err = %v, want ErrNoBackend", err)
	}
	if want := "model not found"; !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not include server message", err)
	}
}

func TestTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(time.Second):
		}
	}))
	defer srv.Close()
	opts := testOpts()
	opts.Timeout = 100 * time.Millisecond
	c := NewClient([]Backend{{BaseURL: srv.URL, Model: "m"}}, opts, discard())
	start := time.Now()
	if _, err := c.Complete(context.Background(), nil); err == nil {
		t.Fatal("expected timeout error")
	}
	if time.Since(start) > 2*time.Second {
		t.Error("timeout not applied")
	}
}

func TestStripReasoning(t *testing.T) {
	tests := map[string]string{
		"moi":                      "moi",
		"<think>pohdin</think>moi": "moi",
		"<THINK>\nmonta\nriviä\n</THINK>\n\n moi ": "moi",
		"<thinking>x</thinking>a<think>y</think>b": "ab",
		"moi <think>kesken jäänyt pohdinta":        "moi",
		"<think>vain pohdintaa":                    "",
		"ajattelua ilman alkutagia</think>vastaus": "vastaus",
	}
	for in, want := range tests {
		if got := StripReasoning(in); got != want {
			t.Errorf("StripReasoning(%q) = %q, want %q", in, got, want)
		}
	}
}
