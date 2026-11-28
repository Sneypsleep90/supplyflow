package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGetUpdatesRequest(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || !strings.HasSuffix(r.URL.Path, "/getUpdates") {
			t.Error("expected Bot API POST getUpdates")
		}
		var input struct {
			Offset  int64    `json:"offset"`
			Timeout int      `json:"timeout"`
			Allowed []string `json:"allowed_updates"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Error(err)
		}
		if input.Offset != 17 || input.Timeout != 30 || len(input.Allowed) != 2 {
			t.Error("incorrect long polling parameters")
		}
		w.Write([]byte(`{"ok":true,"result":[{"update_id":18,"message":{"from":{"id":5000000000001},"chat":{"id":5000000000001,"type":"private"},"text":"/start"}}]}`))
	}))
	defer server.Close()
	c := client{endpoint: server.URL + "/bot123:example/", http: server.Client()}
	updates, err := c.updates(t.Context(), 17)
	if err != nil || len(updates) != 1 || updates[0].Message.From.ID != 5000000000001 {
		t.Fatalf("large Telegram ID was not preserved: %v", err)
	}
}

func TestAPIErrorsDoNotDiscloseToken(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(429)
		w.Write([]byte(`{"ok":false,"error_code":429,"description":"private diagnostic","parameters":{"retry_after":4}}`))
	}))
	c := client{endpoint: server.URL + "/bot123:do-not-log/", http: server.Client()}
	_, err := c.updates(t.Context(), 0)
	var apiErr *apiError
	if !errors.As(err, &apiErr) || apiErr.code != 429 || apiErr.retryAfter != 4 {
		t.Fatalf("expected rate limit metadata: %v", err)
	}
	server.Close()
	_, err = c.updates(t.Context(), 0)
	if err == nil || strings.Contains(err.Error(), "do-not-log") || strings.Contains(err.Error(), server.URL) {
		t.Fatalf("network errors must redact Bot API URL: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = c.updates(ctx, 0)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context cancellation: %v", err)
	}
}
