package catalog

import (
	"strings"
	"testing"
)

func TestProductAndSettingsValidation(t *testing.T) {
	product, err := normalizeProduct(ProductInput{Name: " Кофе ", Category: "Напитки", Unit: "kg"})
	if err != nil || product.Name != "Кофе" {
		t.Fatalf("product normalization failed: %v", err)
	}
	if _, err := normalizeProduct(ProductInput{Name: "Кофе", Category: "Напитки", Unit: "bag"}); err == nil {
		t.Fatal("unsupported base unit accepted")
	}
	if _, err := normalizeProduct(ProductInput{Name: strings.Repeat("я", 201), Category: "Кофе", Unit: "kg"}); err == nil {
		t.Fatal("unbounded product name")
	}
	settings, err := normalizeSettings(SettingsInput{DeliveryCities: []string{" Москва ", "МОСКВА", "Тула"}, DeliveryEstimate: "1–2 дня"})
	if err != nil || len(settings.DeliveryCities) != 2 || settings.DeliveryCities[0] != "москва" {
		t.Fatalf("city normalization failed: %v", err)
	}
	if _, err := normalizeSettings(SettingsInput{MinimumOrderKopecks: -1, DeliveryEstimate: "1 день"}); err == nil {
		t.Fatal("negative minimum order")
	}
}

func TestSearchCannotCompareUnrelatedProducts(t *testing.T) {
	if _, err := normalizeFilter(Filter{SortPrice: true}, SearchProducts); err == nil {
		t.Fatal("price ranking across unrelated products must be rejected")
	}
	minimum, maximum := int64(200), int64(100)
	if _, err := normalizeFilter(Filter{MinPriceKopecks: &minimum, MaxPriceKopecks: &maximum}, ProductOffers); err == nil {
		t.Fatal("inverted price range accepted")
	}
}
