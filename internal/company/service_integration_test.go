//go:build integration

package company

import (
	"context"
	"crypto/rand"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supplyflow/internal/postgres/db"
)

func TestRegistrationLifecycle(t *testing.T) {
	pool := companyTestPool(t)
	const actor = int64(5000000000001)
	view := apply(t, pool, Request{ExternalID: actor, Action: Start})
	if count(t, pool, "users") != 0 {
		t.Fatal("user created before consent")
	}
	resumed := apply(t, pool, Request{ExternalID: actor, Action: Start})
	if resumed.Registration.Token != view.Registration.Token {
		t.Fatal("/start replaced existing session")
	}
	view = apply(t, pool, Request{ExternalID: actor, Action: Activity, Activity: "both",
		Token: view.Registration.Token, Version: view.Registration.Version})
	view = apply(t, pool, Request{ExternalID: actor, Action: Text, Text: "Кофейня"})
	resumed = apply(t, pool, Request{ExternalID: actor, Action: Start})
	if resumed.Registration.Step != "city" || resumed.Registration.Name != "Кофейня" {
		t.Fatal("durable registration was not resumed")
	}
	for _, text := range []string{"Москва", "Лесная, 1", "hello@example.test"} {
		view = apply(t, pool, Request{ExternalID: actor, Action: Text, Text: text})
	}
	view = apply(t, pool, confirmation(actor, view))
	if view.Company.Role != "owner" || !view.Company.IsBuyer || !view.Company.IsSupplier {
		t.Fatal("activity and membership role were not independently persisted")
	}
	apply(t, pool, Request{ExternalID: actor, Action: Start})
	for _, table := range []string{"users", "companies", "company_members"} {
		if count(t, pool, table) != 1 {
			t.Fatalf("duplicate or missing %s", table)
		}
	}
}

func TestInvalidConfirmationsAndCancel(t *testing.T) {
	pool := companyTestPool(t)
	const actor = int64(10)
	view := draft(t, pool, actor, "buyer")
	request := confirmation(actor, view)
	request.Version--
	if got := apply(t, pool, request); got.Kind != "stale" {
		t.Fatal("stale version accepted")
	}
	apply(t, pool, Request{ExternalID: 11, Action: Start})
	request = confirmation(11, view)
	if got := apply(t, pool, request); got.Kind != "stale" {
		t.Fatal("foreign confirmation accepted")
	}
	apply(t, pool, Request{ExternalID: actor, Action: Text, Text: "да"})
	if count(t, pool, "companies") != 0 {
		t.Fatal("text confirmed registration")
	}
	if _, err := pool.Exec(t.Context(), "UPDATE registration_sessions SET expires_at = now() - interval '1 minute' WHERE telegram_user_id = $1", actor); err != nil {
		t.Fatal(err)
	}
	if got := apply(t, pool, confirmation(actor, view)); got.Kind != "stale" {
		t.Fatal("expired confirmation accepted")
	}
	apply(t, pool, Request{ExternalID: actor, Action: Cancel})
	apply(t, pool, confirmation(actor, view))
	if count(t, pool, "users") != 0 || count(t, pool, "companies") != 0 {
		t.Fatal("cancel/expiry created an account")
	}
	fresh := apply(t, pool, Request{ExternalID: actor, Action: Start})
	if fresh.Registration.Token == view.Registration.Token {
		t.Fatal("new registration reused old buttons")
	}
}

func TestConcurrentConfirmationIsIdempotent(t *testing.T) {
	pool := companyTestPool(t)
	view := draft(t, pool, 20, "supplier")
	request := confirmation(20, view)
	errors := make(chan error, 8)
	for range 8 {
		go func() { _, err := execute(t.Context(), pool, request); errors <- err }()
	}
	for range 8 {
		if err := <-errors; err != nil {
			t.Fatal(err)
		}
	}
	if count(t, pool, "companies") != 1 || count(t, pool, "company_members") != 1 {
		t.Fatal("parallel confirmations duplicated registration")
	}
}

func TestFailedMembershipRollsBackRegistration(t *testing.T) {
	pool := companyTestPool(t)
	view := draft(t, pool, 30, "buyer")
	if _, err := pool.Exec(t.Context(), "ALTER TABLE company_members ADD CONSTRAINT test_failure CHECK (role <> 'owner')"); err != nil {
		t.Fatal(err)
	}
	if _, err := execute(t.Context(), pool, confirmation(30, view)); err == nil {
		t.Fatal("expected membership failure")
	}
	if count(t, pool, "users") != 0 || count(t, pool, "companies") != 0 {
		t.Fatal("partial registration survived rollback")
	}
	resumed := apply(t, pool, Request{ExternalID: 30, Action: Start})
	if resumed.Registration.Step != "confirm" {
		t.Fatal("failed confirmation consumed draft")
	}
}

func TestCompanyMembershipIsolation(t *testing.T) {
	pool := companyTestPool(t)
	one := draft(t, pool, 40, "buyer")
	first := apply(t, pool, confirmation(40, one)).Company.ID
	two := draft(t, pool, 40, "supplier")
	second := apply(t, pool, confirmation(40, two)).Company.ID
	other := draft(t, pool, 41, "both")
	foreign := apply(t, pool, confirmation(41, other)).Company.ID
	listed := apply(t, pool, Request{ExternalID: 40, Action: Companies})
	if len(listed.Companies) != 2 {
		t.Fatal("multiple company membership missing")
	}
	for _, c := range listed.Companies {
		if c.ID == foreign {
			t.Fatal("foreign company disclosed")
		}
	}
	apply(t, pool, Request{ExternalID: 40, Action: Switch, CompanyID: foreign})
	if got := apply(t, pool, Request{ExternalID: 40, Action: Profile}); got.Company.ID != second {
		t.Fatal("unauthorized company switch changed context")
	}
	if got := apply(t, pool, Request{ExternalID: 40, Action: Switch, CompanyID: first}); got.Company.ID != first {
		t.Fatal("authorized company switch failed")
	}
	if _, err := pool.Exec(t.Context(), "UPDATE users SET active_company_id=$1 WHERE telegram_user_id=40", foreign); err == nil {
		t.Fatal("database allowed active company without membership")
	}
	user, err := db.New(pool).UpsertUser(t.Context(), 42)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), "INSERT INTO company_members (user_id, company_id, role) VALUES ($1, $2, 'member')", user.ID, first); err != nil {
		t.Fatal(err)
	}
	view := apply(t, pool, Request{ExternalID: 42, Action: Switch, CompanyID: first})
	if view.Company.Role != "member" || !view.Company.IsBuyer {
		t.Fatal("employee rights conflated with buyer activity")
	}
	if _, err := pool.Exec(t.Context(), "UPDATE users SET active_company_id=NULL WHERE id=$1", user.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), "DELETE FROM company_members WHERE user_id=$1", user.ID); err != nil {
		t.Fatal(err)
	}
	if got := apply(t, pool, Request{ExternalID: 42, Action: Profile}); got.Company.ID != 0 {
		t.Fatal("revoked membership still has access")
	}
}

func draft(t *testing.T, pool *pgxpool.Pool, actor int64, activity string) View {
	t.Helper()
	view := apply(t, pool, Request{ExternalID: actor, Action: Register})
	view = apply(t, pool, Request{ExternalID: actor, Action: Activity, Activity: activity,
		Token: view.Registration.Token, Version: view.Registration.Version})
	for _, text := range []string{"Кофейня", "Москва", "Лесная 1", "hello@example.test"} {
		view = apply(t, pool, Request{ExternalID: actor, Action: Text, Text: text})
	}
	return view
}

func confirmation(actor int64, view View) Request {
	return Request{ExternalID: actor, Action: Confirm, Token: view.Registration.Token, Version: view.Registration.Version}
}

func apply(t *testing.T, pool *pgxpool.Pool, request Request) View {
	t.Helper()
	view, err := execute(t.Context(), pool, request)
	if err != nil {
		t.Fatal(err)
	}
	return view
}

func execute(ctx context.Context, pool *pgxpool.Pool, request Request) (View, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return View{}, err
	}
	defer tx.Rollback(ctx)
	view, err := Execute(ctx, tx, request)
	if err != nil {
		return View{}, err
	}
	return view, tx.Commit(ctx)
}

func count(t *testing.T, pool *pgxpool.Pool, table string) int {
	t.Helper()
	var value int
	if err := pool.QueryRow(t.Context(), "SELECT count(*) FROM "+pgx.Identifier{table}.Sanitize()).Scan(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

func companyTestPool(t *testing.T) *pgxpool.Pool {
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
	schema := pgx.Identifier{"test_company_" + strings.ToLower(rand.Text())}.Sanitize()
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
	sql, err := os.ReadFile("../../db/migrations/00002_registration.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), strings.Split(string(sql), "-- +goose Down")[0]); err != nil {
		t.Fatal(err)
	}
	return pool
}
