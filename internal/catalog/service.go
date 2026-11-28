package catalog

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"supplyflow/internal/postgres/db"
)

type service struct {
	q     *db.Queries
	actor db.GetCatalogActorRow
}

func IsRead(action Action) bool {
	switch action {
	case Home, OwnProducts, OwnOffers, OwnSettings, SearchProducts, SearchSuppliers, ProductOffers, SupplierCard:
		return true
	default:
		return false
	}
}

// Execute participates in the caller's update transaction. A savepoint lets
// expected validation/constraint failures roll back without poisoning delivery bookkeeping.
func Execute(ctx context.Context, tx pgx.Tx, request Request) (View, error) {
	if request.ExternalID <= 0 {
		return View{Kind: "notice", Notice: "Пользователь не определён."}, nil
	}
	if err := db.New(tx).LockRegistrationActor(ctx, request.ExternalID); err != nil {
		return View{}, err
	}
	nested, err := tx.Begin(ctx)
	if err != nil {
		return View{}, err
	}
	defer nested.Rollback(ctx)
	s := service{q: db.New(nested)}
	s.actor, err = s.q.GetCatalogActor(ctx, request.ExternalID)
	if errors.Is(err, pgx.ErrNoRows) {
		return View{Kind: "notice", Notice: "Сначала зарегистрируйтесь и выберите активную компанию: /start."}, nil
	}
	if err != nil {
		return View{}, err
	}
	view, err := s.execute(ctx, request)
	if err != nil {
		var expected userError
		if errors.As(err, &expected) {
			return s.notice(expected.Error()), nil
		}
		var constraint *pgconn.PgError
		if errors.As(err, &constraint) {
			switch constraint.Code {
			case "23505":
				return s.notice("Артикул уже используется этой компанией. Подготовьте изменение заново."), nil
			case "23503", "23514", "22003":
				return s.notice("Данные изменились или нарушают ограничения каталога. Подготовьте действие заново."), nil
			}
		}
		return View{}, err
	}
	if err := nested.Commit(ctx); err != nil {
		return View{}, err
	}
	return view, nil
}

func (s service) execute(ctx context.Context, request Request) (View, error) {
	if request.ExpectedCompanyID != 0 && request.ExpectedCompanyID != s.actor.CompanyID {
		return View{}, userError("Активная компания изменилась. Откройте каталог заново.")
	}
	if request.Page < 0 || request.Page > 10000 {
		return View{}, userError("Недопустимая страница каталога.")
	}
	if request.Action == Home {
		view := s.base("home")
		return view, nil
	}
	if request.Action == Cancel {
		if request.Token == "" {
			return View{}, userError("Подтверждение не указано.")
		}
		draft, err := s.q.GetCatalogConfirmation(ctx, db.GetCatalogConfirmationParams{Token: request.Token, UserID: s.actor.UserID})
		if errors.Is(err, pgx.ErrNoRows) {
			return View{}, userError("Подтверждение недоступно.")
		}
		if err != nil {
			return View{}, err
		}
		if draft.CompanyID != s.actor.CompanyID {
			return View{}, userError("Активная компания изменилась.")
		}
		if draft.Status != "pending" {
			return s.notice("Действие уже завершено; отмена не применялась."), nil
		}
		err = s.q.CancelOneCatalogConfirmation(ctx, db.CancelOneCatalogConfirmationParams{Token: request.Token, UserID: s.actor.UserID})
		return s.notice("Ожидающее действие отменено."), err
	}
	if IsRead(request.Action) {
		return s.read(ctx, request)
	}
	if !s.actor.IsSupplier || s.actor.Role != "owner" {
		return View{}, userError("Изменять каталог может только владелец компании-поставщика.")
	}
	if request.Action == Confirm {
		return s.confirm(ctx, request.Token)
	}
	return s.prepare(ctx, request)
}

// Refresh never executes mutations from persisted transport metadata.
func Refresh(ctx context.Context, tx pgx.Tx, request Request) (View, error) {
	if !IsRead(request.Action) {
		return View{Kind: "notice", Notice: "Откройте каталог заново."}, nil
	}
	return Execute(ctx, tx, request)
}

func DeliveryAllowed(ctx context.Context, tx pgx.Tx, actor, companyID int64, ownerOnly bool) (bool, error) {
	q := db.New(tx)
	if err := q.LockRegistrationActor(ctx, actor); err != nil {
		return false, err
	}
	current, err := q.GetCatalogActor(ctx, actor)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if current.CompanyID != companyID {
		return false, nil
	}
	return !ownerOnly || (current.IsSupplier && current.Role == "owner"), nil
}

func CancelPending(ctx context.Context, tx pgx.Tx, externalID int64) error {
	q := db.New(tx)
	if err := q.LockRegistrationActor(ctx, externalID); err != nil {
		return err
	}
	user, err := q.GetUserByTelegramID(ctx, externalID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return q.CancelCatalogConfirmations(ctx, user.ID)
}

func (s service) base(kind string) View {
	return View{Kind: kind, CompanyID: s.actor.CompanyID, IsBuyer: s.actor.IsBuyer,
		IsSupplier: s.actor.IsSupplier, CanWrite: s.actor.IsSupplier && s.actor.Role == "owner"}
}

func (s service) notice(text string) View { view := s.base("notice"); view.Notice = text; return view }
