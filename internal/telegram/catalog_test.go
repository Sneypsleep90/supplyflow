package telegram

import (
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/jackc/pgx/v5/pgxpool"

	"supplyflow/internal/catalog"
	"supplyflow/internal/postgres/db"
)

func catalogMessage(text string) Update {
	return Update{ID: 123, Message: &Message{
		From: &User{ID: 42}, Chat: Chat{ID: 42, Type: "private"}, Text: text,
	}}
}

func TestCatalogCommandsMapTypedRequests(t *testing.T) {
	t.Parallel()
	quantity := func(text string) catalog.Quantity {
		value, err := catalog.ParseQuantity(text)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	packageSize := quantity("0.25")
	minimumPrice, maximumPrice := int64(150), int64(900)
	freeThreshold := int64(90000)
	tests := []struct {
		name, text string
		want       catalog.Request
	}{
		{name: "home", text: "/catalog", want: catalog.Request{Action: catalog.Home}},
		{name: "help with bot suffix", text: "/catalog_help@SupplyFlowBot", want: catalog.Request{Action: catalog.Home}},
		{name: "create product", text: "/product_add Молоко 3.2%|-|Молочное|Ферма|l", want: catalog.Request{
			Action:  catalog.CreateProduct,
			Product: catalog.ProductInput{Name: "Молоко 3.2%", Category: "Молочное", Brand: "Ферма", Unit: "l"},
		}},
		{name: "create offer", text: "/offer_add 7|MLK-1|12900|20|0.5|0.25|0.25", want: catalog.Request{
			Action: catalog.CreateOffer,
			Offer: catalog.OfferInput{ProductID: 7, SKU: "MLK-1", PriceKopecks: 12900,
				Stock: quantity("20"), Minimum: quantity("0.5"), Multiple: packageSize,
				PackageSize: &packageSize, Active: true},
		}},
		{name: "edit offer", text: "/offer_edit 9|NEW|15000|10|1|1|-|no", want: catalog.Request{
			Action: catalog.EditOffer, ID: 9,
			Offer: catalog.OfferInput{SKU: "NEW", PriceKopecks: 15000, Stock: quantity("10"),
				Minimum: quantity("1"), Multiple: quantity("1"), Active: false},
		}},
		{name: "price", text: "/price 9|10500", want: catalog.Request{
			Action: catalog.SetPrice, ID: 9, Offer: catalog.OfferInput{PriceKopecks: 10500},
		}},
		{name: "stock", text: "/stock 9|0", want: catalog.Request{Action: catalog.SetStock, ID: 9}},
		{name: "off", text: "/offer_off 9", want: catalog.Request{Action: catalog.DeactivateOffer, ID: 9}},
		{name: "view own settings", text: "/supplier_settings", want: catalog.Request{Action: catalog.OwnSettings}},
		{name: "settings", text: "/supplier_settings 10000|500|90000|Москва, Тула|yes|Завтра до 12:00", want: catalog.Request{
			Action: catalog.SetSettings,
			Settings: catalog.SettingsInput{MinimumOrderKopecks: 10000, DeliveryCostKopecks: 500,
				FreeDeliveryThresholdKopecks: &freeThreshold, DeliveryCities: []string{"Москва", "Тула"},
				Pickup: true, DeliveryEstimate: "Завтра до 12:00"},
		}},
		{name: "own products", text: "/my_products 3", want: catalog.Request{Action: catalog.OwnProducts, Page: 2}},
		{name: "own offers", text: "/my_catalog", want: catalog.Request{Action: catalog.OwnOffers}},
		{name: "search filters", text: "/search молоко|Москва|Молочное|150|900|yes|4", want: catalog.Request{
			Action: catalog.SearchProducts, Page: 3,
			Filter: catalog.Filter{Query: "молоко", City: "Москва", Category: "Молочное",
				MinPriceKopecks: &minimumPrice, MaxPriceKopecks: &maximumPrice, InStockOnly: true},
		}},
		{name: "browse", text: "/search", want: catalog.Request{Action: catalog.SearchProducts}},
		{name: "search unset trailing fields", text: "/search кофе|-|Напитки||||", want: catalog.Request{
			Action: catalog.SearchProducts, Filter: catalog.Filter{Query: "кофе", Category: "Напитки"},
		}},
		{name: "suppliers", text: "/suppliers ферма|Тула|2", want: catalog.Request{
			Action: catalog.SearchSuppliers, Page: 1, Filter: catalog.Filter{Query: "ферма", City: "Тула"},
		}},
		{name: "same product price sort", text: "/offers 7|2", want: catalog.Request{
			Action: catalog.ProductOffers, ID: 7, Page: 1, Filter: catalog.Filter{SortPrice: true},
		}},
		{name: "supplier card", text: "/supplier 8", want: catalog.Request{Action: catalog.SupplierCard, ID: 8}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, recognized, err := catalogRequest(t.Context(), nil, catalogMessage(test.text), 42)
			if err != nil || !recognized {
				t.Fatalf("catalogRequest: recognized=%v err=%v", recognized, err)
			}
			test.want.ExternalID = 42
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("got %#v; want %#v", got, test.want)
			}
		})
	}
}

func TestCatalogRejectsMalformedNumbersAndFields(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		"/price 1|1.5", "/price 1|+100", "/price 1|-1", "/price 1|1e3",
		"/price 1|9223372036854775808", "/price 1|１００", "/price 1|NaN",
		"/stock 1|0.0001", "/stock 1|1e2", "/stock 1|+1", "/stock 1|-1",
		"/supplier 0", "/supplier -1", "/supplier +1", "/supplier 9223372036854775808",
		"/my_products 0", "/my_catalog -1", "/my_products 2147483649", "/my_catalog 1|2",
		"/offer_add 1|SKU|10|1|1|1|-|yes", "/offer_edit 1|SKU|10|1|1|1|-|maybe",
		"/supplier_settings 1|2|-|-|maybe|Завтра", "/product_add only a name",
		"/search q|||||maybe", "/search q|||||||extra",
	} {
		t.Run(text, func(t *testing.T) {
			_, recognized, err := catalogRequest(t.Context(), nil, catalogMessage(text), 42)
			if !recognized || err == nil {
				t.Fatalf("malformed command accepted: recognized=%v err=%v", recognized, err)
			}
			var inputError catalogInputError
			if !errors.As(err, &inputError) {
				t.Fatal("invalid input must have a distinguishable safe error type")
			}
			if strings.Contains(err.Error(), text) {
				t.Fatal("validation error reflects raw user input")
			}
		})
	}
}

func TestCatalogIgnoresOtherCommandsAndUntrustedIdentity(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"/start", "/cancel", "yes", "Молоко"} {
		if _, recognized, err := catalogRequest(t.Context(), nil, catalogMessage(text), 42); recognized || err != nil {
			t.Fatalf("noncatalog message %q was recognized", text)
		}
	}
	for _, mutate := range []func(*Update){
		func(u *Update) { u.Message.Chat.Type = "group" },
		func(u *Update) { u.Message.Chat.ID = 99 },
		func(u *Update) { u.Message.From.ID = 99 },
		func(u *Update) { u.Message.From.IsBot = true },
		func(u *Update) { u.Message.From = nil },
	} {
		u := catalogMessage("/catalog")
		mutate(&u)
		if _, recognized, _ := catalogRequest(t.Context(), nil, u, 42); recognized {
			t.Fatal("untrusted identity accepted")
		}
	}
}

func TestCatalogStoredPaginationBindsIdentityAndCompany(t *testing.T) {
	t.Parallel()
	request := catalog.Request{Action: catalog.SearchProducts, ExternalID: 42, ExpectedCompanyID: 7,
		Filter: catalog.Filter{Query: "Молоко", City: "Тула"}}
	encoded, err := json.Marshal(response{ChatID: 42, CatalogRequest: &request, CatalogCompanyID: 7})
	if err != nil {
		t.Fatal(err)
	}
	stored := db.TelegramUpdate{UpdateID: 3, TelegramUserID: 42, ChatID: 42, Response: encoded}
	got, err := restoreCatalogRequest(stored, 42)
	if err != nil || !reflect.DeepEqual(got, request) {
		t.Fatalf("stored request not restored: %#v err=%v", got, err)
	}
	if _, err := restoreCatalogRequest(stored, 99); err == nil {
		t.Fatal("another user's pagination accepted")
	}
	stored.ChatID = 99
	if _, err := restoreCatalogRequest(stored, 42); err == nil {
		t.Fatal("another chat's pagination accepted")
	}
	stored.ChatID = 42
	for _, change := range []func(*response){
		func(r *response) { r.ChatID = 99 },
		func(r *response) { r.CatalogCompanyID = 8 },
		func(r *response) { r.CatalogRequest = nil },
		func(r *response) { r.CatalogRequest.Action = catalog.SetPrice },
		func(r *response) { r.CatalogRequest.ExternalID = 99 },
	} {
		copyRequest := request
		result := response{ChatID: 42, CatalogRequest: &copyRequest, CatalogCompanyID: 7}
		change(&result)
		stored.Response, _ = json.Marshal(result)
		if _, err := restoreCatalogRequest(stored, 42); err == nil {
			t.Fatal("unsafe stored request accepted")
		}
	}
}

func TestRenderCatalogConfirmationRoundTrip(t *testing.T) {
	t.Parallel()
	view := catalog.View{Kind: "confirmation", CompanyID: 7, Confirmation: catalog.Confirmation{
		Token: "abcdefghijklmnopqrstuvwxyz", Summary: "Цена предложения #3: 105.00 RUB за kg. Остаток: 2 kg.",
	}}
	result := renderCatalog(42, 123, view, catalog.Request{Action: catalog.SetPrice})
	if !strings.Contains(result.Text, view.Confirmation.Summary) || result.CatalogRequest != nil || !result.CatalogOwnerOnly {
		t.Fatal("confirmation did not preserve complete summary and mutation authorization metadata")
	}
	for _, row := range result.Markup.Rows {
		for _, item := range row {
			if len(item.Data) > 64 {
				t.Fatal("callback exceeds Telegram limit")
			}
			if strings.HasPrefix(item.Data, "k:yes:") || strings.HasPrefix(item.Data, "k:no:") {
				update := Update{ID: 124, Callback: &Callback{From: User{ID: 42},
					Message: &Message{Chat: Chat{ID: 42, Type: "private"}}, Data: item.Data}}
				request, recognized, err := catalogRequest(t.Context(), nil, update, 42)
				if err != nil || !recognized || request.Token != view.Confirmation.Token {
					t.Fatalf("confirmation callback did not round trip: %#v err=%v", request, err)
				}
			}
		}
	}
}

func TestRenderCatalogHidesPublicStockAndStoresOnlyActingCompany(t *testing.T) {
	t.Parallel()
	stock, _ := catalog.ParseQuantity("9876543.125")
	minimum, _ := catalog.ParseQuantity("1")
	view := catalog.View{Kind: "offers", CompanyID: 7, Offers: []catalog.Offer{{
		ID: 1, SupplierID: 99, SupplierName: "Ферма", SupplierCity: "Тула", Available: true,
		Product:    catalog.Product{ID: 3, ProductInput: catalog.ProductInput{Name: "Молоко", Unit: "l"}},
		OfferInput: catalog.OfferInput{SKU: "SKU", PriceKopecks: 12000, Stock: stock, Minimum: minimum, Multiple: minimum},
	}}}
	request := catalog.Request{ExternalID: 42, Action: catalog.ProductOffers, ID: 3}
	result := renderCatalog(42, 123, view, request)
	if strings.Contains(result.Text, "9876543") || strings.Contains(result.Text, "Остаток:") {
		t.Fatal("public offer disclosed exact stock")
	}
	if !reflect.DeepEqual(result.AccessCompanyIDs, []int64{7}) || result.CatalogCompanyID != 7 || result.CatalogOwnerOnly {
		t.Fatal("public supplier was treated as a company membership requirement")
	}
	if result.CatalogRequest == nil || result.CatalogRequest.ExpectedCompanyID != 7 {
		t.Fatal("read-only callback request did not bind acting company")
	}
	if request.ExpectedCompanyID != 0 {
		t.Fatal("render mutated original request")
	}
	view.Kind = "own_offers"
	own := renderCatalog(42, 123, view, catalog.Request{Action: catalog.OwnOffers})
	if !strings.Contains(own.Text, "9876543.125") {
		t.Fatal("supplier's own offer does not show exact stock")
	}
}

func TestRenderCatalogBoundsUnicodeMessagesAndCallbacks(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("🧀", 500)
	view := catalog.View{Kind: "offers", CompanyID: 7, Page: math.MaxInt32 - 1, HasNext: true,
		Notice: strings.Repeat("🧀", 150), Offers: []catalog.Offer{}}
	maximum := catalog.MaxQuantity
	for range 10 {
		view.Offers = append(view.Offers, catalog.Offer{
			ID: math.MaxInt64, SupplierID: math.MaxInt64, SupplierName: long, SupplierCity: long,
			Product: catalog.Product{ID: math.MaxInt64, ProductInput: catalog.ProductInput{
				Name: long, Description: long, Category: long, Brand: long, Unit: "kg",
			}},
			OfferInput: catalog.OfferInput{SKU: long, PriceKopecks: math.MaxInt64,
				Stock: maximum, Minimum: maximum, Multiple: maximum, PackageSize: &maximum},
		})
	}
	for _, kind := range []string{"offers", "own_offers"} {
		view.Kind = kind
		result := renderCatalog(42, math.MaxInt64, view, catalog.Request{Action: catalog.ProductOffers})
		if size := len(utf16.Encode([]rune(result.Text))); size > 4096 {
			t.Fatalf("Telegram message too long: %d UTF-16 units", size)
		}
		if strings.Count(result.Text, "Обновлено:") != 10 {
			t.Fatalf("%s did not retain all 10 complete offer cards", kind)
		}
		for _, row := range result.Markup.Rows {
			for _, item := range row {
				if len(item.Data) > 64 {
					t.Fatalf("Telegram callback too long: %q", item.Data)
				}
			}
		}
	}
}

func TestCatalogCallbacksRejectMalformedAndOversizedData(t *testing.T) {
	t.Parallel()
	for _, data := range []string{
		"k:yes:short", "k:no:abcdefghijklmnopqrstuvwxyz!", "k:yes:" + strings.Repeat("x", 100),
		"k:page:1:-1", "k:page:1:2147483648", "k:offers:1:0", "k:supplier:1:+2", "k:unknown",
	} {
		t.Run(data, func(t *testing.T) {
			update := Update{ID: 124, Callback: &Callback{From: User{ID: 42},
				Message: &Message{Chat: Chat{ID: 42, Type: "private"}}, Data: data}}
			_, recognized, err := catalogRequest(t.Context(), nil, update, 42)
			if !recognized || err == nil {
				t.Fatalf("malformed callback accepted: recognized=%v err=%v", recognized, err)
			}
		})
	}
}

func TestCatalogCallbackNavigationPreservesFiltersAndCompany(t *testing.T) {
	t.Parallel()
	request := catalog.Request{Action: catalog.SearchProducts, ExternalID: 42, ExpectedCompanyID: 7,
		Page: 3, Filter: catalog.Filter{Query: "Молоко", City: "Тула"}}
	for _, test := range []struct {
		kind   string
		value  int64
		action catalog.Action
		id     int64
		page   int32
	}{
		{kind: "page", value: 4, action: catalog.SearchProducts, page: 4},
		{kind: "offers", value: 9, action: catalog.ProductOffers, id: 9},
		{kind: "supplier", value: 8, action: catalog.SupplierCard, id: 8},
	} {
		t.Run(test.kind, func(t *testing.T) {
			got, err := catalogNavigate(request, test.kind, test.value)
			if err != nil || got.Action != test.action || got.ID != test.id || got.Page != test.page {
				t.Fatalf("navigation got %#v err=%v", got, err)
			}
			if got.ExpectedCompanyID != 7 || got.Filter.Query != request.Filter.Query || got.Filter.City != request.Filter.City {
				t.Fatal("navigation lost company binding or search filters")
			}
			if test.kind == "offers" && !got.Filter.SortPrice {
				t.Fatal("same-product offers must be price sorted")
			}
		})
	}
}

func TestRenderCatalogSupplierSettingsAndRoleHelp(t *testing.T) {
	t.Parallel()
	unconfigured := renderCatalog(42, 123, catalog.View{Kind: "supplier", Supplier: catalog.Supplier{
		ID: 9, Name: "Ферма", City: "Тула", Address: "Лесная 1", Contact: "+7 000",
	}}, catalog.Request{Action: catalog.SupplierCard})
	if !strings.Contains(unconfigured.Text, "не настроены") || strings.Contains(unconfigured.Text, "Доставка: 0") {
		t.Fatal("unconfigured supplier implies free delivery")
	}
	threshold := int64(100000)
	configured := renderCatalog(42, 123, catalog.View{Kind: "supplier", Supplier: catalog.Supplier{
		ID: 9, SettingsConfigured: true, Settings: catalog.SettingsInput{
			MinimumOrderKopecks: 50000, DeliveryCostKopecks: 10000,
			FreeDeliveryThresholdKopecks: &threshold, DeliveryCities: []string{"Тула", "Москва"},
			Pickup: true, DeliveryEstimate: "Завтра",
		},
	}}, catalog.Request{Action: catalog.SupplierCard})
	for _, text := range []string{"500.00 ₽", "100.00 ₽", "1000.00 ₽", "Тула, Москва", "Самовывоз: да", "Завтра"} {
		if !strings.Contains(configured.Text, text) {
			t.Fatalf("supplier settings missing %q", text)
		}
	}
	buyer := renderCatalog(42, 123, catalog.View{Kind: "home", IsBuyer: true}, catalog.Request{Action: catalog.Home})
	if !strings.Contains(buyer.Text, "/search") || strings.Contains(buyer.Text, "/offer_add") {
		t.Fatal("buyer help does not match activity")
	}
	staff := renderCatalog(42, 123, catalog.View{Kind: "home", IsSupplier: true}, catalog.Request{Action: catalog.Home})
	if !strings.Contains(staff.Text, "/my_catalog") || strings.Contains(staff.Text, "/offer_add") {
		t.Fatal("supplier staff help does not match permissions")
	}
	owner := renderCatalog(42, 123, catalog.View{Kind: "home", IsSupplier: true, CanWrite: true}, catalog.Request{Action: catalog.Home})
	if !strings.Contains(owner.Text, "/offer_add") || !strings.Contains(owner.Text, "/supplier_settings") {
		t.Fatal("supplier owner help omits editing commands")
	}
}

func TestRenderCatalogNeverConfirmsTruncatedSummary(t *testing.T) {
	t.Parallel()
	view := catalog.View{Kind: "confirmation", Confirmation: catalog.Confirmation{
		Token: "abcdefghijklmnopqrstuvwxyz", Summary: strings.Repeat("🧀", 2000),
	}}
	result := renderCatalog(42, 123, view, catalog.Request{Action: catalog.SetPrice})
	for _, row := range result.Markup.Rows {
		for _, item := range row {
			if strings.HasPrefix(item.Data, "k:yes:") {
				t.Fatal("truncated critical summary can be confirmed")
			}
		}
	}
}

func TestCatalogDatabaseFailuresRemainRetryable(t *testing.T) {
	t.Parallel()
	pool, err := pgxpool.New(t.Context(), "postgresql://localhost/supplyflow?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	pool.Close()
	update := Update{ID: 124, Callback: &Callback{From: User{ID: 42},
		Message: &Message{Chat: Chat{ID: 42, Type: "private"}}, Data: "k:page:123:1"}}
	_, recognized, err := catalogRequest(t.Context(), db.New(pool), update, 42)
	if !recognized || err == nil {
		t.Fatalf("database failure was lost: recognized=%v err=%v", recognized, err)
	}
	var inputError catalogInputError
	if errors.As(err, &inputError) {
		t.Fatal("database failure was converted to a user input error and would acknowledge the update")
	}
}

func TestCatalogSupplierNavigationClearsProductPriceSort(t *testing.T) {
	t.Parallel()
	request := catalog.Request{ExternalID: 42, ExpectedCompanyID: 7, Action: catalog.ProductOffers,
		ID: 3, Filter: catalog.Filter{City: "Тула", SortPrice: true}}
	got, err := catalogNavigate(request, "supplier", 9)
	if err != nil || got.Action != catalog.SupplierCard || got.ID != 9 || got.ExpectedCompanyID != 7 {
		t.Fatalf("supplier navigation: %#v err=%v", got, err)
	}
	if got.Filter.SortPrice {
		t.Fatal("supplier card inherited product-only price sorting")
	}
}

func TestRenderCatalogOwnSettingsReadAndMenu(t *testing.T) {
	t.Parallel()
	view := catalog.View{Kind: "home", CompanyID: 7, IsSupplier: true}
	home := renderCatalog(42, 123, view, catalog.Request{Action: catalog.Home})
	found := false
	for _, row := range home.Markup.Rows {
		for _, item := range row {
			if item.Data != "k:settings" {
				continue
			}
			found = true
			update := Update{ID: 124, Callback: &Callback{From: User{ID: 42},
				Message: &Message{Chat: Chat{ID: 42, Type: "private"}}, Data: item.Data}}
			request, recognized, err := catalogRequest(t.Context(), nil, update, 42)
			if err != nil || !recognized || request.Action != catalog.OwnSettings {
				t.Fatalf("own settings button: %#v recognized=%v err=%v", request, recognized, err)
			}
		}
	}
	if !found || !strings.Contains(home.Text, "/supplier_settings — мои условия поставки") {
		t.Fatal("supplier menu/help omits read-only own settings")
	}
	view.Kind, view.Supplier = "settings", catalog.Supplier{ID: 7, Name: "Ферма"}
	result := renderCatalog(42, 123, view, catalog.Request{Action: catalog.OwnSettings})
	if !strings.Contains(result.Text, "Мои условия поставки") || !strings.Contains(result.Text, "не настроены") {
		t.Fatal("own unconfigured settings are not labelled clearly")
	}
	if result.CatalogRequest == nil || result.CatalogRequest.Action != catalog.OwnSettings || result.CatalogOwnerOnly {
		t.Fatal("viewing own settings must remain a replayable read available to supplier staff")
	}
}
