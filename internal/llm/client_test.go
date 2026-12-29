package llm

import (
	"bytes"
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

func TestOmitsUnsetFields(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var raw map[string]any
		json.NewDecoder(r.Body).Decode(&raw)
		for _, k := range []string{"reasoning_effort", "ttl"} {
			if _, ok := raw[k]; ok {
				t.Errorf("%s sent although not configured", k)
			}
		}
		w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer srv.Close()
	// With reasoning on and no effort set, the model's default applies.
	opts := testOpts()
	opts.Reasoning = true
	c := NewClient([]Backend{{BaseURL: srv.URL, Model: "m"}}, opts, discard())
	if _, err := c.Complete(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
}

func TestReasoningSwitch(t *testing.T) {
	tests := []struct {
		name       string
		reasoning  bool
		effort     string
		wantEffort string
		wantMax    int
	}{
		{"off overrides effort", false, "high", "none", 100},
		{"off without effort", false, "", "none", 100},
		{"on uses effort", true, "low", "low", 1000},
		{"on but backend never reasons", true, "none", "none", 1000},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _ := fakeAPI(t, 200, ptr("ok"), func(_ *http.Request, req chatRequest) {
				if req.ReasoningEffort != tt.wantEffort || req.MaxTokens != tt.wantMax {
					t.Errorf("reasoning_effort %q, max_tokens %d; want %q, %d",
						req.ReasoningEffort, req.MaxTokens, tt.wantEffort, tt.wantMax)
				}
			})
			opts := testOpts()
			opts.Reasoning = tt.reasoning
			opts.ReasoningMaxTokens = 1000
			c := NewClient([]Backend{{BaseURL: srv.URL + "/v1", Model: "m", ReasoningEffort: tt.effort}}, opts, discard())
			if _, err := c.Complete(context.Background(), nil); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSendsTTLWhenSet(t *testing.T) {
	srv, _ := fakeAPI(t, 200, ptr("ok"), func(_ *http.Request, req chatRequest) {
		if req.TTL != 14400 {
			t.Errorf("ttl = %d, want 14400", req.TTL)
		}
	})
	c := NewClient([]Backend{{BaseURL: srv.URL + "/v1", Model: "m", TTL: 4 * time.Hour}}, testOpts(), discard())
	if _, err := c.Complete(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
}

func TestWarmUpOnlyMarkedBackends(t *testing.T) {
	shared, sharedCalls := fakeAPI(t, 200, ptr("ok"), nil)
	own, ownCalls := fakeAPI(t, 200, ptr("ok"), func(_ *http.Request, req chatRequest) {
		if req.MaxTokens != 1 || req.Model != "own" || req.TTL != 600 {
			t.Errorf("warm-up request = %+v", req)
		}
	})
	c := NewClient([]Backend{
		{Name: "shared", BaseURL: shared.URL + "/v1", Model: "m"},
		{Name: "own", BaseURL: own.URL + "/v1", Model: "own", WarmUp: true, TTL: 10 * time.Minute},
	}, testOpts(), discard())
	if !c.HasWarmUp() {
		t.Error("HasWarmUp() = false")
	}
	if n := c.WarmUp(context.Background()); n != 1 {
		t.Errorf("WarmUp() = %d, want 1", n)
	}
	if sharedCalls.Load() != 0 || ownCalls.Load() != 1 {
		t.Errorf("calls: shared %d, own %d; want 0, 1", sharedCalls.Load(), ownCalls.Load())
	}
}

func TestWarmUpFailureNeitherFallsBackNorMarksDown(t *testing.T) {
	own, ownCalls := fakeAPI(t, 500, nil, nil)
	shared, sharedCalls := fakeAPI(t, 200, ptr("moi"), nil)
	c := NewClient([]Backend{
		{Name: "own", BaseURL: own.URL + "/v1", Model: "m", WarmUp: true},
		{Name: "shared", BaseURL: shared.URL + "/v1", Model: "m"},
	}, testOpts(), discard())
	if n := c.WarmUp(context.Background()); n != 0 {
		t.Errorf("WarmUp() = %d, want 0", n)
	}
	if sharedCalls.Load() != 0 {
		t.Fatal("warm-up fell back to the shared backend")
	}
	// The failed warm-up must not mark the backend down: the next reply still
	// tries it first.
	if _, err := c.Complete(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if ownCalls.Load() != 2 {
		t.Errorf("own backend calls = %d, want 2", ownCalls.Load())
	}
}

func TestNoWarmUpByDefault(t *testing.T) {
	srv, calls := fakeAPI(t, 200, ptr("ok"), nil)
	c := NewClient([]Backend{{BaseURL: srv.URL + "/v1", Model: "m"}}, testOpts(), discard())
	if c.HasWarmUp() || c.WarmUp(context.Background()) != 0 || calls.Load() != 0 {
		t.Error("backend without warm_up was warmed up")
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

func TestBadResponses(t *testing.T) {
	long := strings.Repeat("x", 300)
	tests := map[string]struct {
		status  int
		body    string
		want    string
		notWant string
	}{
		"not JSON":        {200, "<html>", "decoding response", ""},
		"no choices":      {200, `{"choices":[]}`, "no choices", ""},
		"long error body": {500, long, "HTTP 500: " + long[:200], long[:201]},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				w.Write([]byte(tt.body))
			}))
			defer srv.Close()
			c := NewClient([]Backend{{Name: "a", BaseURL: srv.URL, Model: "m"}}, testOpts(), discard())
			_, err := c.Complete(context.Background(), []Message{{"user", "u"}})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.want)
			}
			if tt.notWant != "" && strings.Contains(err.Error(), tt.notWant) {
				t.Error("error message was not shortened")
			}
		})
	}
}

// When the token limit runs out before any reply, the log says which
// setting to change.
func TestTokenLimitHint(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"choices":[{"message":{"content":"<think>hmm"},"finish_reason":"length"}]}`))
	}))
	defer srv.Close()
	for reasoning, want := range map[bool]string{false: "raise llm.max_tokens", true: "raise llm.reasoning_max_tokens"} {
		var logs bytes.Buffer
		opts := testOpts()
		opts.Reasoning = reasoning
		c := NewClient([]Backend{{Name: "a", BaseURL: srv.URL, Model: "m"}}, opts, slog.New(slog.NewTextHandler(&logs, nil)))
		res, err := c.Complete(context.Background(), []Message{{"user", "u"}})
		if err != nil || res.Text != "" {
			t.Errorf("reasoning=%v: result = %+v, err = %v", reasoning, res, err)
		}
		if !strings.Contains(logs.String(), want) {
			t.Errorf("reasoning=%v: log lacks %q:\n%s", reasoning, want, logs.String())
		}
	}
}

func TestCancelledCompleteKeepsBackendUp(t *testing.T) {
	srv, _ := fakeAPI(t, 200, ptr("moi"), nil)
	c := NewClient([]Backend{{Name: "a", BaseURL: srv.URL + "/v1", Model: "m", WarmUp: true}}, testOpts(), discard())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.Complete(ctx, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	if n := c.WarmUp(ctx); n != 0 {
		t.Errorf("WarmUp = %d, want 0", n)
	}
	if res, err := c.Complete(context.Background(), nil); err != nil || res.Text != "moi" {
		t.Errorf("after cancel: result = %+v, err = %v", res, err)
	}
}

// A redirect must not carry the prompt or the API key anywhere else.
func TestRedirectIsNotFollowed(t *testing.T) {
	var followed atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed.Store(true) }))
	defer target.Close()
	srv := httptest.NewServer(http.RedirectHandler(target.URL, http.StatusTemporaryRedirect))
	defer srv.Close()

	c := NewClient([]Backend{{Name: "a", BaseURL: srv.URL, Model: "m", APIKey: "k"}}, testOpts(), discard())
	if _, err := c.Complete(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "HTTP 307") {
		t.Errorf("err = %v, want HTTP 307", err)
	}
	if followed.Load() {
		t.Error("the redirect was followed")
	}
}
