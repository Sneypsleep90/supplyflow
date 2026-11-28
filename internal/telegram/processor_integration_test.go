//go:build integration

package telegram

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supplyflow/internal/postgres/db"
)

func TestDurableUpdatesAndConfirmation(t *testing.T) {
	pool := telegramTestPool(t)
	p := processor{pool: pool}
	const actor = int64(5000000000001)
	id := int64(100)
	text := func(value string) Update { id++; return textUpdate(id, actor, value) }
	callback := func(value string) Update { id++; return callbackUpdate(id, actor, value) }
	first := text("/start")
	response, err := p.prepare(t.Context(), first)
	if err != nil {
		t.Fatal(err)
	}
	duplicate, err := (processor{pool: pool}).prepare(t.Context(), first)
	if err != nil || duplicate.Text != response.Text || duplicate.Markup.Rows[0][0].Data != response.Markup.Rows[0][0].Data {
		t.Fatal("restart did not replay the stored response")
	}
	if err := p.delivered(t.Context(), first.ID); err != nil {
		t.Fatal(err)
	}
	if reply, err := p.prepare(t.Context(), first); err != nil || reply != nil {
		t.Fatal("delivered update sent twice")
	}
	choice := callback(response.Markup.Rows[0][0].Data)
	if _, err := p.prepare(t.Context(), choice); err != nil {
		t.Fatal(err)
	}
	name := text("Кофейня")
	if _, err := p.prepare(t.Context(), name); err != nil {
		t.Fatal(err)
	}
	if _, err := p.prepare(t.Context(), name); err != nil {
		t.Fatal(err)
	}
	session, err := db.New(pool).GetRegistrationSession(t.Context(), actor)
	if err != nil || session.Step != "city" {
		t.Fatal("duplicate text advanced two registration steps")
	}
	for _, value := range []string{"Москва", "Лесная 1", "hello@example.test"} {
		response, err = p.prepare(t.Context(), text(value))
		if err != nil {
			t.Fatal(err)
		}
	}
	confirm := callback(response.Markup.Rows[0][0].Data)
	errors := make(chan error, 8)
	for range 8 {
		go func() { _, err := p.prepare(t.Context(), confirm); errors <- err }()
	}
	for range 8 {
		if err := <-errors; err != nil {
			t.Fatal(err)
		}
	}
	// A second Telegram update carrying the same confirmation is idempotent too.
	if _, err := p.prepare(t.Context(), callback(response.Markup.Rows[0][0].Data)); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"users", "companies", "company_members"} {
		if telegramCount(t, pool, table) != 1 {
			t.Fatalf("duplicate %s", table)
		}
	}
	for range 3 {
		if _, err := p.prepare(t.Context(), text("/start")); err != nil {
			t.Fatal(err)
		}
	}
	if telegramCount(t, pool, "companies") != 1 {
		t.Fatal("/start created duplicate company")
	}
}

func TestUpdateRollbackAndDeliveryFailure(t *testing.T) {
	pool := telegramTestPool(t)
	p := processor{pool: pool}
	if _, err := pool.Exec(t.Context(), "ALTER TABLE registration_sessions ADD CONSTRAINT test_failure CHECK (step <> 'activity')"); err != nil {
		t.Fatal(err)
	}
	update := textUpdate(1, 44, "/start")
	if _, err := p.prepare(t.Context(), update); err == nil {
		t.Fatal("expected business failure")
	}
	if telegramCount(t, pool, "telegram_updates") != 0 {
		t.Fatal("dedup marker survived failed business transaction")
	}
	if _, err := pool.Exec(t.Context(), "ALTER TABLE registration_sessions DROP CONSTRAINT test_failure"); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	sends := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "sendMessage") {
			sends++
			if sends == 1 {
				w.WriteHeader(500)
				w.Write([]byte(`{"ok":false,"error_code":500}`))
				return
			}
		}
		w.Write([]byte(`{"ok":true,"result":true}`))
	}))
	defer server.Close()
	b := testBot(pool, server)
	if err := b.handle(t.Context(), update); err == nil {
		t.Fatal("expected transient Telegram delivery error")
	}
	session, err := db.New(pool).GetRegistrationSession(t.Context(), 44)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.handle(t.Context(), update); err != nil {
		t.Fatal(err)
	}
	after, err := db.New(pool).GetRegistrationSession(t.Context(), 44)
	if err != nil || after.Token != session.Token {
		t.Fatal("delivery retry reran business operation")
	}
	stored, err := db.New(pool).GetTelegramUpdate(t.Context(), update.ID)
	if err != nil || !stored.DeliveredAt.Valid {
		t.Fatal("successful delivery was not persisted")
	}
}

func TestLongPollingOffsetAndCancellation(t *testing.T) {
	pool := telegramTestPool(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var mu sync.Mutex
	sent := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "getUpdates") {
			var request struct {
				Offset int64 `json:"offset"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
			}
			if request.Offset == 0 {
				json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": []Update{textUpdate(900, 88, "/start")}})
				return
			}
			if request.Offset != 901 {
				t.Error("incorrect polling acknowledgement offset")
			}
			mu.Lock()
			count := sent
			mu.Unlock()
			if count != 1 {
				t.Error("offset advanced before sending response")
			}
			cancel()
			<-r.Context().Done()
			return
		}
		mu.Lock()
		sent++
		mu.Unlock()
		w.Write([]byte(`{"ok":true,"result":true}`))
	}))
	defer server.Close()
	b := testBot(pool, server)
	done := make(chan error, 1)
	go func() { done <- b.Run(ctx) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("long polling did not stop on cancellation")
	}
}

func TestLongPollingFatalTokenError(t *testing.T) {
	pool := telegramTestPool(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(401)
		w.Write([]byte(`{"ok":false,"error_code":401}`))
	}))
	defer server.Close()
	if err := testBot(pool, server).Run(t.Context()); err == nil {
		t.Fatal("invalid token did not stop polling")
	}
}

func TestPendingDeliveryWithoutTelegramReplay(t *testing.T) {
	pool := telegramTestPool(t)
	if _, err := (processor{pool: pool}).prepare(t.Context(), textUpdate(500, 99, "/start")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var sends int
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "getUpdates") {
			// Telegram no longer has the original update, e.g. after a long outage.
			cancel()
			w.Write([]byte(`{"ok":true,"result":[]}`))
			return
		}
		mu.Lock()
		sends++
		mu.Unlock()
		w.Write([]byte(`{"ok":true,"result":true}`))
	}))
	defer server.Close()
	if err := testBot(pool, server).Run(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	count := sends
	mu.Unlock()
	if count != 1 {
		t.Fatalf("stored pending response was not independently delivered: %d sends", count)
	}
	stored, err := db.New(pool).GetTelegramUpdate(t.Context(), 500)
	if err != nil || !stored.DeliveredAt.Valid {
		t.Fatal("pending delivery not acknowledged in DB")
	}
}

func TestDelayedCompanyResponseRechecksMembership(t *testing.T) {
	pool := telegramTestPool(t)
	p := processor{pool: pool}
	const actor = int64(77)
	id := int64(1000)
	prepare := func(update Update, delivered bool) *response {
		t.Helper()
		result, err := p.prepare(t.Context(), update)
		if err != nil {
			t.Fatal(err)
		}
		if delivered {
			if err := p.delivered(t.Context(), update.ID); err != nil {
				t.Fatal(err)
			}
		}
		return result
	}
	result := prepare(textUpdate(id, actor, "/start"), true)
	id++
	prepare(callbackUpdate(id, actor, result.Markup.Rows[0][0].Data), true)
	for _, value := range []string{"Кофейня", "Москва", "Лесная 1", "private-contact@example.test"} {
		id++
		result = prepare(textUpdate(id, actor, value), true)
	}
	id++
	confirmation := callbackUpdate(id, actor, result.Markup.Rows[0][0].Data)
	prepare(confirmation, false)
	messages := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "sendMessage") {
			var body map[string]json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if _, found := body["access_company_ids"]; found {
				t.Error("internal access metadata sent to Telegram")
			}
			var text string
			if err := json.Unmarshal(body["text"], &text); err != nil {
				t.Error(err)
			}
			messages <- text
		}
		w.Write([]byte(`{"ok":true,"result":true}`))
	}))
	defer server.Close()
	b := testBot(pool, server)
	if err := b.handle(t.Context(), confirmation); err != nil {
		t.Fatal(err)
	}
	if text := <-messages; !strings.Contains(text, "Кофейня") {
		t.Fatal("authorized company response not delivered")
	}
	id++
	profile := textUpdate(id, actor, "/profile")
	prepare(profile, false)
	if _, err := pool.Exec(t.Context(), "UPDATE users SET active_company_id=NULL WHERE telegram_user_id=$1", actor); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), "DELETE FROM company_members WHERE user_id=(SELECT id FROM users WHERE telegram_user_id=$1)", actor); err != nil {
		t.Fatal(err)
	}
	if err := b.handle(t.Context(), profile); err != nil {
		t.Fatal(err)
	}
	text := <-messages
	if strings.Contains(text, "Кофейня") || strings.Contains(text, "private-contact") {
		t.Fatal("delayed response leaked company data after membership revocation")
	}
}

func testBot(pool *pgxpool.Pool, server *httptest.Server) *Bot {
	return &Bot{client: client{endpoint: server.URL + "/bot123:example/", http: server.Client()},
		processor: processor{pool: pool}, logger: slog.New(slog.NewJSONHandler(io.Discard, nil))}
}

func textUpdate(id, actor int64, text string) Update {
	return Update{ID: id, Message: &Message{From: &User{ID: actor}, Chat: Chat{ID: actor, Type: "private"}, Text: text}}
}

func callbackUpdate(id, actor int64, data string) Update {
	return Update{ID: id, Callback: &Callback{ID: "callback", From: User{ID: actor}, Data: data,
		Message: &Message{Chat: Chat{ID: actor, Type: "private"}}}}
}

func telegramCount(t *testing.T, pool *pgxpool.Pool, table string) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(t.Context(), "SELECT count(*) FROM "+pgx.Identifier{table}.Sanitize()).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func telegramTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Fatal("TEST_DATABASE_URL is required")
	}
	admin, err := pgxpool.New(t.Context(), url)
	if err != nil {
		t.Fatal("invalid test database configuration")
	}
	t.Cleanup(admin.Close)
	schema := pgx.Identifier{"test_telegram_" + strings.ToLower(rand.Text())}.Sanitize()
	if _, err := admin.Exec(t.Context(), "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE") })
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal("invalid test database configuration")
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	for _, migration := range []string{"00002_registration.sql", "00003_catalog.sql"} {
		sql, err := os.ReadFile("../../db/migrations/" + migration)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(t.Context(), strings.Split(string(sql), "-- +goose Down")[0]); err != nil {
			t.Fatal(err)
		}
	}
	return pool
}
