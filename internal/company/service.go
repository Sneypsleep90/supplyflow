package company

import (
	"context"
	"crypto/rand"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"supplyflow/internal/postgres/db"
)

type Action string

const (
	Start     Action = "start"
	Help      Action = "help"
	Menu      Action = "menu"
	Profile   Action = "profile"
	Cancel    Action = "cancel"
	Register  Action = "register"
	Text      Action = "text"
	Activity  Action = "activity"
	Confirm   Action = "confirm"
	Companies Action = "companies"
	Switch    Action = "switch"
)

type Request struct {
	ExternalID            int64
	Action                Action
	Text, Activity, Token string
	Version, CompanyID    int64
	Page                  int32
}

type Company struct {
	ID                                 int64
	Name, City, Address, Contact, Role string
	IsBuyer, IsSupplier                bool
}

type View struct {
	Kind, Notice string
	Registration Registration
	Company      Company
	Companies    []Company
	Page         int32
	HasNext      bool
}

type service struct{ q *db.Queries }

// Execute requires a transaction so callers can commit business changes together
// with their own delivery/idempotency bookkeeping, without network calls inside.
func Execute(ctx context.Context, tx pgx.Tx, request Request) (View, error) {
	if request.ExternalID <= 0 {
		return View{}, errors.New("invalid actor")
	}
	s := service{q: db.New(tx)}
	// The user row does not exist until confirmation. Serialize by external ID.
	if err := s.q.LockRegistrationActor(ctx, request.ExternalID); err != nil {
		return View{}, err
	}
	switch request.Action {
	case Start, Register:
		return s.start(ctx, request.ExternalID, request.Action == Register)
	case Help:
		return View{Kind: "help"}, nil
	case Menu, Profile:
		return s.profile(ctx, request.ExternalID, request.Action == Profile)
	case Companies:
		return s.companies(ctx, request)
	case Switch:
		return s.switchCompany(ctx, request)
	case Cancel:
		if request.Token != "" {
			if _, valid, err := s.confirmableSession(ctx, request); err != nil || !valid {
				return stale(), err
			}
		}
		if err := s.q.CancelRegistration(ctx, request.ExternalID); err != nil {
			return View{}, err
		}
		view, err := s.profile(ctx, request.ExternalID, false)
		view.Notice = "Регистрация отменена."
		return view, err
	case Text, Activity, Confirm:
		return s.registration(ctx, request)
	default:
		return View{Kind: "help", Notice: "Неизвестная команда или кнопка."}, nil
	}
}

func (s service) start(ctx context.Context, externalID int64, newCompany bool) (View, error) {
	session, err := s.q.GetRegistrationSession(ctx, externalID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return View{}, err
	}
	if err == nil && active(session) {
		return registrationView(session), nil
	}
	_, userErr := s.q.GetUserByTelegramID(ctx, externalID)
	if userErr != nil && !errors.Is(userErr, pgx.ErrNoRows) {
		return View{}, userErr
	}
	if newCompany || errors.Is(userErr, pgx.ErrNoRows) {
		session, err = s.q.BeginRegistration(ctx, db.BeginRegistrationParams{
			TelegramUserID: externalID, Token: rand.Text(),
		})
		return registrationView(session), err
	}
	return s.profile(ctx, externalID, false)
}

func (s service) confirmableSession(ctx context.Context, request Request) (db.RegistrationSession, bool, error) {
	session, err := s.q.GetRegistrationSession(ctx, request.ExternalID)
	if errors.Is(err, pgx.ErrNoRows) {
		return session, false, nil
	}
	if err != nil {
		return session, false, err
	}
	valid := active(session) && session.Token == request.Token && session.Version == request.Version
	return session, valid, nil
}

func (s service) registration(ctx context.Context, request Request) (View, error) {
	session, err := s.q.GetRegistrationSession(ctx, request.ExternalID)
	if errors.Is(err, pgx.ErrNoRows) {
		return View{Kind: "welcome", Notice: "Начните регистрацию командой /start."}, nil
	}
	if err != nil {
		return View{}, err
	}
	if request.Action == Confirm && session.Token == request.Token && session.Step == "completed" {
		view, err := s.profile(ctx, request.ExternalID, false)
		view.Notice = "Регистрация уже подтверждена."
		return view, err
	}
	if !active(session) {
		return stale(), nil
	}
	if request.Action != Text && (session.Token != request.Token || session.Version != request.Version) {
		return stale(), nil
	}
	if request.Action == Confirm {
		if session.Step != "confirm" {
			return stale(), nil
		}
		return s.confirm(ctx, session)
	}
	next := toRegistration(session)
	if request.Action == Activity {
		if session.Step != "activity" {
			return stale(), nil
		}
		switch request.Activity {
		case "buyer":
			next.IsBuyer = true
		case "supplier":
			next.IsSupplier = true
		case "both":
			next.IsBuyer, next.IsSupplier = true, true
		default:
			return stale(), nil
		}
		next.Step = "name"
	} else {
		next, err = advance(next, request.Text)
		if err != nil {
			view := registrationView(session)
			view.Notice = err.Error()
			return view, nil
		}
	}
	saved, err := s.q.SaveRegistration(ctx, db.SaveRegistrationParams{
		Step: next.Step, IsBuyer: next.IsBuyer, IsSupplier: next.IsSupplier,
		CompanyName: next.Name, City: next.City, Address: next.Address, ContactDetails: next.Contact,
		TelegramUserID: request.ExternalID, Token: session.Token, ExpectedVersion: session.Version,
	})
	return registrationView(saved), err
}

func (s service) confirm(ctx context.Context, session db.RegistrationSession) (View, error) {
	user, err := s.q.UpsertUser(ctx, session.TelegramUserID)
	if err != nil {
		return View{}, err
	}
	company, err := s.q.CreateCompany(ctx, db.CreateCompanyParams{
		Name: session.CompanyName, City: session.City, Address: session.Address,
		ContactDetails: session.ContactDetails, IsBuyer: session.IsBuyer, IsSupplier: session.IsSupplier,
	})
	if err != nil {
		return View{}, err
	}
	membership := db.CreateOwnerMembershipParams{UserID: user.ID, CompanyID: company.ID}
	if err := s.q.CreateOwnerMembership(ctx, membership); err != nil {
		return View{}, err
	}
	if _, err := s.q.SetActiveCompany(ctx, db.SetActiveCompanyParams{
		CompanyID: company.ID, TelegramUserID: session.TelegramUserID,
	}); err != nil {
		return View{}, err
	}
	count, err := s.q.CompleteRegistration(ctx, db.CompleteRegistrationParams{
		CompanyID: pgtype.Int8{Int64: company.ID, Valid: true}, TelegramUserID: session.TelegramUserID,
		Token: session.Token, ExpectedVersion: session.Version,
	})
	if err != nil {
		return View{}, err
	}
	if count != 1 {
		return View{}, errors.New("registration confirmation expired")
	}
	view, err := s.profile(ctx, session.TelegramUserID, false)
	view.Notice = "Регистрация подтверждена. Компания создана."
	return view, err
}

func active(session db.RegistrationSession) bool {
	finished := session.Step == "completed" || session.Step == "cancelled"
	return !finished && session.ExpiresAt.Time.After(time.Now())
}

func registrationView(session db.RegistrationSession) View {
	return View{Kind: "registration", Registration: toRegistration(session)}
}

func toRegistration(session db.RegistrationSession) Registration {
	return Registration{
		Token: session.Token, Version: session.Version, Step: session.Step,
		IsBuyer: session.IsBuyer, IsSupplier: session.IsSupplier,
		Name: session.CompanyName, City: session.City, Address: session.Address,
		Contact: session.ContactDetails, ExpiresAt: session.ExpiresAt.Time,
	}
}

func stale() View {
	return View{Kind: "stale", Notice: "Кнопка или анкета устарела. Отправьте /start, чтобы продолжить."}
}
