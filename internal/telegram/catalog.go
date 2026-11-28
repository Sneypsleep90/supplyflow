package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/jackc/pgx/v5"

	"supplyflow/internal/catalog"
	"supplyflow/internal/postgres/db"
)

// catalogInputError is safe to display. Other errors must abort processing so a
// transient database failure does not acknowledge an unprocessed update.
type catalogInputError string

func (e catalogInputError) Error() string { return string(e) }

// catalogRequest only decodes transport values. The catalog module authorizes
// every operation and validates quantities against the product's base unit.
func catalogRequest(
	ctx context.Context,
	q *db.Queries,
	update Update,
	actorID int64,
) (catalog.Request, bool, error) {
	request := catalog.Request{ExternalID: actorID}
	if update.ID < 0 || actorID <= 0 {
		return catalog.Request{}, false, nil
	}
	var from *User
	var message *Message
	if update.Callback != nil {
		from, message = &update.Callback.From, update.Callback.Message
	} else if update.Message != nil {
		from, message = update.Message.From, update.Message
	}
	if from == nil || message == nil || from.IsBot {
		return catalog.Request{}, false, nil
	}
	privateActor := from.ID == actorID && message.Chat.ID == actorID && message.Chat.Type == "private"
	if !privateActor {
		return catalog.Request{}, false, nil
	}
	if update.Callback != nil {
		return catalogCallback(ctx, q, update.Callback.Data, actorID)
	}
	text := strings.TrimSpace(message.Text)
	words := strings.Fields(text)
	if len(words) == 0 || !strings.HasPrefix(words[0], "/") {
		return catalog.Request{}, false, nil
	}
	command, _, _ := strings.Cut(words[0][1:], "@")
	argument := strings.TrimSpace(text[len(words[0]):])
	switch command {
	case "catalog", "catalog_help":
		request.Action = catalog.Home
		if argument != "" {
			return request, true, catalogSyntax("/catalog")
		}
	case "product_add":
		request.Action = catalog.CreateProduct
		parts, err := catalogFields(argument, 5, 5)
		if err != nil {
			return request, true, catalogSyntax("/product_add название|описание или -|категория|бренд или -|kg/l/pcs")
		}
		request.Product = catalog.ProductInput{
			Name: parts[0], Description: catalogOptional(parts[1]), Category: parts[2],
			Brand: catalogOptional(parts[3]), Unit: parts[4],
		}
	case "offer_add", "offer_edit":
		return catalogOfferCommand(request, command, argument)
	case "price", "stock":
		parts, err := catalogFields(argument, 2, 2)
		if err != nil {
			return request, true, catalogSyntax("/" + command + " ID|значение")
		}
		request.ID, err = catalogPositiveID(parts[0])
		if err != nil {
			return request, true, err
		}
		if command == "price" {
			request.Action = catalog.SetPrice
			request.Offer.PriceKopecks, err = catalog.ParseMoney(parts[1])
		} else {
			request.Action = catalog.SetStock
			request.Offer.Stock, err = catalog.ParseQuantity(parts[1])
		}
		if err != nil {
			return request, true, catalogNumberError()
		}
	case "offer_off", "supplier":
		var err error
		request.ID, err = catalogPositiveID(argument)
		if err != nil {
			return request, true, err
		}
		request.Action = catalog.DeactivateOffer
		if command == "supplier" {
			request.Action = catalog.SupplierCard
		}
	case "supplier_settings":
		if argument == "" {
			request.Action = catalog.OwnSettings
			break
		}
		return catalogSettingsCommand(request, argument)
	case "my_products", "my_catalog":
		request.Action = catalog.OwnProducts
		if command == "my_catalog" {
			request.Action = catalog.OwnOffers
		}
		var err error
		request.Page, err = catalogPage(argument)
		if err != nil {
			return request, true, err
		}
	case "search", "suppliers":
		return catalogSearchCommand(request, command, argument)
	case "offers":
		parts, err := catalogFields(argument, 1, 2)
		if err != nil {
			return request, true, catalogSyntax("/offers ID_товара|страница")
		}
		request.Action, request.Filter.SortPrice = catalog.ProductOffers, true
		request.ID, err = catalogPositiveID(parts[0])
		if err != nil {
			return request, true, err
		}
		if len(parts) == 2 {
			request.Page, err = catalogPage(parts[1])
		}
		if err != nil {
			return request, true, err
		}
	default:
		return catalog.Request{}, false, nil
	}
	return request, true, nil
}

func catalogOfferCommand(request catalog.Request, command, argument string) (catalog.Request, bool, error) {
	count := 7
	request.Action = catalog.CreateOffer
	if command == "offer_edit" {
		count, request.Action = 8, catalog.EditOffer
	}
	parts, err := catalogFields(argument, count, count)
	if err != nil {
		syntax := "/" + command + " ID|SKU|копейки|остаток|минимум|шаг|упаковка или -"
		if command == "offer_edit" {
			syntax += "|yes/no"
		}
		return request, true, catalogSyntax(syntax)
	}
	id, err := catalogPositiveID(parts[0])
	if err != nil {
		return request, true, err
	}
	request.Offer.SKU, request.Offer.Active = parts[1], true
	if command == "offer_add" {
		request.Offer.ProductID = id
	} else {
		request.ID = id
		request.Offer.Active, err = catalogBool(parts[7])
		if err != nil {
			return request, true, err
		}
	}
	request.Offer.PriceKopecks, err = catalog.ParseMoney(parts[2])
	if err != nil {
		return request, true, catalogNumberError()
	}
	for index, target := range []*catalog.Quantity{&request.Offer.Stock, &request.Offer.Minimum, &request.Offer.Multiple} {
		*target, err = catalog.ParseQuantity(parts[index+3])
		if err != nil {
			return request, true, catalogNumberError()
		}
	}
	if value := catalogOptional(parts[6]); value != "" {
		parsed, err := catalog.ParseQuantity(value)
		if err != nil {
			return request, true, catalogNumberError()
		}
		request.Offer.PackageSize = &parsed
	}
	return request, true, nil
}

func catalogSettingsCommand(request catalog.Request, argument string) (catalog.Request, bool, error) {
	request.Action = catalog.SetSettings
	parts, err := catalogFields(argument, 6, 6)
	if err != nil {
		return request, true, catalogSyntax("/supplier_settings минимум_коп|доставка_коп|бесплатно_от_коп или -|города через запятую или -|yes/no|срок")
	}
	request.Settings.MinimumOrderKopecks, err = catalog.ParseMoney(parts[0])
	if err != nil {
		return request, true, catalogNumberError()
	}
	request.Settings.DeliveryCostKopecks, err = catalog.ParseMoney(parts[1])
	if err != nil {
		return request, true, catalogNumberError()
	}
	if text := catalogOptional(parts[2]); text != "" {
		value, err := catalog.ParseMoney(text)
		if err != nil {
			return request, true, catalogNumberError()
		}
		request.Settings.FreeDeliveryThresholdKopecks = &value
	}
	if cities := catalogOptional(parts[3]); cities != "" {
		request.Settings.DeliveryCities = strings.Split(cities, ",")
		for i := range request.Settings.DeliveryCities {
			request.Settings.DeliveryCities[i] = strings.TrimSpace(request.Settings.DeliveryCities[i])
		}
	}
	request.Settings.Pickup, err = catalogBool(parts[4])
	if err != nil {
		return request, true, err
	}
	request.Settings.DeliveryEstimate = catalogOptional(parts[5])
	return request, true, nil
}

func catalogSearchCommand(request catalog.Request, command, argument string) (catalog.Request, bool, error) {
	count := 7
	request.Action = catalog.SearchProducts
	if command == "suppliers" {
		count, request.Action = 3, catalog.SearchSuppliers
	}
	parts, err := catalogFields(argument, 1, count)
	if err != nil {
		return request, true, catalogSyntax("/search запрос|город или -|категория или -|цена_от_коп или -|цена_до_коп или -|yes/no|страница; /suppliers запрос|город или -|страница")
	}
	// Missing trailing filters and '-' both mean an unset filter.
	for len(parts) < count {
		parts = append(parts, "")
	}
	request.Filter.Query, request.Filter.City = catalogOptional(parts[0]), catalogOptional(parts[1])
	if command == "search" {
		request.Filter.Category = catalogOptional(parts[2])
		for i, target := range []**int64{&request.Filter.MinPriceKopecks, &request.Filter.MaxPriceKopecks} {
			if text := catalogOptional(parts[i+3]); text != "" {
				value, err := catalog.ParseMoney(text)
				if err != nil {
					return request, true, catalogNumberError()
				}
				*target = &value
			}
		}
		if text := catalogOptional(parts[5]); text != "" {
			request.Filter.InStockOnly, err = catalogBool(text)
			if err != nil {
				return request, true, err
			}
		}
	}
	request.Page, err = catalogPage(parts[count-1])
	return request, true, err
}

func catalogCallback(ctx context.Context, q *db.Queries, data string, actorID int64) (catalog.Request, bool, error) {
	request := catalog.Request{ExternalID: actorID}
	if !strings.HasPrefix(data, "k:") {
		return catalog.Request{}, false, nil
	}
	if len(data) > 64 {
		return request, true, catalogStaleButton()
	}
	switch data {
	case "k:home":
		request.Action = catalog.Home
	case "k:mine_products":
		request.Action = catalog.OwnProducts
	case "k:mine_offers":
		request.Action = catalog.OwnOffers
	case "k:settings":
		request.Action = catalog.OwnSettings
	case "k:search":
		request.Action = catalog.SearchProducts
	case "k:suppliers":
		request.Action = catalog.SearchSuppliers
	}
	if request.Action != "" {
		return request, true, nil
	}
	parts := strings.Split(data, ":")
	if len(parts) == 3 && (parts[1] == "yes" || parts[1] == "no") {
		if !catalogToken(parts[2]) {
			return request, true, catalogStaleButton()
		}
		request.Action, request.Token = catalog.Confirm, parts[2]
		if parts[1] == "no" {
			request.Action = catalog.Cancel
		}
		return request, true, nil
	}
	if len(parts) != 4 || q == nil {
		return request, true, catalogStaleButton()
	}
	if parts[1] != "page" && parts[1] != "offers" && parts[1] != "supplier" {
		return request, true, catalogStaleButton()
	}
	sourceID, err := catalogDecimal(parts[2], 64)
	if err != nil {
		return request, true, catalogStaleButton()
	}
	value, err := catalogDecimal(parts[3], 64)
	if err != nil || value < 0 {
		return request, true, catalogStaleButton()
	}
	if parts[1] == "page" && value > 2147483647 {
		return request, true, catalogStaleButton()
	}
	if parts[1] != "page" && value == 0 {
		return request, true, catalogStaleButton()
	}
	stored, err := q.GetTelegramUpdate(ctx, sourceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return request, true, catalogStaleButton()
	}
	if err != nil {
		return request, true, err
	}
	request, err = restoreCatalogRequest(stored, actorID)
	if err != nil {
		return catalog.Request{ExternalID: actorID}, true, err
	}
	request, err = catalogNavigate(request, parts[1], value)
	return request, true, err
}

func catalogNavigate(request catalog.Request, kind string, value int64) (catalog.Request, error) {
	switch kind {
	case "page":
		if value < 0 || value > 2147483647 {
			return request, catalogStaleButton()
		}
		switch request.Action {
		case catalog.OwnProducts, catalog.OwnOffers, catalog.SearchProducts, catalog.SearchSuppliers, catalog.ProductOffers:
			request.Page = int32(value)
		default:
			return request, catalogStaleButton()
		}
	case "offers", "supplier":
		if value <= 0 {
			return request, catalogStaleButton()
		}
		request.Action, request.ID, request.Page = catalog.SupplierCard, value, 0
		request.Filter.SortPrice = false
		if kind == "offers" {
			request.Action, request.Filter.SortPrice = catalog.ProductOffers, true
		}
	default:
		return request, catalogStaleButton()
	}
	return request, nil
}

func restoreCatalogRequest(stored db.TelegramUpdate, actorID int64) (catalog.Request, error) {
	if actorID <= 0 || stored.TelegramUserID != actorID || stored.ChatID != actorID {
		return catalog.Request{}, catalogStaleButton()
	}
	var result response
	if err := json.Unmarshal(stored.Response, &result); err != nil {
		return catalog.Request{}, catalogStaleButton()
	}
	if result.ChatID != actorID || result.CatalogRequest == nil || result.CatalogCompanyID <= 0 {
		return catalog.Request{}, catalogStaleButton()
	}
	request := *result.CatalogRequest
	validIdentity := request.ExternalID == actorID && request.ExpectedCompanyID == result.CatalogCompanyID
	if !validIdentity || !catalog.IsRead(request.Action) {
		return catalog.Request{}, catalogStaleButton()
	}
	return request, nil
}

func catalogFields(argument string, minimum, maximum int) ([]string, error) {
	parts := strings.Split(argument, "|")
	if len(parts) < minimum || len(parts) > maximum {
		return nil, errors.New("invalid field count")
	}
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts, nil
}

func catalogOptional(text string) string {
	if text == "-" {
		return ""
	}
	return text
}

func catalogDecimal(text string, bits int) (int64, error) {
	if text == "" {
		return 0, catalogNumberError()
	}
	for _, ch := range text {
		if ch < '0' || ch > '9' {
			return 0, catalogNumberError()
		}
	}
	value, err := strconv.ParseInt(text, 10, bits)
	if err != nil {
		return 0, catalogNumberError()
	}
	return value, nil
}

func catalogPositiveID(text string) (int64, error) {
	value, err := catalogDecimal(text, 64)
	if err != nil || value == 0 {
		return 0, catalogInputError("ID должен быть положительным целым числом.")
	}
	return value, nil
}

func catalogPage(text string) (int32, error) {
	if catalogOptional(text) == "" {
		return 0, nil
	}
	value, err := catalogDecimal(text, 32)
	if err != nil || value == 0 {
		return 0, catalogInputError("Страница должна быть положительным целым числом.")
	}
	return int32(value - 1), nil
}

func catalogBool(text string) (bool, error) {
	switch text {
	case "yes":
		return true, nil
	case "no":
		return false, nil
	default:
		return false, catalogInputError("Для переключателя укажите yes или no.")
	}
}

func catalogToken(text string) bool {
	if len(text) != 26 {
		return false
	}
	for _, ch := range text {
		letter := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z')
		digit := ch >= '0' && ch <= '9'
		if !letter && !digit {
			return false
		}
	}
	return true
}

func catalogSyntax(syntax string) error { return catalogInputError("Формат: " + syntax) }
func catalogNumberError() error {
	return catalogInputError("Проверьте числа: деньги — целые копейки, количество — до 3 знаков после точки; без знака и экспоненты.")
}
func catalogStaleButton() error {
	return catalogInputError("Кнопка каталога недействительна. Откройте /catalog заново.")
}

func renderCatalog(chatID, sourceUpdateID int64, view catalog.View, request catalog.Request) response {
	result := response{ChatID: chatID, Markup: &keyboard{Rows: [][]button{}},
		CatalogCompanyID: view.CompanyID, CatalogOwnerOnly: !catalog.IsRead(request.Action)}
	if view.CompanyID > 0 {
		result.AccessCompanyIDs = []int64{view.CompanyID}
		if catalog.IsRead(request.Action) {
			copyRequest := request
			copyRequest.ExternalID, copyRequest.ExpectedCompanyID = chatID, view.CompanyID
			result.CatalogRequest = &copyRequest
		}
	}
	switch view.Kind {
	case "confirmation":
		if catalogTextSize(view.Confirmation.Summary) > 3600 || !catalogToken(view.Confirmation.Token) {
			result.Text = "Сводка слишком длинная или устарела. Подготовьте изменение заново меньшими частями."
			break
		}
		result.Text = "Подтвердите изменение каталога:\n\n" + view.Confirmation.Summary +
			"\n\nИзменение будет выполнено только после подтверждения. Кнопка действует 10 минут."
		result.Markup.Rows = append(result.Markup.Rows, []button{
			{Text: "Подтвердить", Data: "k:yes:" + view.Confirmation.Token},
			{Text: "Отменить", Data: "k:no:" + view.Confirmation.Token},
		})
	case "products", "own_products":
		result.Text = fmt.Sprintf("Товары · страница %d", int64(view.Page)+1)
		if len(view.Products) == 0 {
			result.Text += "\nТовары не найдены."
		}
		for _, product := range view.Products {
			result.Text += "\n\n" + catalogProductText(product)
			if view.Kind == "products" {
				result.Markup.Rows = append(result.Markup.Rows, []button{{
					Text: catalogClip(fmt.Sprintf("#%d · %s · предложения", product.ID, catalogLine(product.Name)), 64),
					Data: fmt.Sprintf("k:offers:%d:%d", sourceUpdateID, product.ID),
				}})
			}
		}
		catalogPagination(&result, sourceUpdateID, view)
	case "offers", "own_offers":
		result.Text = fmt.Sprintf("Предложения · страница %d\nЦена за базовую единицу, валюта RUB.", int64(view.Page)+1)
		if view.Kind == "offers" {
			result.Text += "\nСортировка по цене одного товара."
		}
		if len(view.Offers) == 0 {
			result.Text += "\nПредложения не найдены."
		}
		for _, offer := range view.Offers {
			result.Text += "\n\n" + catalogOfferText(offer, view.Kind == "own_offers")
			if view.Kind == "offers" {
				result.Markup.Rows = append(result.Markup.Rows, []button{{
					Text: catalogClip(fmt.Sprintf("Поставщик #%d · %s", offer.SupplierID, catalogLine(offer.SupplierName)), 64),
					Data: fmt.Sprintf("k:supplier:%d:%d", sourceUpdateID, offer.SupplierID),
				}})
			}
		}
		catalogPagination(&result, sourceUpdateID, view)
	case "suppliers":
		result.Text = fmt.Sprintf("Поставщики · страница %d", int64(view.Page)+1)
		if len(view.Suppliers) == 0 {
			result.Text += "\nПоставщики не найдены."
		}
		for _, supplier := range view.Suppliers {
			result.Text += fmt.Sprintf("\n\n#%d · %s\nГород: %s", supplier.ID,
				catalogClip(catalogLine(supplier.Name), 90), catalogClip(catalogLine(supplier.City), 60))
			if !supplier.SettingsConfigured {
				result.Text += "\nУсловия поставки не настроены."
			}
			result.Markup.Rows = append(result.Markup.Rows, []button{{
				Text: catalogClip(fmt.Sprintf("#%d · %s", supplier.ID, catalogLine(supplier.Name)), 64),
				Data: fmt.Sprintf("k:supplier:%d:%d", sourceUpdateID, supplier.ID),
			}})
		}
		catalogPagination(&result, sourceUpdateID, view)
	case "supplier":
		result.Text = catalogSupplierText(view.Supplier)
	case "settings":
		result.Text = "Мои условия поставки\n\n" + catalogSupplierText(view.Supplier)
	case "notice":
		result.Text = "Каталог · /catalog — команды и поиск."
	default:
		result.Text = catalogHelp(view)
		if view.IsBuyer {
			result.Markup.Rows = append(result.Markup.Rows, []button{
				{Text: "Товары", Data: "k:search"}, {Text: "Поставщики", Data: "k:suppliers"},
			})
		}
		if view.IsSupplier {
			result.Markup.Rows = append(result.Markup.Rows, []button{
				{Text: "Мои товары", Data: "k:mine_products"}, {Text: "Мой каталог", Data: "k:mine_offers"},
			}, []button{{Text: "Мои условия поставки", Data: "k:settings"}})
		}
	}
	if view.Notice != "" {
		result.Text = catalogClip(view.Notice, 300) + "\n\n" + result.Text
	}
	result.Text = catalogClip(result.Text, 4096)
	result.Markup.Rows = append(result.Markup.Rows, []button{{Text: "Каталог", Data: "k:home"}, {Text: "Меню", Data: "menu"}})
	return result
}

func catalogHelp(view catalog.View) string {
	text := "Каталог SupplyFlow\nРазделитель полей — |. Знак - означает «не задано». Страницы начинаются с 1.\n" +
		"Деньги вводятся целыми копейками RUB за базовую единицу; количество — до 3 знаков после точки.\n" +
		"/catalog_help — эта справка\n/cancel — отменить ожидающее изменение"
	if view.IsBuyer {
		text += "\n\nПоиск покупателя:\n/search запрос|город|категория|цена_от|цена_до|yes/no_в_наличии|страница\n" +
			"Поля после запроса можно опустить; /search — все товары.\n" +
			"/suppliers запрос|город|страница\n/offers ID_товара|страница — цены одного товара\n/supplier ID — условия и контакты\n" +
			"Пример: /search молоко|Москва|-|-|15000|yes"
	}
	if view.IsSupplier {
		text += "\n\nКаталог поставщика:\n/my_products [страница]\n/my_catalog [страница]" +
			"\n/supplier_settings — мои условия поставки (без аргументов)"
		if view.CanWrite {
			text += "\n\nИзменения владельца (с подтверждением):\n" +
				"/product_add название|описание или -|категория|бренд или -|kg/l/pcs\n" +
				"/offer_add ID_товара|SKU|цена_коп|остаток|минимум|шаг|упаковка или -\n" +
				"/offer_edit ID_предложения|SKU|цена_коп|остаток|минимум|шаг|упаковка или -|yes/no_активно\n" +
				"/price ID|копейки\n/stock ID|количество\n/offer_off ID\n" +
				"/supplier_settings минимум_коп|доставка_коп|бесплатно_от_коп или -|города через запятую или -|yes/no_самовывоз|срок\n" +
				"Пример: /offer_add 1|MILK|12000|20|1|1|-\n" +
				"Для pcs допускаются только целые количества. Упаковка не меняет базовую единицу цены."
		}
	}
	return text
}

func catalogProductText(product catalog.Product) string {
	text := fmt.Sprintf("#%d · %s\nКатегория: %s · бренд: %s · единица: %s",
		product.ID, catalogClip(catalogLine(product.Name), 70),
		catalogClip(catalogLine(product.Category), 35), catalogDisplay(product.Brand, 35), product.Unit)
	if product.Description != "" {
		text += "\n" + catalogClip(catalogLine(product.Description), 90)
	}
	return text
}

func catalogOfferText(offer catalog.Offer, own bool) string {
	unit := offer.Product.Unit
	packageText := "—"
	if offer.PackageSize != nil {
		packageText = offer.PackageSize.String()
	}
	availability := "минимальный заказ недоступен"
	if offer.Available {
		availability = "минимальный заказ доступен"
	}
	if own {
		state := "неактивно"
		if offer.Active {
			state = "активно"
		}
		availability = "Остаток: " + offer.Stock.String() + " " + unit + " · " + state
	}
	updated := "время не указано"
	if !offer.UpdatedAt.IsZero() {
		updated = offer.UpdatedAt.UTC().Format("02.01.06 15:04 UTC")
	}
	return fmt.Sprintf("#%d · товар #%d %s\nSKU %s · %s/%s\nМин %s · шаг %s · упак %s %s\n"+
		"Поставщик #%d %s, %s\n%s\nОбновлено: %s",
		offer.ID, offer.Product.ID, catalogClip(catalogLine(offer.Product.Name), 24),
		catalogClip(catalogLine(offer.SKU), 16), catalog.FormatMoney(offer.PriceKopecks), unit,
		offer.Minimum.String(), offer.Multiple.String(), packageText, unit,
		offer.SupplierID, catalogClip(catalogLine(offer.SupplierName), 18), catalogClip(catalogLine(offer.SupplierCity), 16),
		availability, updated)
}

func catalogSupplierText(supplier catalog.Supplier) string {
	text := fmt.Sprintf("Поставщик #%d · %s\nГород: %s\nАдрес: %s\nКонтакт: %s",
		supplier.ID, catalogDisplay(supplier.Name, 200), catalogDisplay(supplier.City, 120),
		catalogDisplay(supplier.Address, 400), catalogDisplay(supplier.Contact, 400))
	if !supplier.SettingsConfigured {
		return text + "\n\nУсловия поставки не настроены. Стоимость и сроки необходимо уточнить у поставщика."
	}
	settings := supplier.Settings
	threshold := "не задан"
	if settings.FreeDeliveryThresholdKopecks != nil {
		threshold = catalog.FormatMoney(*settings.FreeDeliveryThresholdKopecks)
	}
	pickup := "нет"
	if settings.Pickup {
		pickup = "да"
	}
	cities := make([]string, 0, len(settings.DeliveryCities))
	for _, city := range settings.DeliveryCities {
		cities = append(cities, catalogDisplay(city, 120))
	}
	return text + fmt.Sprintf("\n\nМинимальный заказ: %s\nДоставка: %s\nБесплатная доставка от: %s\n"+
		"Города доставки: %s\nСамовывоз: %s\nСрок: %s",
		catalog.FormatMoney(settings.MinimumOrderKopecks), catalog.FormatMoney(settings.DeliveryCostKopecks), threshold,
		catalogDisplay(strings.Join(cities, ", "), 1200), pickup, catalogDisplay(settings.DeliveryEstimate, 200))
}

func catalogPagination(result *response, sourceUpdateID int64, view catalog.View) {
	row := []button{}
	if view.Page > 0 {
		row = append(row, button{Text: "Назад", Data: fmt.Sprintf("k:page:%d:%d", sourceUpdateID, view.Page-1)})
	}
	if view.HasNext && view.Page < 2147483647 {
		row = append(row, button{Text: "Далее", Data: fmt.Sprintf("k:page:%d:%d", sourceUpdateID, view.Page+1)})
	}
	if len(row) > 0 {
		result.Markup.Rows = append(result.Markup.Rows, row)
	}
}

func catalogLine(text string) string { return strings.Join(strings.Fields(text), " ") }
func catalogDisplay(text string, limit int) string {
	if text == "" {
		return "—"
	}
	return catalogClip(catalogLine(text), limit)
}
func catalogTextSize(text string) int { return len(utf16.Encode([]rune(text))) }

// Telegram counts message limits in UTF-16 code units. Keep whole runes and
// reserve one unit for the ellipsis when a field needs shortening.
func catalogClip(text string, limit int) string {
	if catalogTextSize(text) <= limit {
		return text
	}
	var used int
	for index, ch := range text {
		size := 1
		if ch > 0xffff {
			size = 2
		}
		if used+size >= limit {
			return text[:index] + "…"
		}
		used += size
	}
	return text
}
