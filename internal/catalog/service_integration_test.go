//go:build integration

package catalog

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"supplyflow/internal/postgres/db"
)

func TestCatalogCreatesOnlyConfirmedDistinctProductsAndOffers(t *testing.T) {
	pool := catalogTestPool(t)
	owner := seedCatalogActor(t, pool, 101, db.CreateCompanyParams{
		Name: "Поставщик", City: "Москва", IsSupplier: true,
	})
	input := ProductInput{Name: " Молоко ", Description: " Пастеризованное ", Category: " Напитки ", Unit: "l"}
	draft := callCatalog(t, pool, Request{ExternalID: owner.externalID, Action: CreateProduct, Product: input})
	requireCatalogConfirmation(t, draft)
	if catalogCount(t, pool, "products") != 0 {
		t.Fatal("preparing a product created a row before confirmation")
	}
	if !strings.Contains(draft.Confirmation.Summary, "Поставщик") || !strings.Contains(draft.Confirmation.Summary, "Молоко") {
		t.Fatal("confirmation omitted the concrete company or product")
	}
	firstID := confirmCatalog(t, pool, owner.externalID, draft)
	duplicate := callCatalog(t, pool, Request{ExternalID: owner.externalID, Action: Confirm, Token: draft.Confirmation.Token})
	requireCatalogNotice(t, duplicate)
	if catalogCount(t, pool, "products") != 1 {
		t.Fatal("repeated confirmation duplicated a product")
	}
	secondID := createCatalogProduct(t, pool, owner.externalID, input)
	if firstID == secondID || catalogCount(t, pool, "products") != 2 {
		t.Fatal("distinct products were silently matched by name")
	}

	pack := Quantity(125)
	offer := OfferInput{ProductID: firstID, SKU: " milk-1 ", PriceKopecks: 12345,
		Stock: 1375, Minimum: 250, Multiple: 125, PackageSize: &pack, Active: true}
	draft = callCatalog(t, pool, Request{ExternalID: owner.externalID, Action: CreateOffer, Offer: offer})
	requireCatalogConfirmation(t, draft)
	for _, text := range []string{"123.45 ₽", "1.375", "0.25", "0.125", "milk-1"} {
		if !strings.Contains(draft.Confirmation.Summary, text) {
			t.Fatalf("offer confirmation omitted %q", text)
		}
	}
	if catalogCount(t, pool, "supplier_offers") != 0 {
		t.Fatal("preparing an offer published it before confirmation")
	}
	offerID := confirmCatalog(t, pool, owner.externalID, draft)
	view := callCatalog(t, pool, Request{ExternalID: owner.externalID, Action: OwnOffers})
	if len(view.Offers) != 1 {
		t.Fatalf("own offers count = %d, want 1", len(view.Offers))
	}
	got := view.Offers[0]
	if got.ID != offerID || got.Product.ID != firstID || got.Product.Name != "Молоко" {
		t.Fatal("confirmed offer was attached to the wrong product")
	}
	if got.SKU != "milk-1" || got.PriceKopecks != 12345 || got.Stock != 1375 || got.Minimum != 250 || got.Multiple != 125 {
		t.Fatalf("exact offer values changed: %+v", got.OfferInput)
	}
	if got.PackageSize == nil || *got.PackageSize != pack {
		t.Fatal("exact package size was not persisted")
	}
}

func TestCatalogConcurrentConfirmationHasOneEffect(t *testing.T) {
	pool := catalogTestPool(t)
	owner := seedCatalogActor(t, pool, 201, db.CreateCompanyParams{
		Name: "Поставщик", City: "Москва", IsSupplier: true,
	})
	productID := createCatalogProduct(t, pool, owner.externalID, catalogProduct("Кофе", "kg"))
	draft := callCatalog(t, pool, Request{ExternalID: owner.externalID, Action: CreateOffer,
		Offer: catalogOffer(productID, "coffee", 10000)})
	requireCatalogConfirmation(t, draft)
	type result struct {
		view View
		err  error
	}
	results := make(chan result, 8)
	for range 8 {
		go func() {
			view, err := runCatalog(t.Context(), pool, Request{
				ExternalID: owner.externalID, Action: Confirm, Token: draft.Confirmation.Token,
			})
			results <- result{view: view, err: err}
		}()
	}
	for range 8 {
		result := <-results
		if result.err != nil {
			t.Fatalf("concurrent confirmation: %v", result.err)
		}
		requireCatalogNotice(t, result.view)
	}
	if catalogCount(t, pool, "supplier_offers") != 1 {
		t.Fatal("parallel confirmations created multiple offers")
	}
	var confirmed int
	if err := pool.QueryRow(t.Context(), "SELECT count(*) FROM catalog_confirmations WHERE status='confirmed' AND action='create_offer'").Scan(&confirmed); err != nil {
		t.Fatal(err)
	}
	if confirmed != 1 {
		t.Fatalf("confirmed offer actions = %d, want 1", confirmed)
	}
}

func TestCatalogEnforcesCompanyRolesAndPrivateProductOwnership(t *testing.T) {
	pool := catalogTestPool(t)
	one := seedCatalogActor(t, pool, 301, db.CreateCompanyParams{
		Name: "Первый", City: "Москва", IsSupplier: true,
	})
	two := seedCatalogActor(t, pool, 302, db.CreateCompanyParams{
		Name: "Второй", City: "Тула", IsSupplier: true,
	})
	buyer := seedCatalogActor(t, pool, 303, db.CreateCompanyParams{
		Name: "Покупатель", City: "Москва", IsBuyer: true,
	})
	member := addCatalogMember(t, pool, 304, one.companyID, "member")
	oneProduct := createCatalogProduct(t, pool, one.externalID, catalogProduct("Кофе", "kg"))
	twoProduct := createCatalogProduct(t, pool, two.externalID, catalogProduct("Закрытый товар", "kg"))
	offerID := createCatalogOffer(t, pool, one.externalID, catalogOffer(oneProduct, "coffee", 10000))
	memberView := callCatalog(t, pool, Request{ExternalID: member.externalID, Action: OwnOffers})
	if memberView.Kind != "own_offers" || memberView.CanWrite || len(memberView.Offers) != 1 || memberView.Offers[0].ID != offerID {
		t.Fatal("supplier employee could not read their company's offers with read-only rights")
	}
	for _, externalID := range []int64{member.externalID, buyer.externalID} {
		for _, action := range []Action{CreateProduct, CreateOffer, SetPrice, SetStock, DeactivateOffer, SetSettings} {
			view := callCatalog(t, pool, Request{ExternalID: externalID, Action: action, ID: offerID,
				Product: catalogProduct("Недопустимо", "kg"), Offer: catalogOffer(oneProduct, "foreign", 100),
				Settings: SettingsInput{DeliveryEstimate: "1 день"}})
			requireCatalogNotice(t, view)
		}
	}
	for _, action := range []Action{SetPrice, SetStock, EditOffer, DeactivateOffer} {
		view := callCatalog(t, pool, Request{ExternalID: two.externalID, Action: action, ID: offerID,
			Offer: catalogOffer(oneProduct, "stolen", 1)})
		requireCatalogNotice(t, view)
	}
	for _, action := range []Action{OwnOffers, OwnProducts} {
		requireCatalogNotice(t, callCatalog(t, pool, Request{ExternalID: buyer.externalID, Action: action}))
	}
	view := callCatalog(t, pool, Request{ExternalID: two.externalID, Action: OwnProducts})
	if len(view.Products) != 1 || view.Products[0].ID != twoProduct {
		t.Fatal("own product listing disclosed a different company's products")
	}
	if view := callCatalog(t, pool, Request{ExternalID: two.externalID, Action: OwnOffers}); len(view.Offers) != 0 {
		t.Fatal("own offers disclosed a different company's offers")
	}
	requireCatalogNotice(t, callCatalog(t, pool, Request{ExternalID: one.externalID, Action: CreateOffer,
		Offer: catalogOffer(twoProduct, "private", 100)}))
	requireCatalogNotice(t, callCatalog(t, pool, Request{ExternalID: one.externalID, Action: CreateProduct,
		ExpectedCompanyID: two.companyID, Product: catalogProduct("Не та компания", "kg")}))
	if catalogCount(t, pool, "products") != 2 || catalogCount(t, pool, "supplier_offers") != 1 {
		t.Fatal("a rejected operation changed catalog rows")
	}
}

func TestCatalogConfirmationsAreBoundToActorCompanyRoleAndExpiry(t *testing.T) {
	pool := catalogTestPool(t)
	owner := seedCatalogActor(t, pool, 401, db.CreateCompanyParams{
		Name: "Первая компания", City: "Москва", IsSupplier: true,
	})
	other := seedCatalogActor(t, pool, 402, db.CreateCompanyParams{
		Name: "Чужая компания", City: "Тула", IsSupplier: true,
	})
	prepare := func() View {
		view := callCatalog(t, pool, Request{ExternalID: owner.externalID, Action: CreateProduct,
			Product: catalogProduct("Только после подтверждения", "kg")})
		requireCatalogConfirmation(t, view)
		return view
	}
	draft := prepare()
	requireCatalogNotice(t, callCatalog(t, pool, Request{ExternalID: other.externalID, Action: Confirm, Token: draft.Confirmation.Token}))
	requireCatalogNotice(t, callCatalog(t, pool, Request{ExternalID: owner.externalID, Action: Confirm, Token: "unknown-token"}))
	if _, err := pool.Exec(t.Context(), "UPDATE catalog_confirmations SET expires_at=now()-interval '1 minute' WHERE token=$1", draft.Confirmation.Token); err != nil {
		t.Fatal(err)
	}
	requireCatalogNotice(t, callCatalog(t, pool, Request{ExternalID: owner.externalID, Action: Confirm, Token: draft.Confirmation.Token}))
	draft = prepare()
	requireCatalogNotice(t, callCatalog(t, pool, Request{ExternalID: owner.externalID, Action: Cancel, Token: draft.Confirmation.Token}))
	requireCatalogNotice(t, callCatalog(t, pool, Request{ExternalID: owner.externalID, Action: Confirm, Token: draft.Confirmation.Token}))
	draft = prepare()
	if _, err := pool.Exec(t.Context(), "UPDATE company_members SET role='member' WHERE user_id=$1 AND company_id=$2", owner.userID, owner.companyID); err != nil {
		t.Fatal(err)
	}
	requireCatalogNotice(t, callCatalog(t, pool, Request{ExternalID: owner.externalID, Action: Confirm, Token: draft.Confirmation.Token}))
	if _, err := pool.Exec(t.Context(), "UPDATE company_members SET role='owner' WHERE user_id=$1 AND company_id=$2", owner.userID, owner.companyID); err != nil {
		t.Fatal(err)
	}
	draft = prepare()
	second := seedCatalogActor(t, pool, owner.externalID, db.CreateCompanyParams{
		Name: "Вторая компания", City: "Москва", IsSupplier: true,
	})
	if second.companyID == owner.companyID {
		t.Fatal("second membership fixture did not create another company")
	}
	requireCatalogNotice(t, callCatalog(t, pool, Request{ExternalID: owner.externalID, Action: Confirm, Token: draft.Confirmation.Token}))
	requireCatalogNotice(t, callCatalog(t, pool, Request{ExternalID: owner.externalID, Action: OwnProducts, ExpectedCompanyID: owner.companyID}))
	if catalogCount(t, pool, "products") != 0 {
		t.Fatal("foreign, expired, cancelled, revoked-role, or wrong-company confirmation had a business effect")
	}
	if _, err := pool.Exec(t.Context(), "UPDATE users SET active_company_id=NULL WHERE id=$1", owner.userID); err != nil {
		t.Fatal(err)
	}
	requireCatalogNotice(t, callCatalog(t, pool, Request{ExternalID: owner.externalID, Action: OwnOffers}))
}

func TestCatalogRejectsInvalidBackendQuantitiesAndDatabaseValues(t *testing.T) {
	pool := catalogTestPool(t)
	owner := seedCatalogActor(t, pool, 501, db.CreateCompanyParams{
		Name: "Точные количества", City: "Москва", IsSupplier: true,
	})
	kgID := createCatalogProduct(t, pool, owner.externalID, catalogProduct("Кофе", "kg"))
	pcsID := createCatalogProduct(t, pool, owner.externalID, catalogProduct("Чашка", "pcs"))
	zero, negative, smallPack := Quantity(0), Quantity(-1000), Quantity(250)
	tests := []struct {
		name  string
		input OfferInput
	}{
		{name: "negative stock", input: OfferInput{ProductID: kgID, Stock: -1, Minimum: 1000, Multiple: 1000}},
		{name: "zero minimum", input: OfferInput{ProductID: kgID, Stock: 1000, Minimum: 0, Multiple: 1000}},
		{name: "negative minimum", input: OfferInput{ProductID: kgID, Stock: 1000, Minimum: -1, Multiple: 1000}},
		{name: "zero step", input: OfferInput{ProductID: kgID, Stock: 1000, Minimum: 1000, Multiple: 0}},
		{name: "negative step", input: OfferInput{ProductID: kgID, Stock: 1000, Minimum: 1000, Multiple: -1}},
		{name: "not step divisible", input: OfferInput{ProductID: kgID, Stock: 1000, Minimum: 1000, Multiple: 300}},
		{name: "zero package", input: OfferInput{ProductID: kgID, Stock: 1000, Minimum: 1000, Multiple: 1000, PackageSize: &zero}},
		{name: "negative package", input: OfferInput{ProductID: kgID, Stock: 1000, Minimum: 1000, Multiple: 1000, PackageSize: &negative}},
		{name: "stock not packaged", input: OfferInput{ProductID: kgID, Stock: 1001, Minimum: 1000, Multiple: 1000, PackageSize: &smallPack}},
		{name: "fractional pieces", input: OfferInput{ProductID: pcsID, Stock: 1500, Minimum: 1000, Multiple: 1000}},
		{name: "fractional package pieces", input: OfferInput{ProductID: pcsID, Stock: 1000, Minimum: 1000, Multiple: 1000, PackageSize: &smallPack}},
		{name: "stock overflow", input: OfferInput{ProductID: kgID, Stock: MaxQuantity + 1, Minimum: 1, Multiple: 1}},
	}
	for _, tt := range tests {
		t.Run("backend "+tt.name, func(t *testing.T) {
			input := tt.input
			input.SKU, input.PriceKopecks, input.Active = "invalid", 100, true
			requireCatalogNotice(t, callCatalog(t, pool, Request{ExternalID: owner.externalID, Action: CreateOffer, Offer: input}))
		})
	}
	for _, price := range []int64{0, -1} {
		input := catalogOffer(kgID, "bad-price", price)
		requireCatalogNotice(t, callCatalog(t, pool, Request{ExternalID: owner.externalID, Action: CreateOffer, Offer: input}))
	}

	databaseTests := []struct {
		name                     string
		stock, minimum, multiple string
		pack                     *string
		pieces                   bool
	}{
		{name: "scale4 stock", stock: "1.0001", minimum: "1", multiple: "1"},
		{name: "scale4 zero stock", stock: "1.0000", minimum: "1", multiple: "1"},
		{name: "scale4 minimum", stock: "2", minimum: "1.0000", multiple: "1"},
		{name: "scale4 step", stock: "2", minimum: "1", multiple: "1.0000"},
		{name: "scale4 package", stock: "2", minimum: "1", multiple: "1", pack: catalogStringPointer("1.0000")},
		{name: "NaN stock", stock: "NaN", minimum: "1", multiple: "1"},
		{name: "NaN minimum", stock: "2", minimum: "NaN", multiple: "1"},
		{name: "NaN step", stock: "2", minimum: "1", multiple: "NaN"},
		{name: "NaN package", stock: "2", minimum: "1", multiple: "1", pack: catalogStringPointer("NaN")},
		{name: "infinite stock", stock: "Infinity", minimum: "1", multiple: "1"},
		{name: "negative stock", stock: "-1", minimum: "1", multiple: "1"},
		{name: "zero minimum", stock: "2", minimum: "0", multiple: "1"},
		{name: "negative minimum", stock: "2", minimum: "-1", multiple: "1"},
		{name: "zero step", stock: "2", minimum: "1", multiple: "0"},
		{name: "negative step", stock: "2", minimum: "1", multiple: "-1"},
		{name: "zero package", stock: "2", minimum: "1", multiple: "1", pack: catalogStringPointer("0")},
		{name: "negative package", stock: "2", minimum: "1", multiple: "1", pack: catalogStringPointer("-1")},
		{name: "not step divisible", stock: "2", minimum: "1", multiple: "0.3"},
		{name: "not package divisible", stock: "2.1", minimum: "1", multiple: "1", pack: catalogStringPointer("0.5")},
		{name: "quantity overflow", stock: "1000000000000000", minimum: "1", multiple: "1"},
		{name: "fractional stock pieces", stock: "1.5", minimum: "1", multiple: "1", pieces: true},
		{name: "fractional minimum pieces", stock: "2", minimum: "0.5", multiple: "0.5", pieces: true},
		{name: "fractional step pieces", stock: "2", minimum: "1", multiple: "0.5", pieces: true},
		{name: "fractional package pieces", stock: "2", minimum: "1", multiple: "1", pack: catalogStringPointer("0.5"), pieces: true},
	}
	for _, tt := range databaseTests {
		t.Run("database "+tt.name, func(t *testing.T) {
			productID, unit := kgID, "kg"
			if tt.pieces {
				productID, unit = pcsID, "pcs"
			}
			_, err := pool.Exec(t.Context(), `INSERT INTO supplier_offers
				(product_id, quantity_unit, supplier_company_id, supplier_sku, price_kopecks,
				stock_quantity, minimum_quantity, order_multiple, package_size)
				VALUES ($1,$2,$3,'invalid-database',100,$4::numeric,$5::numeric,$6::numeric,$7::numeric)`,
				productID,
				unit,
				owner.companyID,
				tt.stock,
				tt.minimum,
				tt.multiple,
				tt.pack,
			)
			var constraint *pgconn.PgError
			if !errors.As(err, &constraint) || constraint.Code != "23514" {
				t.Fatalf("expected a database CHECK failure, got %v", err)
			}
		})
	}
	if catalogCount(t, pool, "supplier_offers") != 0 {
		t.Fatal("invalid quantities reached the database")
	}
	valid := catalogOffer(pcsID, "whole-pieces", 100)
	valid.Stock = 0
	createCatalogOffer(t, pool, owner.externalID, valid)
}

func TestCatalogPublicSearchUsesStemsTyposAndConjunctiveFilters(t *testing.T) {
	pool := catalogTestPool(t)
	one := seedCatalogActor(t, pool, 601, db.CreateCompanyParams{
		Name: "Оптовые поставщики", City: "Москва", IsSupplier: true,
	})
	two := seedCatalogActor(t, pool, 602, db.CreateCompanyParams{
		Name: "Фермер", City: "Тула", IsSupplier: true,
	})
	private := seedCatalogActor(t, pool, 603, db.CreateCompanyParams{
		Name: "Скрытый поставщик", City: "Казань", IsSupplier: true,
	})
	buyer := seedCatalogActor(t, pool, 604, db.CreateCompanyParams{
		Name: "Кафе", City: "Москва", IsBuyer: true,
	})
	milk := createCatalogProduct(t, pool, one.externalID, ProductInput{Name: "Молоко", Category: "Напитки", Unit: "l"})
	vegetables := createCatalogProduct(t, pool, one.externalID, ProductInput{
		Name: "Овощной набор", Description: "Свежая морковь", Category: "Овощи", Unit: "kg",
	})
	createCatalogProduct(t, pool, private.externalID, catalogProduct("Закрытый товар", "kg"))
	inactive := createCatalogProduct(t, pool, private.externalID, catalogProduct("Архив", "kg"))
	archivedOffer := catalogOffer(inactive, "archive", 1)
	archivedOffer.Active = false
	createCatalogOffer(t, pool, private.externalID, archivedOffer)
	cheap := catalogOffer(milk, "cheap", 500)
	cheap.Stock = 0
	cheapID := createCatalogOffer(t, pool, one.externalID, cheap)
	expensive := catalogOffer(milk, "fresh", 1000)
	expensive.Stock = 2000
	expensiveID := createCatalogOffer(t, pool, two.externalID, expensive)
	createCatalogOffer(t, pool, one.externalID, catalogOffer(vegetables, "vegetables", 200))
	configureCatalog(t, pool, one.externalID, SettingsInput{DeliveryCities: []string{" Рязань ", "РЯЗАНЬ"}, DeliveryEstimate: "1 день", Pickup: true})
	for _, tt := range []struct {
		name   string
		filter Filter
		want   []int64
	}{
		{name: "Russian stem in description", filter: Filter{Query: "морковью"}, want: []int64{vegetables}},
		{name: "trigram typo", filter: Filter{Query: "Малоко"}, want: []int64{milk}},
		{name: "category", filter: Filter{Category: "НАПИТКИ"}, want: []int64{milk}},
		{name: "home city", filter: Filter{City: "МОСКВА", Category: "Напитки"}, want: []int64{milk}},
		{name: "delivery city", filter: Filter{City: "РЯЗАНЬ", Category: "Напитки"}, want: []int64{milk}},
		{name: "minimum price", filter: Filter{MinPriceKopecks: catalogMoneyPointer(501)}, want: []int64{milk}},
		{name: "maximum price", filter: Filter{Category: "Напитки", MaxPriceKopecks: catalogMoneyPointer(500)}, want: []int64{milk}},
		{name: "inclusive price bounds", filter: Filter{MinPriceKopecks: catalogMoneyPointer(1000), MaxPriceKopecks: catalogMoneyPointer(1000)}, want: []int64{milk}},
		{name: "availability", filter: Filter{Category: "Напитки", InStockOnly: true}, want: []int64{milk}},
		{name: "filters must match one offer", filter: Filter{City: "Рязань", Category: "Напитки", InStockOnly: true}, want: []int64{}},
		{name: "price and stock must match one offer", filter: Filter{Category: "Напитки", MaxPriceKopecks: catalogMoneyPointer(500), InStockOnly: true}, want: []int64{}},
		{name: "unknown city", filter: Filter{City: "Омск"}, want: []int64{}},
		{name: "escaped wildcard", filter: Filter{Query: "%"}, want: []int64{}},
		{name: "only published products", filter: Filter{}, want: []int64{milk, vegetables}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			view := callCatalog(t, pool, Request{ExternalID: buyer.externalID, Action: SearchProducts, Filter: tt.filter})
			if view.Kind != "products" || !slices.Equal(catalogViewIDs(view), tt.want) {
				t.Fatalf("products = %v (%s), want %v", catalogViewIDs(view), view.Kind, tt.want)
			}
		})
	}
	view := callCatalog(t, pool, Request{ExternalID: buyer.externalID, Action: ProductOffers, ID: milk, Filter: Filter{SortPrice: true}})
	if !slices.Equal(catalogViewIDs(view), []int64{cheapID, expensiveID}) {
		t.Fatalf("same-product price order = %v", catalogViewIDs(view))
	}
	for _, offer := range view.Offers {
		if offer.Stock != 0 || offer.Product.ID != milk {
			t.Fatal("public offer exposed stock or compared a different product")
		}
	}
	if view.Offers[0].Available || !view.Offers[1].Available {
		t.Fatal("public availability did not use actual stock and minimum")
	}
	view = callCatalog(t, pool, Request{ExternalID: buyer.externalID, Action: ProductOffers, ID: milk,
		Filter: Filter{InStockOnly: true, MinPriceKopecks: catalogMoneyPointer(1000), MaxPriceKopecks: catalogMoneyPointer(1000)}})
	if !slices.Equal(catalogViewIDs(view), []int64{expensiveID}) {
		t.Fatal("public offer filters were not applied")
	}
	for _, tt := range []struct {
		name   string
		filter Filter
		want   []int64
	}{
		{name: "supplier stem", filter: Filter{Query: "поставщиками"}, want: []int64{one.companyID}},
		{name: "supplier typo", filter: Filter{Query: "Фирмер"}, want: []int64{two.companyID}},
		{name: "supplier home city", filter: Filter{City: "Тула"}, want: []int64{two.companyID}},
		{name: "supplier delivery city", filter: Filter{City: "РЯЗАНЬ"}, want: []int64{one.companyID}},
		{name: "supplier category price stock", filter: Filter{Category: "Напитки", MinPriceKopecks: catalogMoneyPointer(501), MaxPriceKopecks: catalogMoneyPointer(1000), InStockOnly: true}, want: []int64{two.companyID}},
		{name: "supplier filters match one offer", filter: Filter{City: "Рязань", Category: "Напитки", InStockOnly: true}, want: []int64{}},
		{name: "hidden supplier", filter: Filter{Query: "Скрытый"}, want: []int64{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			view := callCatalog(t, pool, Request{ExternalID: buyer.externalID, Action: SearchSuppliers, Filter: tt.filter})
			if view.Kind != "suppliers" || !slices.Equal(catalogViewIDs(view), tt.want) {
				t.Fatalf("suppliers = %v (%s), want %v", catalogViewIDs(view), view.Kind, tt.want)
			}
		})
	}
	requireCatalogNotice(t, callCatalog(t, pool, Request{ExternalID: buyer.externalID, Action: SupplierCard, ID: private.companyID}))
	requireCatalogNotice(t, callCatalog(t, pool, Request{ExternalID: buyer.externalID, Action: SearchProducts, Filter: Filter{SortPrice: true}}))
	requireCatalogNotice(t, callCatalog(t, pool, Request{ExternalID: one.externalID, Action: SearchProducts}))
}

func TestCatalogPaginatesOwnAndPublicLists(t *testing.T) {
	pool := catalogTestPool(t)
	owner := seedCatalogActor(t, pool, 701, db.CreateCompanyParams{
		Name: "Поставщик 0", City: "Москва", IsSupplier: true,
	})
	buyer := seedCatalogActor(t, pool, 702, db.CreateCompanyParams{
		Name: "Покупатель", City: "Москва", IsBuyer: true,
	})
	shared := createCatalogProduct(t, pool, owner.externalID, catalogProduct("Товар 0", "kg"))
	createCatalogOffer(t, pool, owner.externalID, catalogOffer(shared, "shared", 100))
	for i := 1; i <= 10; i++ {
		productID := createCatalogProduct(t, pool, owner.externalID, catalogProduct(fmt.Sprintf("Товар %d", i), "kg"))
		createCatalogOffer(t, pool, owner.externalID, catalogOffer(productID, fmt.Sprintf("own-%d", i), 100))
		other := seedCatalogActor(t, pool, int64(710+i), db.CreateCompanyParams{
			Name: fmt.Sprintf("Поставщик %d", i), City: "Москва", IsSupplier: true,
		})
		createCatalogOffer(t, pool, other.externalID, catalogOffer(shared, "shared", int64(100+i)))
	}
	for _, tt := range []struct {
		name    string
		request Request
	}{
		{name: "own products", request: Request{ExternalID: owner.externalID, Action: OwnProducts}},
		{name: "own offers", request: Request{ExternalID: owner.externalID, Action: OwnOffers}},
		{name: "public products", request: Request{ExternalID: buyer.externalID, Action: SearchProducts}},
		{name: "public suppliers", request: Request{ExternalID: buyer.externalID, Action: SearchSuppliers}},
		{name: "public offers", request: Request{ExternalID: buyer.externalID, Action: ProductOffers, ID: shared}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			first := callCatalog(t, pool, tt.request)
			tt.request.Page = 1
			second := callCatalog(t, pool, tt.request)
			tt.request.Page = 2
			third := callCatalog(t, pool, tt.request)
			if len(catalogViewIDs(first)) != 10 || !first.HasNext || first.Page != 0 {
				t.Fatal("first page did not retain exactly ten rows and a next-page indicator")
			}
			if len(catalogViewIDs(second)) != 1 || second.HasNext || second.Page != 1 {
				t.Fatal("last page did not contain the eleventh row")
			}
			if len(catalogViewIDs(third)) != 0 || third.HasNext {
				t.Fatal("page after the end was not empty")
			}
			if slices.Contains(catalogViewIDs(first), catalogViewIDs(second)[0]) {
				t.Fatal("pagination repeated a row")
			}
		})
	}
	for _, page := range []int32{-1, 10001} {
		requireCatalogNotice(t, callCatalog(t, pool, Request{ExternalID: buyer.externalID, Action: SearchProducts, Page: page}))
	}
}

func TestCatalogSupplierSettingsRequireConfirmationAndNormalizePublicCard(t *testing.T) {
	pool := catalogTestPool(t)
	owner := seedCatalogActor(t, pool, 801, db.CreateCompanyParams{
		Name: "Условия поставщика", City: "Москва", IsSupplier: true,
	})
	buyer := seedCatalogActor(t, pool, 802, db.CreateCompanyParams{
		Name: "Покупатель", City: "Москва", IsBuyer: true,
	})
	productID := createCatalogProduct(t, pool, owner.externalID, catalogProduct("Кофе", "kg"))
	createCatalogOffer(t, pool, owner.externalID, catalogOffer(productID, "coffee", 10000))
	cardRequest := Request{ExternalID: buyer.externalID, Action: SupplierCard, ID: owner.companyID}
	card := callCatalog(t, pool, cardRequest)
	if card.Kind != "supplier" || card.Supplier.SettingsConfigured {
		t.Fatal("missing settings were presented as configured")
	}
	input := SettingsInput{MinimumOrderKopecks: 12345, DeliveryCostKopecks: 500,
		FreeDeliveryThresholdKopecks: catalogMoneyPointer(20000), DeliveryCities: []string{" Москва ", "МОСКВА", "Тула"},
		Pickup: true, DeliveryEstimate: " 1–2 дня "}
	draft := callCatalog(t, pool, Request{ExternalID: owner.externalID, Action: SetSettings, Settings: input})
	requireCatalogConfirmation(t, draft)
	if catalogCount(t, pool, "supplier_settings") != 0 || callCatalog(t, pool, cardRequest).Supplier.SettingsConfigured {
		t.Fatal("unconfirmed supplier terms became public")
	}
	for _, text := range []string{"123.45 ₽", "5.00 ₽", "200.00 ₽", "москва", "тула", "1–2 дня"} {
		if !strings.Contains(draft.Confirmation.Summary, text) {
			t.Fatalf("settings summary omitted %q", text)
		}
	}
	confirmCatalog(t, pool, owner.externalID, draft)
	card = callCatalog(t, pool, cardRequest)
	settings := card.Supplier.Settings
	if !card.Supplier.SettingsConfigured || settings.MinimumOrderKopecks != 12345 || settings.DeliveryCostKopecks != 500 {
		t.Fatal("confirmed monetary delivery terms were not returned exactly")
	}
	if settings.FreeDeliveryThresholdKopecks == nil || *settings.FreeDeliveryThresholdKopecks != 20000 || !settings.Pickup {
		t.Fatal("free-delivery threshold or pickup was lost")
	}
	if !slices.Equal(settings.DeliveryCities, []string{"москва", "тула"}) || settings.DeliveryEstimate != "1–2 дня" {
		t.Fatal("normalized delivery cities or estimate changed")
	}
	view := callCatalog(t, pool, Request{ExternalID: buyer.externalID, Action: SearchSuppliers})
	if len(view.Suppliers) != 1 || !view.Suppliers[0].SettingsConfigured {
		t.Fatal("supplier listing lost the configured-settings indicator")
	}
	for _, invalid := range []SettingsInput{
		{MinimumOrderKopecks: -1, DeliveryEstimate: "1 день"},
		{DeliveryCostKopecks: -1, DeliveryEstimate: "1 день"},
		{FreeDeliveryThresholdKopecks: catalogMoneyPointer(-1), DeliveryEstimate: "1 день"},
	} {
		requireCatalogNotice(t, callCatalog(t, pool, Request{ExternalID: owner.externalID, Action: SetSettings, Settings: invalid}))
	}
}

func TestCatalogStaleOfferConfirmationsRefreshIntentBeforeApplying(t *testing.T) {
	pool := catalogTestPool(t)
	owner := seedCatalogActor(t, pool, 901, db.CreateCompanyParams{
		Name: "Два владельца", City: "Москва", IsSupplier: true,
	})
	second := addCatalogMember(t, pool, 902, owner.companyID, "owner")
	buyer := seedCatalogActor(t, pool, 903, db.CreateCompanyParams{
		Name: "Покупатель", City: "Москва", IsBuyer: true,
	})
	productID := createCatalogProduct(t, pool, owner.externalID, catalogProduct("Кофе", "kg"))
	offerID := createCatalogOffer(t, pool, owner.externalID, catalogOffer(productID, "coffee", 500))
	for _, tt := range []struct {
		name          string
		action        Action
		intention     OfferInput
		otherAction   Action
		otherChange   OfferInput
		beforePrice   int64
		beforeStock   Quantity
		afterPrice    int64
		afterStock    Quantity
		afterActive   bool
		summaryFields []string
	}{
		{name: "price preserves newer stock", action: SetPrice, intention: OfferInput{PriceKopecks: 900},
			otherAction: SetStock, otherChange: OfferInput{Stock: 2000}, beforePrice: 500, beforeStock: 2000,
			afterPrice: 900, afterStock: 2000, afterActive: true, summaryFields: []string{"9.00 ₽", "Остаток: 2 kg"}},
		{name: "stock preserves newer price", action: SetStock, intention: OfferInput{Stock: 3000},
			otherAction: SetPrice, otherChange: OfferInput{PriceKopecks: 1200}, beforePrice: 1200, beforeStock: 2000,
			afterPrice: 1200, afterStock: 3000, afterActive: true, summaryFields: []string{"12.00 ₽", "Остаток: 3 kg"}},
		{name: "deactivation preserves newer fields", action: DeactivateOffer,
			otherAction: SetPrice, otherChange: OfferInput{PriceKopecks: 1400}, beforePrice: 1400, beforeStock: 3000,
			afterPrice: 1400, afterStock: 3000, afterActive: false, summaryFields: []string{"14.00 ₽", "Активно: нет"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			draft := callCatalog(t, pool, Request{ExternalID: owner.externalID, Action: tt.action, ID: offerID, Offer: tt.intention})
			requireCatalogConfirmation(t, draft)
			other := callCatalog(t, pool, Request{ExternalID: second.externalID, Action: tt.otherAction, ID: offerID, Offer: tt.otherChange})
			confirmCatalog(t, pool, second.externalID, other)
			refreshed := callCatalog(t, pool, Request{ExternalID: owner.externalID, Action: Confirm, Token: draft.Confirmation.Token})
			requireCatalogConfirmation(t, refreshed)
			if refreshed.Confirmation.Token == draft.Confirmation.Token || refreshed.Notice == "" {
				t.Fatal("stale confirmation was not replaced by an explicit new proposal")
			}
			for _, field := range tt.summaryFields {
				if !strings.Contains(refreshed.Confirmation.Summary, field) {
					t.Fatalf("new summary omitted updated field %q", field)
				}
			}
			current := catalogOwnedOffer(t, pool, owner.externalID, offerID)
			if current.PriceKopecks != tt.beforePrice || current.Stock != tt.beforeStock || !current.Active {
				t.Fatal("stale confirmation applied its change before renewed approval")
			}
			requireCatalogStatus(t, pool, draft.Confirmation.Token, "cancelled")
			confirmCatalog(t, pool, owner.externalID, refreshed)
			current = catalogOwnedOffer(t, pool, owner.externalID, offerID)
			if current.PriceKopecks != tt.afterPrice || current.Stock != tt.afterStock || current.Active != tt.afterActive {
				t.Fatalf("renewed intent overwrote concurrent changes: %+v", current.OfferInput)
			}
			requireCatalogNotice(t, callCatalog(t, pool, Request{ExternalID: owner.externalID, Action: Confirm, Token: draft.Confirmation.Token}))
		})
	}
	if catalogCount(t, pool, "supplier_offers") != 1 || catalogCount(t, pool, "products") != 1 {
		t.Fatal("deactivation physically removed catalog history")
	}
	if view := callCatalog(t, pool, Request{ExternalID: buyer.externalID, Action: ProductOffers, ID: productID}); len(view.Offers) != 0 {
		t.Fatal("inactive offer remained public")
	}
	if view := callCatalog(t, pool, Request{ExternalID: buyer.externalID, Action: SearchProducts}); len(view.Products) != 0 {
		t.Fatal("a product without active offers remained public")
	}
	requireCatalogNotice(t, callCatalog(t, pool, Request{ExternalID: buyer.externalID, Action: SupplierCard, ID: owner.companyID}))
}

func TestCatalogStaleSettingsRequireNewApproval(t *testing.T) {
	pool := catalogTestPool(t)
	owner := seedCatalogActor(t, pool, 1001, db.CreateCompanyParams{
		Name: "Условия двух владельцев", City: "Москва", IsSupplier: true,
	})
	second := addCatalogMember(t, pool, 1002, owner.companyID, "owner")
	configureCatalog(t, pool, owner.externalID, SettingsInput{MinimumOrderKopecks: 100, DeliveryEstimate: "1 день"})
	desired := SettingsInput{MinimumOrderKopecks: 500, DeliveryCostKopecks: 100,
		FreeDeliveryThresholdKopecks: catalogMoneyPointer(1000), DeliveryCities: []string{"Тула"}, Pickup: true, DeliveryEstimate: "3 дня"}
	draft := callCatalog(t, pool, Request{ExternalID: owner.externalID, Action: SetSettings, Settings: desired})
	requireCatalogConfirmation(t, draft)
	configureCatalog(t, pool, second.externalID, SettingsInput{MinimumOrderKopecks: 700, DeliveryEstimate: "2 дня"})
	refreshed := callCatalog(t, pool, Request{ExternalID: owner.externalID, Action: Confirm, Token: draft.Confirmation.Token})
	requireCatalogConfirmation(t, refreshed)
	if refreshed.Confirmation.Token == draft.Confirmation.Token || refreshed.Notice == "" {
		t.Fatal("stale settings did not produce a new confirmation")
	}
	var minimum int64
	if err := pool.QueryRow(t.Context(), "SELECT minimum_order_kopecks FROM supplier_settings WHERE company_id=$1", owner.companyID).Scan(&minimum); err != nil {
		t.Fatal(err)
	}
	if minimum != 700 {
		t.Fatal("stale settings replaced newer terms before renewed approval")
	}
	requireCatalogStatus(t, pool, draft.Confirmation.Token, "cancelled")
	for _, field := range []string{"5.00 ₽", "1.00 ₽", "10.00 ₽", "тула", "3 дня"} {
		if !strings.Contains(refreshed.Confirmation.Summary, field) {
			t.Fatalf("renewed settings summary omitted %q", field)
		}
	}
	confirmCatalog(t, pool, owner.externalID, refreshed)
	if err := pool.QueryRow(t.Context(), "SELECT minimum_order_kopecks FROM supplier_settings WHERE company_id=$1", owner.companyID).Scan(&minimum); err != nil {
		t.Fatal(err)
	}
	if minimum != 500 {
		t.Fatal("newly confirmed settings were not applied")
	}
}

func TestCatalogDuplicateSKUFailurePreservesCallerTransaction(t *testing.T) {
	pool := catalogTestPool(t)
	one := seedCatalogActor(t, pool, 1101, db.CreateCompanyParams{
		Name: "Первый поставщик", City: "Москва", IsSupplier: true,
	})
	two := seedCatalogActor(t, pool, 1102, db.CreateCompanyParams{
		Name: "Второй поставщик", City: "Тула", IsSupplier: true,
	})
	productID := createCatalogProduct(t, pool, one.externalID, catalogProduct("Кофе", "kg"))
	input := catalogOffer(productID, "same-sku", 100)
	createCatalogOffer(t, pool, one.externalID, input)
	createCatalogOffer(t, pool, two.externalID, input)
	draft := callCatalog(t, pool, Request{ExternalID: one.externalID, Action: CreateOffer, Offer: input})
	requireCatalogConfirmation(t, draft)
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	view, err := Execute(t.Context(), tx, Request{ExternalID: one.externalID, Action: Confirm, Token: draft.Confirmation.Token})
	if err != nil {
		t.Fatalf("duplicate SKU escaped as a technical failure: %v", err)
	}
	requireCatalogNotice(t, view)
	if !strings.Contains(view.Notice, "Артикул") {
		t.Fatal("duplicate SKU did not return a concrete user-readable conflict")
	}
	if _, err := tx.Exec(t.Context(), `INSERT INTO telegram_updates (update_id,telegram_user_id,chat_id,response)
		VALUES (1,$1,1,'{}'::jsonb)`, one.externalID); err != nil {
		t.Fatalf("expected constraint failure poisoned the caller transaction: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if catalogCount(t, pool, "supplier_offers") != 2 || catalogCount(t, pool, "telegram_updates") != 1 {
		t.Fatal("duplicate SKU produced a duplicate effect or rolled back unrelated update bookkeeping")
	}
	requireCatalogStatus(t, pool, draft.Confirmation.Token, "pending")
}

func TestCatalogFirstSettingsRaceRenewsLosingConfirmation(t *testing.T) {
	pool := catalogTestPool(t)
	owner := seedCatalogActor(t, pool, 1201, db.CreateCompanyParams{Name: "Первый владелец", City: "Москва", IsSupplier: true})
	second := addCatalogMember(t, pool, 1202, owner.companyID, "owner")
	type attempt struct {
		actor int64
		draft View
	}
	attempts := []attempt{}
	for _, item := range []struct{ actor, minimum int64 }{{owner.externalID, 100}, {second.externalID, 200}} {
		draft := callCatalog(t, pool, Request{ExternalID: item.actor, Action: SetSettings, Settings: SettingsInput{MinimumOrderKopecks: item.minimum, DeliveryEstimate: "1 день"}})
		requireCatalogConfirmation(t, draft)
		attempts = append(attempts, attempt{actor: item.actor, draft: draft})
	}
	type outcome struct {
		actor int64
		view  View
		err   error
	}
	start := make(chan struct{})
	results := make(chan outcome, 2)
	for _, item := range attempts {
		go func() {
			<-start
			view, err := runCatalog(t.Context(), pool, Request{ExternalID: item.actor, Action: Confirm, Token: item.draft.Confirmation.Token})
			results <- outcome{actor: item.actor, view: view, err: err}
		}()
	}
	close(start)
	applied := 0
	var renewed outcome
	for range 2 {
		result := <-results
		if result.err != nil {
			t.Fatal(result.err)
		}
		if result.view.Kind == "confirmation" {
			renewed = result
		} else if strings.Contains(result.view.Notice, "сохранены") {
			applied++
		}
	}
	if applied != 1 || renewed.view.Confirmation.Token == "" || catalogCount(t, pool, "supplier_settings") != 1 {
		t.Fatal("first settings race did not produce one effect and one fresh approval request")
	}
	var version int64
	if err := pool.QueryRow(t.Context(), "SELECT version FROM supplier_settings WHERE company_id=$1", owner.companyID).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != 1 {
		t.Fatal("both concurrent first settings were applied")
	}
	confirmCatalog(t, pool, renewed.actor, renewed.view)
	if err := pool.QueryRow(t.Context(), "SELECT version FROM supplier_settings WHERE company_id=$1", owner.companyID).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != 2 {
		t.Fatal("freshly approved settings were not applied")
	}
}

func TestCatalogOwnSettingsAreReadableBeforePublication(t *testing.T) {
	pool := catalogTestPool(t)
	owner := seedCatalogActor(t, pool, 1301, db.CreateCompanyParams{Name: "Без публикаций", City: "Москва", IsSupplier: true})
	member := addCatalogMember(t, pool, 1302, owner.companyID, "member")
	view := callCatalog(t, pool, Request{ExternalID: owner.externalID, Action: OwnSettings})
	if view.Kind != "settings" || view.Supplier.SettingsConfigured || !IsRead(OwnSettings) {
		t.Fatal("unconfigured private supplier settings not readable")
	}
	configureCatalog(t, pool, owner.externalID, SettingsInput{MinimumOrderKopecks: 500, DeliveryEstimate: "1–2 дня", Pickup: true})
	view = callCatalog(t, pool, Request{ExternalID: member.externalID, Action: OwnSettings})
	if !view.Supplier.SettingsConfigured || view.Supplier.Settings.MinimumOrderKopecks != 500 || view.CanWrite {
		t.Fatal("member read access was conflated with settings mutation permission")
	}
	if catalogCount(t, pool, "supplier_offers") != 0 {
		t.Fatal("viewing settings published an offer")
	}
}

type catalogActor struct {
	externalID, userID, companyID int64
}

func catalogTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Fatal("TEST_DATABASE_URL is required; use a separate test database")
	}
	admin, err := pgxpool.New(t.Context(), url)
	if err != nil {
		t.Fatal("invalid test database configuration")
	}
	t.Cleanup(admin.Close)
	schema := pgx.Identifier{"test_catalog_" + strings.ToLower(rand.Text())}.Sanitize()
	if _, err := admin.Exec(t.Context(), "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE") })
	config, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal("invalid test database configuration")
	}
	config.MaxConns = 12
	config.ConnConfig.RuntimeParams["search_path"] = schema + ",public"
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal("invalid test database configuration")
	}
	t.Cleanup(pool.Close)
	for _, file := range []string{"00002_registration.sql", "00003_catalog.sql"} {
		migration, err := os.ReadFile("../../db/migrations/" + file)
		if err != nil {
			t.Fatal(err)
		}
		up := strings.Split(string(migration), "-- +goose Down")[0]
		if _, err := pool.Exec(t.Context(), up); err != nil {
			t.Fatalf("apply test migration %s: %v", file, err)
		}
	}
	return pool
}

func seedCatalogActor(t *testing.T, pool *pgxpool.Pool, externalID int64, input db.CreateCompanyParams) catalogActor {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	q := db.New(tx)
	user, err := q.UpsertUser(t.Context(), externalID)
	if err != nil {
		t.Fatal(err)
	}
	input.Address, input.ContactDetails = "Тестовая улица, 1", "test@example.test"
	company, err := q.CreateCompany(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	if err := q.CreateOwnerMembership(t.Context(), db.CreateOwnerMembershipParams{UserID: user.ID, CompanyID: company.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.SetActiveCompany(t.Context(), db.SetActiveCompanyParams{CompanyID: company.ID, TelegramUserID: externalID}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return catalogActor{externalID: externalID, userID: user.ID, companyID: company.ID}
}

func addCatalogMember(t *testing.T, pool *pgxpool.Pool, externalID, companyID int64, role string) catalogActor {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	q := db.New(tx)
	user, err := q.UpsertUser(t.Context(), externalID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), "INSERT INTO company_members(user_id,company_id,role) VALUES($1,$2,$3)", user.ID, companyID, role); err != nil {
		t.Fatal(err)
	}
	if _, err := q.SetActiveCompany(t.Context(), db.SetActiveCompanyParams{CompanyID: companyID, TelegramUserID: externalID}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return catalogActor{externalID: externalID, userID: user.ID, companyID: companyID}
}

func runCatalog(ctx context.Context, pool *pgxpool.Pool, request Request) (View, error) {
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

func callCatalog(t *testing.T, pool *pgxpool.Pool, request Request) View {
	t.Helper()
	view, err := runCatalog(t.Context(), pool, request)
	if err != nil {
		t.Fatalf("catalog %s: %v", request.Action, err)
	}
	return view
}

func requireCatalogConfirmation(t *testing.T, view View) {
	t.Helper()
	if view.Kind != "confirmation" || view.Confirmation.Token == "" || view.Confirmation.Summary == "" {
		t.Fatalf("expected a concrete confirmation, got kind %q and notice %q", view.Kind, view.Notice)
	}
}

func requireCatalogNotice(t *testing.T, view View) {
	t.Helper()
	if view.Kind != "notice" || view.Notice == "" || view.Confirmation.Token != "" {
		t.Fatalf("expected a notice without an executable proposal, got kind %q and notice %q", view.Kind, view.Notice)
	}
}

func confirmCatalog(t *testing.T, pool *pgxpool.Pool, externalID int64, draft View) int64 {
	t.Helper()
	requireCatalogConfirmation(t, draft)
	view := callCatalog(t, pool, Request{ExternalID: externalID, Action: Confirm, Token: draft.Confirmation.Token})
	requireCatalogNotice(t, view)
	if !strings.Contains(view.Notice, "сохранены") {
		t.Fatalf("confirmation did not apply: %s", view.Notice)
	}
	var id int64
	if err := pool.QueryRow(t.Context(), "SELECT result_id FROM catalog_confirmations WHERE token=$1 AND status='confirmed'", draft.Confirmation.Token).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func createCatalogProduct(t *testing.T, pool *pgxpool.Pool, externalID int64, input ProductInput) int64 {
	t.Helper()
	draft := callCatalog(t, pool, Request{ExternalID: externalID, Action: CreateProduct, Product: input})
	return confirmCatalog(t, pool, externalID, draft)
}

func createCatalogOffer(t *testing.T, pool *pgxpool.Pool, externalID int64, input OfferInput) int64 {
	t.Helper()
	draft := callCatalog(t, pool, Request{ExternalID: externalID, Action: CreateOffer, Offer: input})
	return confirmCatalog(t, pool, externalID, draft)
}

func configureCatalog(t *testing.T, pool *pgxpool.Pool, externalID int64, input SettingsInput) {
	t.Helper()
	draft := callCatalog(t, pool, Request{ExternalID: externalID, Action: SetSettings, Settings: input})
	confirmCatalog(t, pool, externalID, draft)
}

func catalogProduct(name, unit string) ProductInput {
	return ProductInput{Name: name, Category: "Категория", Unit: unit}
}

func catalogOffer(productID int64, sku string, price int64) OfferInput {
	return OfferInput{ProductID: productID, SKU: sku, PriceKopecks: price,
		Stock: 1000, Minimum: 1000, Multiple: 1000, Active: true}
}

func catalogCount(t *testing.T, pool *pgxpool.Pool, table string) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(t.Context(), "SELECT count(*) FROM "+pgx.Identifier{table}.Sanitize()).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func catalogViewIDs(view View) []int64 {
	ids := []int64{}
	for _, product := range view.Products {
		ids = append(ids, product.ID)
	}
	for _, offer := range view.Offers {
		ids = append(ids, offer.ID)
	}
	for _, supplier := range view.Suppliers {
		ids = append(ids, supplier.ID)
	}
	return ids
}

func catalogOwnedOffer(t *testing.T, pool *pgxpool.Pool, externalID, offerID int64) Offer {
	t.Helper()
	view := callCatalog(t, pool, Request{ExternalID: externalID, Action: OwnOffers})
	for _, offer := range view.Offers {
		if offer.ID == offerID {
			return offer
		}
	}
	t.Fatalf("owned offer %d missing", offerID)
	return Offer{}
}

func requireCatalogStatus(t *testing.T, pool *pgxpool.Pool, token, want string) {
	t.Helper()
	var status string
	if err := pool.QueryRow(t.Context(), "SELECT status FROM catalog_confirmations WHERE token=$1", token).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != want {
		t.Fatalf("confirmation status = %q, want %q", status, want)
	}
}

func catalogMoneyPointer(value int64) *int64    { return &value }
func catalogStringPointer(value string) *string { return &value }
