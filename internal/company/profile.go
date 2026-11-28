package company

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"supplyflow/internal/postgres/db"
)

func (s service) profile(ctx context.Context, externalID int64, showProfile bool) (View, error) {
	_, err := s.q.GetUserByTelegramID(ctx, externalID)
	if errors.Is(err, pgx.ErrNoRows) {
		return View{Kind: "welcome"}, nil
	}
	if err != nil {
		return View{}, err
	}
	view := View{Kind: "menu"}
	if showProfile {
		view.Kind = "profile"
	}
	row, err := s.q.GetActiveCompany(ctx, externalID)
	if errors.Is(err, pgx.ErrNoRows) {
		view.Notice = "Нет активной компании. Выберите её в разделе «Мои компании» или зарегистрируйте новую."
		return view, nil
	}
	if err != nil {
		return View{}, err
	}
	view.Company = Company{
		ID: row.ID, Name: row.Name, City: row.City, Address: row.Address,
		Contact: row.ContactDetails, Role: row.Role, IsBuyer: row.IsBuyer, IsSupplier: row.IsSupplier,
	}
	return view, nil
}

func (s service) companies(ctx context.Context, request Request) (View, error) {
	if request.Page < 0 || request.Page > 10000 {
		return stale(), nil
	}
	rows, err := s.q.ListMemberCompanies(ctx, db.ListMemberCompaniesParams{
		TelegramUserID: request.ExternalID, Limit: 11, Offset: request.Page * 10,
	})
	if err != nil {
		return View{}, err
	}
	view := View{Kind: "companies", Companies: []Company{}, Page: request.Page, HasNext: len(rows) > 10}
	if len(rows) > 10 {
		rows = rows[:10]
	}
	for _, row := range rows {
		view.Companies = append(view.Companies, Company{ID: row.ID, Name: row.Name, Role: row.Role})
	}
	return view, nil
}

func (s service) switchCompany(ctx context.Context, request Request) (View, error) {
	_, err := s.q.SetActiveCompany(ctx, db.SetActiveCompanyParams{
		CompanyID: request.CompanyID, TelegramUserID: request.ExternalID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		view, err := s.profile(ctx, request.ExternalID, false)
		view.Notice = "Компания недоступна."
		return view, err
	}
	if err != nil {
		return View{}, err
	}
	view, err := s.profile(ctx, request.ExternalID, false)
	view.Notice = "Активная компания изменена."
	return view, err
}

// CanAccessCompanies rechecks membership before delayed delivery of company data.
func CanAccessCompanies(ctx context.Context, database db.DBTX, actor int64, ids []int64) (bool, error) {
	return db.New(database).CanAccessCompanies(ctx, db.CanAccessCompaniesParams{
		TelegramUserID: actor, CompanyIds: ids,
	})
}
