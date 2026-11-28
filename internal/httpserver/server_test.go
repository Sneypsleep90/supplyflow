package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"
)

func TestProbes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		method     string
		path       string
		databaseOK bool
		wantCode   int
		wantStatus string
		wantChecks int
	}{
		{name: "liveness is independent of database", method: "GET", path: "/healthz", wantCode: 200, wantStatus: "ok"},
		{name: "ready", method: "GET", path: "/readyz", databaseOK: true, wantCode: 200, wantStatus: "ok", wantChecks: 1},
		{
			name: "database unavailable", method: "GET", path: "/readyz",
			wantCode: 503, wantStatus: "unavailable", wantChecks: 1,
		},
		{name: "wrong method", method: "POST", path: "/healthz", wantCode: 405},
		{name: "unknown path", method: "GET", path: "/healthz/other", wantCode: 404},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var checks int
			check := func(ctx context.Context) error {
				checks++
				if _, ok := ctx.Deadline(); !ok {
					t.Error("readiness check must have a deadline")
				}
				if !tt.databaseOK {
					return errors.New("private database diagnostic")
				}
				return nil
			}
			server := New(":8080", testLogger(), check)
			response := httptest.NewRecorder()
			server.Handler.ServeHTTP(response, httptest.NewRequest(tt.method, tt.path, nil))
			if response.Code != tt.wantCode || checks != tt.wantChecks {
				t.Fatalf(
					"status=%d, database checks=%d; want %d, %d",
					response.Code,
					checks,
					tt.wantCode,
					tt.wantChecks,
				)
			}
			if tt.wantStatus == "" {
				return
			}
			if response.Header().Get("Content-Type") != "application/json" {
				t.Fatal("expected JSON content type")
			}
			var body struct {
				Status string `json:"status"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body.Status != tt.wantStatus {
				t.Fatalf("status=%q, want %q", body.Status, tt.wantStatus)
			}
		})
	}
}

func TestReadinessTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := New(":8080", testLogger(), func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		})
		response := httptest.NewRecorder()
		server.Handler.ServeHTTP(response, httptest.NewRequest("GET", "/readyz", nil))
		if response.Code != http.StatusServiceUnavailable {
			t.Fatalf("status=%d, want 503", response.Code)
		}
	})
}

func TestRunDrainsActiveRequest(t *testing.T) {
	t.Parallel()
	listener := testListener(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := make(chan struct{})
	stopping := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-release:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusNoContent)
	})}
	server.RegisterOnShutdown(func() { close(stopping) })
	done := make(chan error, 1)
	go func() { done <- Run(ctx, server, listener, time.Second) }()
	response := make(chan error, 1)
	go func() {
		client := &http.Client{Timeout: 3 * time.Second}
		res, err := client.Get("http://" + listener.Addr().String())
		if err == nil {
			res.Body.Close()
			if res.StatusCode != http.StatusNoContent {
				err = errors.New("active request did not complete")
			}
		}
		response <- err
	}()
	waitSignal(t, started)
	cancel()
	waitSignal(t, stopping)
	select {
	case err := <-done:
		t.Fatalf("server stopped before request finished: %v", err)
	default:
	}
	release <- struct{}{}
	if err := <-response; err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestRunClosesRequestsAfterShutdownDeadline(t *testing.T) {
	t.Parallel()
	listener := testListener(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := make(chan struct{})
	finished := make(chan struct{})
	server := &http.Server{Handler: http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		close(finished)
	})}
	done := make(chan error, 1)
	go func() { done <- Run(ctx, server, listener, 20*time.Millisecond) }()
	response := make(chan error, 1)
	go func() {
		client := &http.Client{Timeout: 3 * time.Second}
		res, err := client.Get("http://" + listener.Addr().String())
		if res != nil {
			res.Body.Close()
		}
		response <- err
	}()
	waitSignal(t, started)
	cancel()
	if err := <-done; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected shutdown deadline, got %v", err)
	}
	waitSignal(t, finished)
	if err := <-response; err == nil {
		t.Fatal("expected interrupted request")
	}
}

func TestRunReportsServeError(t *testing.T) {
	t.Parallel()
	listener := testListener(t)
	listener.Close()
	err := Run(t.Context(), &http.Server{}, listener, time.Second)
	if !errors.Is(err, net.ErrClosed) {
		t.Fatalf("expected closed listener error, got %v", err)
	}
}

func testLogger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(io.Discard, nil))
}

func testListener(t *testing.T) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	return listener
}

func waitSignal(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for server lifecycle event")
	}
}
