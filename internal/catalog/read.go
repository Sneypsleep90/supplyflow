package catalog

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"supplyflow/internal/postgres/db"
)

func (s service) read(ctx context.Context, request Request) (View, error) {
	if request.Action == OwnProducts || request.Action == OwnOffers || request.Action == OwnSettings {
		if !s.actor.IsSupplier {
			return View{}, userError("Выберите компанию-поставщика.")
		}
		return s.own(ctx, request)
	}
	if !s.actor.IsBuyer {
		return View{}, userError("Для поиска на рынке выберите компанию-покупателя.")
	}
	filter, err := normalizeFilter(request.Filter, request.Action)
	if err != nil {
		return View{}, err
	}
	view := s.base("products")
	view.Page = request.Page
	switch request.Action {
	case SearchProducts:
		rows, err := s.q.SearchCatalogProducts(ctx, db.SearchCatalogProductsParams{
			Query: filter.Query, Pattern: pattern(filter.Query), City: filter.City, Category: filter.Category,
			MinPrice: optionalMoney(filter.MinPriceKopecks), MaxPrice: optionalMoney(filter.MaxPriceKopecks),
			InStock: filter.InStockOnly, PageLimit: 11, PageOffset: request.Page * 10,
		})
		if err != nil {
			return View{}, err
		}
		view.Products = []Product{}
		view.HasNext = len(rows) > 10
		if view.HasNext {
			rows = rows[:10]
		}
		for _, row := range rows {
			view.Products = append(view.Products, productView(row))
		}
	case ProductOffers:
		if request.ID <= 0 {
			return View{}, userError("Укажите ID конкретного товара для сравнения цен.")
		}
		view.Kind, view.Offers = "offers", []Offer{}
		rows, err := s.q.ListPublicCatalogOffers(ctx, db.ListPublicCatalogOffersParams{
			ProductID: request.ID, City: filter.City, Category: filter.Category,
			MinPrice: optionalMoney(filter.MinPriceKopecks), MaxPrice: optionalMoney(filter.MaxPriceKopecks),
			InStock: filter.InStockOnly, PageLimit: 11, PageOffset: request.Page * 10,
		})
		if err != nil {
			return View{}, err
		}
		view.HasNext = len(rows) > 10
		if view.HasNext {
			rows = rows[:10]
		}
		for _, row := range rows {
			// Public SQL deliberately does not return internal stock quantities.
			input, err := offerInput(db.SupplierOffer{
				ProductID: row.ProductID, SupplierSku: row.SupplierSku, PriceKopecks: row.PriceKopecks,
				StockQuantity: Quantity(0).Numeric(), MinimumQuantity: row.MinimumQuantity,
				OrderMultiple: row.OrderMultiple, PackageSize: row.PackageSize, IsActive: true,
			})
			if err != nil {
				return View{}, err
			}
			view.Offers = append(view.Offers, Offer{
				ID: row.ID, SupplierID: row.SupplierCompanyID, SupplierName: row.SupplierName,
				SupplierCity: row.SupplierCity, OfferInput: input, Available: row.Available, UpdatedAt: row.UpdatedAt.Time,
				Product: Product{ID: row.ProductID, ProductInput: ProductInput{
					Name: row.ProductName, Description: row.ProductDescription, Category: row.ProductCategory,
					Brand: row.ProductBrand, Unit: row.BaseUnit,
				}},
			})
		}
	case SearchSuppliers:
		view.Kind, view.Suppliers = "suppliers", []Supplier{}
		rows, err := s.q.SearchCatalogSuppliers(ctx, db.SearchCatalogSuppliersParams{
			Query: filter.Query, Pattern: pattern(filter.Query), City: filter.City, PageLimit: 11, PageOffset: request.Page * 10,
			Category: filter.Category, MinPrice: optionalMoney(filter.MinPriceKopecks), MaxPrice: optionalMoney(filter.MaxPriceKopecks),
			InStock: filter.InStockOnly,
		})
		if err != nil {
			return View{}, err
		}
		view.HasNext = len(rows) > 10
		if view.HasNext {
			rows = rows[:10]
		}
		for _, row := range rows {
			view.Suppliers = append(view.Suppliers, Supplier{ID: row.ID, Name: row.Name, City: row.City, SettingsConfigured: row.SettingsConfigured})
		}
	case SupplierCard:
		row, err := s.q.GetPublicSupplierCard(ctx, request.ID)
		if errors.Is(err, pgx.ErrNoRows) {
			return View{}, userError("Опубликованная карточка поставщика не найдена.")
		}
		if err != nil {
			return View{}, err
		}
		view.Kind = "supplier"
		view.Supplier = Supplier{ID: row.ID, Name: row.Name, City: row.City, Address: row.Address,
			Contact: row.ContactDetails, SettingsConfigured: row.SettingsConfigured,
			Settings: SettingsInput{MinimumOrderKopecks: row.MinimumOrderKopecks, DeliveryCostKopecks: row.DeliveryCostKopecks,
				DeliveryCities: row.DeliveryCities, Pickup: row.Pickup, DeliveryEstimate: row.DeliveryEstimate}}
		if row.FreeDeliveryThresholdKopecks.Valid {
			value := row.FreeDeliveryThresholdKopecks.Int64
			view.Supplier.Settings.FreeDeliveryThresholdKopecks = &value
		}
	default:
		return View{}, userError("Неизвестный запрос каталога.")
	}
	return view, nil
}

func (s service) own(ctx context.Context, request Request) (View, error) {
	if request.Action == OwnSettings {
		return s.settings(ctx, request.ExternalID)
	}
	view := s.base("own_products")
	view.Page = request.Page
	if request.Action == OwnProducts {
		rows, err := s.q.ListOwnCatalogProducts(ctx, db.ListOwnCatalogProductsParams{
			CreatorCompanyID: s.actor.CompanyID, Limit: 11, Offset: request.Page * 10,
		})
		if err != nil {
			return View{}, err
		}
		view.Products, view.HasNext = []Product{}, len(rows) > 10
		if view.HasNext {
			rows = rows[:10]
		}
		for _, row := range rows {
			view.Products = append(view.Products, productView(row))
		}
		return view, nil
	}
	view.Kind, view.Offers = "own_offers", []Offer{}
	rows, err := s.q.ListOwnCatalogOffers(ctx, db.ListOwnCatalogOffersParams{
		SupplierCompanyID: s.actor.CompanyID, Limit: 11, Offset: request.Page * 10,
	})
	if err != nil {
		return View{}, err
	}
	view.HasNext = len(rows) > 10
	if view.HasNext {
		rows = rows[:10]
	}
	for _, row := range rows {
		input, err := offerInput(row.SupplierOffer)
		if err != nil {
			return View{}, err
		}
		view.Offers = append(view.Offers, Offer{
			ID: row.SupplierOffer.ID, SupplierID: s.actor.CompanyID, SupplierName: s.actor.Name,
			SupplierCity: s.actor.City, Product: productView(row.Product), OfferInput: input,
			Available: input.Stock >= input.Minimum, Version: row.SupplierOffer.Version, UpdatedAt: row.SupplierOffer.UpdatedAt.Time,
		})
	}
	return view, nil
}

func (s service) settings(ctx context.Context, externalID int64) (View, error) {
	view := s.base("settings")
	company, err := s.q.GetActiveCompany(ctx, externalID)
	if err != nil {
		return View{}, err
	}
	view.Supplier = Supplier{ID: company.ID, Name: company.Name, City: company.City, Address: company.Address, Contact: company.ContactDetails}
	settings, err := s.q.GetSupplierSettings(ctx, s.actor.CompanyID)
	if errors.Is(err, pgx.ErrNoRows) {
		return view, nil
	}
	if err != nil {
		return View{}, err
	}
	view.Supplier.SettingsConfigured = true
	view.Supplier.Settings = SettingsInput{MinimumOrderKopecks: settings.MinimumOrderKopecks, DeliveryCostKopecks: settings.DeliveryCostKopecks,
		DeliveryCities: settings.DeliveryCities, Pickup: settings.Pickup, DeliveryEstimate: settings.DeliveryEstimate}
	if settings.FreeDeliveryThresholdKopecks.Valid {
		value := settings.FreeDeliveryThresholdKopecks.Int64
		view.Supplier.Settings.FreeDeliveryThresholdKopecks = &value
	}
	return view, nil
}

func productView(row db.Product) Product {
	return Product{ID: row.ID, ProductInput: ProductInput{
		Name: row.Name, Description: row.Description, Category: row.Category, Brand: row.Brand, Unit: row.BaseUnit,
	}}
}
