package catalog

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"supplyflow/internal/postgres/db"
)

type change struct {
	Action   Action
	Intent   Action
	ID       int64
	Product  ProductInput
	Offer    OfferInput
	Settings SettingsInput
}

var errRenew = errors.New("catalog confirmation requires a fresh preview")

func (s service) prepare(ctx context.Context, request Request) (View, error) {
	change := change{Action: request.Action, Intent: request.Action, ID: request.ID}
	var expected int64
	var summary string
	switch request.Action {
	case CreateProduct:
		value, err := normalizeProduct(request.Product)
		if err != nil {
			return View{}, err
		}
		change.Product = value
		summary = fmt.Sprintf("Создать товар\nНазвание: %s\nОписание: %s\nКатегория: %s\nБренд: %s\nБазовая единица: %s",
			value.Name, value.Description, value.Category, value.Brand, value.Unit)
	case CreateOffer:
		product, err := s.usableProduct(ctx, request.Offer.ProductID)
		if err != nil {
			return View{}, err
		}
		change.Offer, err = normalizeOffer(request.Offer, product.BaseUnit)
		if err != nil {
			return View{}, err
		}
		summary = offerSummary("Создать предложение", product, change.Offer)
	case EditOffer, SetPrice, SetStock, DeactivateOffer:
		current, err := s.ownedOffer(ctx, request.ID)
		if err != nil {
			return View{}, err
		}
		candidate, err := offerInput(current)
		if err != nil {
			return View{}, err
		}
		switch request.Action {
		case EditOffer:
			if request.Offer.ProductID != 0 && request.Offer.ProductID != current.ProductID {
				return View{}, userError("Товар предложения не меняется. Создайте новое предложение.")
			}
			candidate = request.Offer
			candidate.ProductID = current.ProductID
		case SetPrice:
			candidate.PriceKopecks = request.Offer.PriceKopecks
		case SetStock:
			candidate.Stock = request.Offer.Stock
		case DeactivateOffer:
			candidate.Active = false
		}
		change.Offer, err = normalizeOffer(candidate, current.QuantityUnit)
		if err != nil {
			return View{}, err
		}
		change.Action, expected = EditOffer, current.Version
		product, err := s.q.GetCatalogProduct(ctx, current.ProductID)
		if err != nil {
			return View{}, err
		}
		summary = offerSummary(fmt.Sprintf("Изменить предложение #%d (версия %d)", current.ID, expected), product, change.Offer)
	case SetSettings:
		value, err := normalizeSettings(request.Settings)
		if err != nil {
			return View{}, err
		}
		change.Settings = value
		current, err := s.q.GetSupplierSettings(ctx, s.actor.CompanyID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return View{}, err
		}
		if err == nil {
			expected = current.Version
		}
		free := "не задан"
		if value.FreeDeliveryThresholdKopecks != nil {
			free = FormatMoney(*value.FreeDeliveryThresholdKopecks)
		}
		summary = fmt.Sprintf("Изменить условия поставщика\nМинимальная сумма: %s\nДоставка: %s\nБесплатно от: %s\nГорода: %s\nСамовывоз: %s\nСрок: %s",
			FormatMoney(value.MinimumOrderKopecks), FormatMoney(value.DeliveryCostKopecks), free,
			strings.Join(value.DeliveryCities, ", "), yesNo(value.Pickup), value.DeliveryEstimate)
	default:
		return View{}, userError("Неизвестная операция каталога.")
	}
	encoded, err := json.Marshal(change)
	if err != nil {
		return View{}, err
	}
	if err := s.q.CancelCatalogConfirmations(ctx, s.actor.UserID); err != nil {
		return View{}, err
	}
	confirmation, err := s.q.CreateCatalogConfirmation(ctx, db.CreateCatalogConfirmationParams{
		Token: rand.Text(), UserID: s.actor.UserID, CompanyID: s.actor.CompanyID, Action: string(change.Action),
		TargetID: optionalID(change.ID), ExpectedVersion: expected, Payload: encoded,
	})
	if err != nil {
		return View{}, err
	}
	view := s.base("confirmation")
	view.Confirmation = Confirmation{Token: confirmation.Token,
		Summary: fmt.Sprintf("Компания #%d: %s\n\n%s\n\nПодтверждение действует 10 минут.", s.actor.CompanyID, s.actor.Name, summary)}
	return view, nil
}

func (s service) confirm(ctx context.Context, token string) (View, error) {
	draft, err := s.q.GetCatalogConfirmation(ctx, db.GetCatalogConfirmationParams{Token: token, UserID: s.actor.UserID})
	if errors.Is(err, pgx.ErrNoRows) {
		return View{}, userError("Подтверждение недоступно.")
	}
	if err != nil {
		return View{}, err
	}
	if draft.CompanyID != s.actor.CompanyID {
		return View{}, userError("Активная компания изменилась. Подготовьте действие заново.")
	}
	if draft.Status == "confirmed" {
		return s.notice("Действие уже подтверждено."), nil
	}
	if draft.Status != "pending" || !draft.ExpiresAt.Time.After(time.Now()) {
		return View{}, userError("Подтверждение отменено или истекло. Подготовьте действие заново.")
	}
	var change change
	if err := json.Unmarshal(draft.Payload, &change); err != nil {
		return View{}, errors.New("invalid catalog confirmation payload")
	}
	if string(change.Action) != draft.Action || change.ID != draft.TargetID.Int64 {
		return View{}, errors.New("catalog confirmation metadata mismatch")
	}
	if change.Action == EditOffer {
		current, err := s.ownedOffer(ctx, change.ID)
		if err != nil {
			return View{}, err
		}
		if current.Version != draft.ExpectedVersion {
			return s.renew(ctx, change)
		}
	}
	if change.Action == SetSettings {
		current, err := s.q.GetSupplierSettings(ctx, s.actor.CompanyID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return View{}, err
		}
		changed := (errors.Is(err, pgx.ErrNoRows) && draft.ExpectedVersion != 0) || (err == nil && current.Version != draft.ExpectedVersion)
		if changed {
			return s.renew(ctx, change)
		}
	}
	resultID, err := s.apply(ctx, change, draft.ExpectedVersion)
	if errors.Is(err, errRenew) {
		return s.renew(ctx, change)
	}
	if err != nil {
		return View{}, err
	}
	count, err := s.q.FinishCatalogConfirmation(ctx, db.FinishCatalogConfirmationParams{
		Token: token, ResultID: optionalID(resultID),
	})
	if err != nil {
		return View{}, err
	}
	if count != 1 {
		return View{}, userError("Подтверждение истекло. Изменения не применены.")
	}
	return s.notice(fmt.Sprintf("Изменения сохранены. ID: %d.", resultID)), nil
}

func (s service) renew(ctx context.Context, change change) (View, error) {
	intent := change.Intent
	if intent == "" {
		intent = change.Action
	}
	view, err := s.prepare(ctx, Request{Action: intent, ID: change.ID, Product: change.Product, Offer: change.Offer, Settings: change.Settings})
	if err != nil {
		return View{}, err
	}
	view.Notice = "Данные изменились. Изменения не применены: проверьте новую сводку и подтвердите повторно."
	return view, nil
}

func (s service) apply(ctx context.Context, change change, expected int64) (int64, error) {
	switch change.Action {
	case CreateProduct:
		p, err := normalizeProduct(change.Product)
		if err != nil {
			return 0, err
		}
		created, err := s.q.CreateCatalogProduct(ctx, db.CreateCatalogProductParams{
			CreatorCompanyID: s.actor.CompanyID, Name: p.Name, Description: p.Description,
			Category: p.Category, Brand: p.Brand, BaseUnit: p.Unit,
		})
		return created.ID, err
	case CreateOffer:
		product, err := s.usableProduct(ctx, change.Offer.ProductID)
		if err != nil {
			return 0, err
		}
		input, err := normalizeOffer(change.Offer, product.BaseUnit)
		if err != nil {
			return 0, err
		}
		created, err := s.q.CreateCatalogOffer(ctx, db.CreateCatalogOfferParams{
			ProductID: product.ID, QuantityUnit: product.BaseUnit, SupplierCompanyID: s.actor.CompanyID,
			SupplierSku: input.SKU, PriceKopecks: input.PriceKopecks, StockQuantity: input.Stock.Numeric(),
			MinimumQuantity: input.Minimum.Numeric(), OrderMultiple: input.Multiple.Numeric(),
			PackageSize: numericPackage(input.PackageSize), IsActive: input.Active,
		})
		return created.ID, err
	case EditOffer:
		current, err := s.ownedOffer(ctx, change.ID)
		if err != nil {
			return 0, err
		}
		if current.Version != expected || current.ProductID != change.Offer.ProductID {
			return 0, errRenew
		}
		input, err := normalizeOffer(change.Offer, current.QuantityUnit)
		if err != nil {
			return 0, err
		}
		updated, err := s.q.UpdateCatalogOffer(ctx, db.UpdateCatalogOfferParams{
			ID: current.ID, CompanyID: s.actor.CompanyID, ExpectedVersion: expected,
			SupplierSku: input.SKU, PriceKopecks: input.PriceKopecks, StockQuantity: input.Stock.Numeric(),
			MinimumQuantity: input.Minimum.Numeric(), OrderMultiple: input.Multiple.Numeric(),
			PackageSize: numericPackage(input.PackageSize), IsActive: input.Active,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, errRenew
		}
		return updated.ID, err
	case SetSettings:
		current, err := s.q.GetSupplierSettings(ctx, s.actor.CompanyID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return 0, err
		}
		if (errors.Is(err, pgx.ErrNoRows) && expected != 0) || (err == nil && current.Version != expected) {
			return 0, errRenew
		}
		input, err := normalizeSettings(change.Settings)
		if err != nil {
			return 0, err
		}
		_, err = s.q.SaveSupplierSettings(ctx, db.SaveSupplierSettingsParams{
			CompanyID: s.actor.CompanyID, ExpectedVersion: expected,
			MinimumOrderKopecks: input.MinimumOrderKopecks, DeliveryCostKopecks: input.DeliveryCostKopecks,
			FreeDeliveryThresholdKopecks: optionalMoney(input.FreeDeliveryThresholdKopecks),
			DeliveryCities:               input.DeliveryCities, Pickup: input.Pickup, DeliveryEstimate: input.DeliveryEstimate,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, errRenew
		}
		return s.actor.CompanyID, err
	default:
		return 0, userError("Неизвестное подтверждение.")
	}
}

func (s service) ownedOffer(ctx context.Context, id int64) (db.SupplierOffer, error) {
	offer, err := s.q.GetOwnedCatalogOffer(ctx, db.GetOwnedCatalogOfferParams{ID: id, SupplierCompanyID: s.actor.CompanyID})
	if errors.Is(err, pgx.ErrNoRows) {
		return offer, userError("Предложение недоступно этой компании.")
	}
	return offer, err
}

func (s service) usableProduct(ctx context.Context, id int64) (db.Product, error) {
	product, err := s.q.GetUsableCatalogProduct(ctx, db.GetUsableCatalogProductParams{ProductID: id, CompanyID: s.actor.CompanyID})
	if errors.Is(err, pgx.ErrNoRows) {
		return product, userError("Товар недоступен. Используйте свой товар либо ID опубликованного товара.")
	}
	return product, err
}

func offerInput(row db.SupplierOffer) (OfferInput, error) {
	stock, err := QuantityFromNumeric(row.StockQuantity)
	if err != nil {
		return OfferInput{}, err
	}
	minimum, err := QuantityFromNumeric(row.MinimumQuantity)
	if err != nil {
		return OfferInput{}, err
	}
	multiple, err := QuantityFromNumeric(row.OrderMultiple)
	if err != nil {
		return OfferInput{}, err
	}
	var pack *Quantity
	if row.PackageSize.Valid {
		value, err := QuantityFromNumeric(row.PackageSize)
		if err != nil {
			return OfferInput{}, err
		}
		pack = &value
	}
	return OfferInput{ProductID: row.ProductID, SKU: row.SupplierSku, PriceKopecks: row.PriceKopecks,
		Stock: stock, Minimum: minimum, Multiple: multiple, PackageSize: pack, Active: row.IsActive}, nil
}

func offerSummary(title string, product db.Product, input OfferInput) string {
	pack := "без упаковки"
	if input.PackageSize != nil {
		pack = input.PackageSize.String() + " " + product.BaseUnit
	}
	summary := fmt.Sprintf("%s\nТовар #%d: %s\nАртикул: %s\nЦена за 1 %s: %s\nОстаток: %s %s\nМинимум: %s\nКратность: %s\nУпаковка: %s\nАктивно: %s",
		title, product.ID, product.Name, input.SKU, product.BaseUnit, FormatMoney(input.PriceKopecks),
		input.Stock.String(), product.BaseUnit, input.Minimum.String(), input.Multiple.String(), pack, yesNo(input.Active))
	if input.Active {
		summary += "\nАктивное предложение и карточка поставщика видны покупателям."
	}
	return summary
}

func yesNo(value bool) string {
	if value {
		return "да"
	}
	return "нет"
}
func optionalID(id int64) pgtype.Int8 { return pgtype.Int8{Int64: id, Valid: id != 0} }
func optionalMoney(value *int64) pgtype.Int8 {
	if value == nil {
		return pgtype.Int8{}
	}
	return pgtype.Int8{Int64: *value, Valid: true}
}
func numericPackage(value *Quantity) pgtype.Numeric {
	if value == nil {
		return pgtype.Numeric{}
	}
	return value.Numeric()
}
