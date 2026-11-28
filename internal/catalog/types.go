package catalog

import "time"

type Action string

const (
	Home            Action = "home"
	CreateProduct   Action = "create_product"
	CreateOffer     Action = "create_offer"
	EditOffer       Action = "edit_offer"
	SetPrice        Action = "set_price"
	SetStock        Action = "set_stock"
	DeactivateOffer Action = "deactivate_offer"
	SetSettings     Action = "set_settings"
	OwnProducts     Action = "own_products"
	OwnOffers       Action = "own_offers"
	OwnSettings     Action = "own_settings"
	SearchProducts  Action = "search_products"
	SearchSuppliers Action = "search_suppliers"
	ProductOffers   Action = "product_offers"
	SupplierCard    Action = "supplier_card"
	Confirm         Action = "confirm"
	Cancel          Action = "cancel"
)

type ProductInput struct {
	Name, Description, Category, Brand, Unit string
}

type OfferInput struct {
	ProductID                int64
	SKU                      string
	PriceKopecks             int64
	Stock, Minimum, Multiple Quantity
	PackageSize              *Quantity
	Active                   bool
}

type SettingsInput struct {
	MinimumOrderKopecks, DeliveryCostKopecks int64
	FreeDeliveryThresholdKopecks             *int64
	DeliveryCities                           []string
	Pickup                                   bool
	DeliveryEstimate                         string
}

type Filter struct {
	Query, City, Category            string
	MinPriceKopecks, MaxPriceKopecks *int64
	InStockOnly                      bool
	SortPrice                        bool
}

type Request struct {
	ExternalID        int64
	Action            Action
	ID                int64
	Token             string
	Page              int32
	ExpectedCompanyID int64
	Product           ProductInput
	Offer             OfferInput
	Settings          SettingsInput
	Filter            Filter
}

type Product struct {
	ID int64
	ProductInput
}

type Offer struct {
	ID, SupplierID             int64
	SupplierName, SupplierCity string
	Product                    Product
	OfferInput
	Available bool
	UpdatedAt time.Time
	Version   int64
}

type Supplier struct {
	ID                           int64
	Name, City, Address, Contact string
	Settings                     SettingsInput
	SettingsConfigured           bool
}

type Confirmation struct {
	Token, Summary string
}

type View struct {
	Kind, Notice                  string
	CompanyID                     int64
	IsBuyer, IsSupplier, CanWrite bool
	Products                      []Product
	Offers                        []Offer
	Suppliers                     []Supplier
	Supplier                      Supplier
	Confirmation                  Confirmation
	Page                          int32
	HasNext                       bool
}
