package catalog

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

type userError string

func (e userError) Error() string { return string(e) }

func checkText(label, value string, minimum, maximum int, multiline bool) error {
	length := utf8.RuneCountInString(value)
	invalid := strings.ContainsFunc(value, func(r rune) bool { return unicode.IsControl(r) && !(multiline && r == '\n') })
	if !utf8.ValidString(value) || invalid || length < minimum || length > maximum {
		return userError(fmt.Sprintf("%s: допустимо от %d до %d символов.", label, minimum, maximum))
	}
	return nil
}

func normalizeProduct(input ProductInput) (ProductInput, error) {
	input.Name, input.Description = strings.TrimSpace(input.Name), strings.TrimSpace(input.Description)
	input.Category, input.Brand = strings.TrimSpace(input.Category), strings.TrimSpace(input.Brand)
	input.Unit = strings.ToLower(strings.TrimSpace(input.Unit))
	fields := []struct {
		label, value     string
		minimum, maximum int
		multiline        bool
	}{
		{label: "Название", value: input.Name, minimum: 1, maximum: 200},
		{label: "Описание", value: input.Description, maximum: 1000, multiline: true},
		{label: "Категория", value: input.Category, minimum: 1, maximum: 120},
		{label: "Бренд", value: input.Brand, maximum: 120},
	}
	for _, f := range fields {
		if err := checkText(f.label, f.value, f.minimum, f.maximum, f.multiline); err != nil {
			return input, err
		}
	}
	switch input.Unit {
	case "kg", "l", "pcs":
	default:
		return input, userError("Единица должна быть kg, l или pcs.")
	}
	return input, nil
}

func normalizeOffer(input OfferInput, unit string) (OfferInput, error) {
	input.SKU = strings.TrimSpace(input.SKU)
	if err := checkText("Артикул", input.SKU, 1, 80, false); err != nil {
		return input, err
	}
	if input.PriceKopecks <= 0 {
		return input, userError("Цена должна быть положительным целым числом копеек за базовую единицу.")
	}
	if err := ValidateQuantities(unit, input.Stock, input.Minimum, input.Multiple, input.PackageSize); err != nil {
		return input, userError(err.Error())
	}
	return input, nil
}

func normalizeSettings(input SettingsInput) (SettingsInput, error) {
	invalidMoney := input.MinimumOrderKopecks < 0 || input.DeliveryCostKopecks < 0
	if invalidMoney || (input.FreeDeliveryThresholdKopecks != nil && *input.FreeDeliveryThresholdKopecks < 0) {
		return input, userError("Суммы условий доставки не могут быть отрицательными.")
	}
	if len(input.DeliveryCities) > 10 {
		return input, userError("Укажите не более 10 городов доставки.")
	}
	cities := make([]string, 0, len(input.DeliveryCities))
	seen := map[string]bool{}
	for _, city := range input.DeliveryCities {
		city = strings.ToLower(strings.TrimSpace(city))
		if err := checkText("Город доставки", city, 1, 120, false); err != nil {
			return input, err
		}
		if !seen[city] {
			cities = append(cities, city)
			seen[city] = true
		}
	}
	input.DeliveryCities = cities
	input.DeliveryEstimate = strings.TrimSpace(input.DeliveryEstimate)
	if err := checkText("Срок доставки", input.DeliveryEstimate, 1, 200, false); err != nil {
		return input, err
	}
	return input, nil
}

func normalizeFilter(input Filter, action Action) (Filter, error) {
	input.Query, input.City, input.Category = strings.TrimSpace(input.Query), strings.TrimSpace(input.City), strings.TrimSpace(input.Category)
	for _, field := range []struct {
		label, value string
		limit        int
	}{
		{label: "Поисковая строка", value: input.Query, limit: 100},
		{label: "Город", value: input.City, limit: 120},
		{label: "Категория", value: input.Category, limit: 120},
	} {
		if err := checkText(field.label, field.value, 0, field.limit, false); err != nil {
			return input, err
		}
	}
	if input.MinPriceKopecks != nil && *input.MinPriceKopecks < 0 {
		return input, userError("Минимальная цена не может быть отрицательной.")
	}
	if input.MaxPriceKopecks != nil && *input.MaxPriceKopecks < 0 {
		return input, userError("Максимальная цена не может быть отрицательной.")
	}
	if input.MinPriceKopecks != nil && input.MaxPriceKopecks != nil && *input.MinPriceKopecks > *input.MaxPriceKopecks {
		return input, userError("Минимальная цена больше максимальной.")
	}
	if input.SortPrice && action != ProductOffers {
		return input, userError("Для сравнения цен выберите конкретный товар по ID.")
	}
	return input, nil
}

func pattern(query string) string {
	return "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(query) + "%"
}
