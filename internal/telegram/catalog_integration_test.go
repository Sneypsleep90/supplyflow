//go:build integration

package telegram

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supplyflow/internal/catalog"
	"supplyflow/internal/postgres/db"
)

func TestCatalogTelegramConfirmationAndMarketNavigation(t *testing.T) {
	pool := telegramTestPool(t)
	p := processor{pool: pool}
	supplier := seedCatalogTelegramMember(t, pool, catalogTelegramMember{
		ExternalID: 501, Name: "Ферма", IsSupplier: true, Role: "owner",
	})
	buyer := seedCatalogTelegramMember(t, pool, catalogTelegramMember{
		ExternalID: 502, Name: "Кофейня", IsBuyer: true, Role: "owner",
	})
	id := int64(100)
	text := func(actor int64, value string) Update { id++; return textUpdate(id, actor, value) }
	callback := func(actor int64, value string) Update { id++; return callbackUpdate(id, actor, value) }

	unpublished := prepareCatalogTelegram(t, p, text(supplier.ExternalID, "/supplier_settings"))
	if unpublished.CatalogRequest == nil || unpublished.CatalogRequest.Action != catalog.OwnSettings ||
		!strings.Contains(unpublished.Text, "Мои условия поставки") || !strings.Contains(unpublished.Text, "не настроены") {
		t.Fatal("supplier cannot view own settings before publishing any products or offers")
	}

	productUpdate := text(supplier.ExternalID, "/product_add Молоко фермерское|Свежее|Молочное|Ферма|l")
	draft := prepareCatalogTelegram(t, p, productUpdate)
	confirmProduct := catalogTelegramButton(t, draft, "k:yes:")
	if telegramCount(t, pool, "products") != 0 || telegramCount(t, pool, "catalog_confirmations") != 1 {
		t.Fatal("preparing a product must only create a confirmation")
	}
	duplicate := prepareCatalogTelegram(t, p, productUpdate)
	if catalogTelegramButton(t, duplicate, "k:yes:") != confirmProduct || telegramCount(t, pool, "catalog_confirmations") != 1 {
		t.Fatal("duplicate preparation generated another confirmation")
	}
	confirmUpdate := callback(supplier.ExternalID, confirmProduct)
	prepareCatalogTelegram(t, p, confirmUpdate)
	prepareCatalogTelegram(t, p, confirmUpdate)
	prepareCatalogTelegram(t, p, callback(supplier.ExternalID, confirmProduct))
	if telegramCount(t, pool, "products") != 1 {
		t.Fatal("repeated update or repeated product confirmation created duplicates")
	}
	var productID int64
	if err := pool.QueryRow(t.Context(), "SELECT id FROM products WHERE creator_company_id=$1", supplier.CompanyID).Scan(&productID); err != nil {
		t.Fatal(err)
	}

	offerUpdate := text(supplier.ExternalID, fmt.Sprintf("/offer_add %d|FARM-MILK|12000|37.125|0.25|0.25|0.125", productID))
	draft = prepareCatalogTelegram(t, p, offerUpdate)
	if telegramCount(t, pool, "supplier_offers") != 0 {
		t.Fatal("offer was created before explicit confirmation")
	}
	confirmOffer := catalogTelegramButton(t, draft, "k:yes:")
	confirmation := callback(supplier.ExternalID, confirmOffer)
	prepareCatalogTelegram(t, p, confirmation)
	prepareCatalogTelegram(t, p, confirmation)
	prepareCatalogTelegram(t, p, callback(supplier.ExternalID, confirmOffer))
	if telegramCount(t, pool, "supplier_offers") != 1 {
		t.Fatal("repeated offer confirmation created duplicates")
	}
	settings := prepareCatalogTelegram(t, p, text(supplier.ExternalID,
		"/supplier_settings 50000|10000|100000|Москва|yes|Завтра"))
	if telegramCount(t, pool, "supplier_settings") != 0 {
		t.Fatal("supplier settings changed before confirmation")
	}
	prepareCatalogTelegram(t, p, callback(supplier.ExternalID, catalogTelegramButton(t, settings, "k:yes:")))
	for index := range 11 {
		product := seedCatalogTelegramProduct(t, pool, supplier.CompanyID, fmt.Sprintf("Молоко сорт %02d", index))
		seedCatalogTelegramOffer(t, pool, supplier.CompanyID, product, fmt.Sprintf("PAGE-%02d", index), "2", 12000)
	}

	searchUpdate := text(buyer.ExternalID, "/search молоко|Москва|Молочное|10000|15000|yes|1")
	search := prepareCatalogTelegram(t, p, searchUpdate)
	assertCatalogTelegramFilters(t, search, buyer.CompanyID, 0)
	offersData := fmt.Sprintf("k:offers:%d:%d", searchUpdate.ID, productID)
	if !hasCatalogTelegramButton(search, offersData) {
		t.Fatal("matching published product has no offers button")
	}
	offersUpdate := callback(buyer.ExternalID, offersData)
	offers := prepareCatalogTelegram(t, p, offersUpdate)
	assertCatalogTelegramFilters(t, offers, buyer.CompanyID, 0)
	if offers.CatalogRequest.Action != catalog.ProductOffers || !offers.CatalogRequest.Filter.SortPrice ||
		!strings.Contains(offers.Text, "FARM-MILK") || strings.Contains(offers.Text, "37.125") {
		t.Fatal("buyer did not receive price-sorted public offers without exact stock")
	}
	card := prepareCatalogTelegram(t, p, callback(buyer.ExternalID, catalogTelegramButton(t, offers, "k:supplier:")))
	if card.CatalogRequest == nil || card.CatalogRequest.Action != catalog.SupplierCard || card.CatalogRequest.Filter.SortPrice {
		t.Fatal("offers to supplier navigation retained product-only sorting")
	}
	for _, expected := range []string{"Ферма", "Города доставки: москва", "100.00 ₽", "Самовывоз: да", "Завтра", "public@example.test"} {
		if !strings.Contains(card.Text, expected) {
			t.Fatalf("supplier card missing %q: %s", expected, card.Text)
		}
	}
	pageData := fmt.Sprintf("k:page:%d:1", searchUpdate.ID)
	if !hasCatalogTelegramButton(search, pageData) {
		t.Fatal("search with 12 products did not offer a second page")
	}
	page := prepareCatalogTelegram(t, p, callback(buyer.ExternalID, pageData))
	assertCatalogTelegramFilters(t, page, buyer.CompanyID, 1)
	if !strings.Contains(page.Text, "страница 2") {
		t.Fatal("pagination did not advance the displayed page")
	}
	other := seedCatalogTelegramMember(t, pool, catalogTelegramMember{
		ExternalID: 503, Name: "Другой покупатель", IsBuyer: true, Role: "owner",
	})
	foreign := prepareCatalogTelegram(t, p, callback(other.ExternalID, pageData))
	if !strings.Contains(foreign.Text, "недействительна") || strings.Contains(foreign.Text, "Молоко") {
		t.Fatal("another user reused the original buyer's search context")
	}
}

func TestCatalogTelegramCancelAlsoCancelsRegistration(t *testing.T) {
	pool := telegramTestPool(t)
	p := processor{pool: pool}
	supplier := seedCatalogTelegramMember(t, pool, catalogTelegramMember{
		ExternalID: 601, Name: "Ферма", IsSupplier: true, Role: "owner",
	})
	draft := prepareCatalogTelegram(t, p, textUpdate(1, supplier.ExternalID, "/product_add Отменённый товар|-|Молочное|-|l"))
	confirmation := catalogTelegramButton(t, draft, "k:yes:")
	prepareCatalogTelegram(t, p, callbackUpdate(2, supplier.ExternalID, "register"))
	registration, err := db.New(pool).GetRegistrationSession(t.Context(), supplier.ExternalID)
	if err != nil || registration.Step != "activity" {
		t.Fatalf("registration did not begin: step=%s err=%v", registration.Step, err)
	}
	prepareCatalogTelegram(t, p, textUpdate(3, supplier.ExternalID, "/cancel"))
	registration, err = db.New(pool).GetRegistrationSession(t.Context(), supplier.ExternalID)
	if err != nil || registration.Step != "cancelled" {
		t.Fatalf("/cancel no longer cancels registration: step=%s err=%v", registration.Step, err)
	}
	var status string
	if err := pool.QueryRow(t.Context(), "SELECT status FROM catalog_confirmations WHERE token=$1",
		strings.TrimPrefix(confirmation, "k:yes:")).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "cancelled" {
		t.Fatal("/cancel left a catalog change pending")
	}
	prepareCatalogTelegram(t, p, callbackUpdate(4, supplier.ExternalID, confirmation))
	if telegramCount(t, pool, "products") != 0 || telegramCount(t, pool, "companies") != 1 {
		t.Fatal("cancelled confirmation changed catalog or registration company")
	}
}

func TestCatalogTelegramDelayedOwnStockRechecksAccess(t *testing.T) {
	for _, change := range []string{"company switch", "membership revoked"} {
		t.Run(change, func(t *testing.T) {
			pool := telegramTestPool(t)
			p := processor{pool: pool}
			supplier := seedCatalogTelegramMember(t, pool, catalogTelegramMember{
				ExternalID: 701, Name: "Закрытый поставщик", IsSupplier: true, Role: "owner",
			})
			product := seedCatalogTelegramProduct(t, pool, supplier.CompanyID, "Секретный запас")
			seedCatalogTelegramOffer(t, pool, supplier.CompanyID, product, "PRIVATE-SKU", "9876543.125", 12000)
			pending := textUpdate(1, supplier.ExternalID, "/my_catalog")
			prepared := prepareCatalogTelegram(t, p, pending)
			if !strings.Contains(prepared.Text, "9876543.125") || !strings.Contains(prepared.Text, "PRIVATE-SKU") {
				t.Fatal("test did not prepare an internal stock response")
			}
			if change == "company switch" {
				other := seedCatalogTelegramMember(t, pool, catalogTelegramMember{
					ExternalID: 702, Name: "Вторая компания", IsBuyer: true, Role: "owner",
				})
				if _, err := pool.Exec(t.Context(), "INSERT INTO company_members (user_id,company_id,role) VALUES ($1,$2,'member')",
					supplier.UserID, other.CompanyID); err != nil {
					t.Fatal(err)
				}
				prepareCatalogTelegram(t, p, callbackUpdate(2, supplier.ExternalID, fmt.Sprintf("c:%d", other.CompanyID)))
				var active int64
				if err := pool.QueryRow(t.Context(), "SELECT active_company_id FROM users WHERE id=$1", supplier.UserID).Scan(&active); err != nil || active != other.CompanyID {
					t.Fatalf("company switch failed: active=%d err=%v", active, err)
				}
			} else {
				tx, err := pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(t.Context())
				if _, err := tx.Exec(t.Context(), "UPDATE users SET active_company_id=NULL WHERE id=$1", supplier.UserID); err != nil {
					t.Fatal(err)
				}
				if _, err := tx.Exec(t.Context(), "DELETE FROM company_members WHERE user_id=$1 AND company_id=$2",
					supplier.UserID, supplier.CompanyID); err != nil {
					t.Fatal(err)
				}
				if err := tx.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			b, messages := catalogTelegramCaptureBot(t, pool)
			if err := b.handle(t.Context(), pending); err != nil {
				t.Fatal(err)
			}
			text := receiveCatalogTelegramMessage(t, messages)
			for _, secret := range []string{"9876543.125", "PRIVATE-SKU", "Секретный запас", "Закрытый поставщик"} {
				if strings.Contains(text, secret) {
					t.Fatalf("delayed response disclosed %q after %s", secret, change)
				}
			}
			assertCatalogTelegramDelivered(t, pool, pending.ID)
		})
	}
}

func TestCatalogTelegramDelayedMarketResponseRefreshesPublication(t *testing.T) {
	pool := telegramTestPool(t)
	p := processor{pool: pool}
	supplier := seedCatalogTelegramMember(t, pool, catalogTelegramMember{
		ExternalID: 801, Name: "Ферма", IsSupplier: true, Role: "owner",
	})
	buyer := seedCatalogTelegramMember(t, pool, catalogTelegramMember{
		ExternalID: 802, Name: "Кофейня", IsBuyer: true, Role: "owner",
	})
	product := seedCatalogTelegramProduct(t, pool, supplier.CompanyID, "Молоко исчезающее")
	offer := seedCatalogTelegramOffer(t, pool, supplier.CompanyID, product, "WITHDRAWN-SKU", "10", 12000)
	pending := textUpdate(1, buyer.ExternalID, fmt.Sprintf("/offers %d", product))
	prepared := prepareCatalogTelegram(t, p, pending)
	if !strings.Contains(prepared.Text, "WITHDRAWN-SKU") {
		t.Fatal("test did not prepare a published offer response")
	}
	draft := prepareCatalogTelegram(t, p, textUpdate(2, supplier.ExternalID, fmt.Sprintf("/offer_off %d", offer)))
	prepareCatalogTelegram(t, p, callbackUpdate(3, supplier.ExternalID, catalogTelegramButton(t, draft, "k:yes:")))
	b, messages := catalogTelegramCaptureBot(t, pool)
	if err := b.handle(t.Context(), pending); err != nil {
		t.Fatal(err)
	}
	text := receiveCatalogTelegramMessage(t, messages)
	if strings.Contains(text, "WITHDRAWN-SKU") || strings.Contains(text, "Молоко исчезающее") ||
		!strings.Contains(text, "Предложения не найдены") {
		t.Fatalf("delayed public response was not refreshed after deactivation: %s", text)
	}
	assertCatalogTelegramDelivered(t, pool, pending.ID)
}

type catalogTelegramMember struct {
	ExternalID, UserID, CompanyID int64
	Name, Role                    string
	IsBuyer, IsSupplier           bool
}

func seedCatalogTelegramMember(t *testing.T, pool *pgxpool.Pool, member catalogTelegramMember) catalogTelegramMember {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if err := tx.QueryRow(t.Context(), "INSERT INTO users (telegram_user_id) VALUES ($1) RETURNING id",
		member.ExternalID).Scan(&member.UserID); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(t.Context(), `
		INSERT INTO companies (name,city,address,contact_details,is_buyer,is_supplier)
		VALUES ($1,'Тула','Лесная 1','public@example.test',$2,$3) RETURNING id`,
		member.Name, member.IsBuyer, member.IsSupplier).Scan(&member.CompanyID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), "INSERT INTO company_members (user_id,company_id,role) VALUES ($1,$2,$3)",
		member.UserID, member.CompanyID, member.Role); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), "UPDATE users SET active_company_id=$1 WHERE id=$2", member.CompanyID, member.UserID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return member
}

func seedCatalogTelegramProduct(t *testing.T, pool *pgxpool.Pool, companyID int64, name string) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(t.Context(), `
		INSERT INTO products (creator_company_id,name,category,base_unit)
		VALUES ($1,$2,'Молочное','l') RETURNING id`, companyID, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func seedCatalogTelegramOffer(
	t *testing.T,
	pool *pgxpool.Pool,
	companyID, productID int64,
	sku, stock string,
	price int64,
) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(t.Context(), `
		INSERT INTO supplier_offers (product_id,quantity_unit,supplier_company_id,supplier_sku,
			price_kopecks,stock_quantity,minimum_quantity,order_multiple)
		VALUES ($1,'l',$2,$3,$4,$5::numeric,0.125,0.125) RETURNING id`,
		productID, companyID, sku, price, stock).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func prepareCatalogTelegram(t *testing.T, p processor, update Update) *response {
	t.Helper()
	result, err := p.prepare(t.Context(), update)
	if err != nil || result == nil {
		t.Fatalf("update %d: response=%v err=%v", update.ID, result, err)
	}
	return result
}

func catalogTelegramButton(t *testing.T, result *response, prefix string) string {
	t.Helper()
	if result.Markup != nil {
		for _, row := range result.Markup.Rows {
			for _, item := range row {
				if strings.HasPrefix(item.Data, prefix) {
					return item.Data
				}
			}
		}
	}
	t.Fatalf("no button with prefix %q in response: %s", prefix, result.Text)
	return ""
}

func hasCatalogTelegramButton(result *response, data string) bool {
	if result.Markup == nil {
		return false
	}
	for _, row := range result.Markup.Rows {
		for _, item := range row {
			if item.Data == data {
				return true
			}
		}
	}
	return false
}

func assertCatalogTelegramFilters(t *testing.T, result *response, companyID int64, page int32) {
	t.Helper()
	if result.CatalogRequest == nil {
		t.Fatalf("no durable catalog request: %s", result.Text)
	}
	request := result.CatalogRequest
	filter := request.Filter
	if request.ExpectedCompanyID != companyID || request.Page != page || filter.Query != "молоко" ||
		filter.City != "Москва" || filter.Category != "Молочное" || !filter.InStockOnly {
		t.Fatalf("navigation lost company, page, or filters: %#v", request)
	}
	if filter.MinPriceKopecks == nil || *filter.MinPriceKopecks != 10000 ||
		filter.MaxPriceKopecks == nil || *filter.MaxPriceKopecks != 15000 {
		t.Fatal("navigation lost price bounds")
	}
}

func catalogTelegramCaptureBot(t *testing.T, pool *pgxpool.Pool) (*Bot, <-chan string) {
	t.Helper()
	messages := make(chan string, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "sendMessage") {
			var body map[string]json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			for _, field := range []string{"access_company_ids", "catalog_request", "catalog_company_id", "catalog_owner_only"} {
				if _, found := body[field]; found {
					t.Errorf("internal metadata %q was sent to Telegram", field)
				}
			}
			var text string
			if err := json.Unmarshal(body["text"], &text); err != nil {
				t.Error(err)
			}
			messages <- text
		}
		w.Write([]byte(`{"ok":true,"result":true}`))
	}))
	t.Cleanup(server.Close)
	return testBot(pool, server), messages
}

func assertCatalogTelegramDelivered(t *testing.T, pool *pgxpool.Pool, updateID int64) {
	t.Helper()
	stored, err := db.New(pool).GetTelegramUpdate(t.Context(), updateID)
	if err != nil || !stored.DeliveredAt.Valid {
		t.Fatalf("successful response delivery was not persisted: err=%v", err)
	}
}

func receiveCatalogTelegramMessage(t *testing.T, messages <-chan string) string {
	t.Helper()
	select {
	case text := <-messages:
		return text
	case <-time.After(3 * time.Second):
		t.Fatal("Bot API did not receive the expected message")
		return ""
	}
}
