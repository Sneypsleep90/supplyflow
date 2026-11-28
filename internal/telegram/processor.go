package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supplyflow/internal/catalog"
	"supplyflow/internal/company"
	"supplyflow/internal/postgres/db"
)

type processor struct{ pool *pgxpool.Pool }

func (p processor) prepare(ctx context.Context, update Update) (*response, error) {
	request, chatID, supported := decode(update)
	if !supported {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	q := db.New(tx)
	_, err = q.BeginTelegramUpdate(ctx, db.BeginTelegramUpdateParams{
		UpdateID: update.ID, TelegramUserID: request.ExternalID, ChatID: chatID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		stored, err := q.GetTelegramUpdate(ctx, update.ID)
		if err != nil {
			return nil, err
		}
		if stored.TelegramUserID != request.ExternalID || stored.ChatID != chatID {
			return nil, errors.New("duplicate update identity mismatch")
		}
		if stored.DeliveredAt.Valid {
			return nil, nil
		}
		return storedResponse(stored)
	}
	if err != nil {
		return nil, err
	}
	var result response
	catalogInput, recognized, parseErr := catalogRequest(ctx, q, update, request.ExternalID)
	if parseErr != nil {
		var inputError catalogInputError
		if !recognized || !errors.As(parseErr, &inputError) {
			return nil, parseErr
		}
	}
	if recognized {
		if parseErr != nil {
			result = response{ChatID: chatID, Text: parseErr.Error(), Markup: &keyboard{Rows: [][]button{{{Text: "Каталог и помощь", Data: "k:home"}}}}}
		} else {
			view, err := catalog.Execute(ctx, tx, catalogInput)
			if err != nil {
				return nil, err
			}
			result = renderCatalog(chatID, update.ID, view, catalogInput)
		}
	} else {
		if request.Action == company.Cancel && request.Token == "" {
			if err := catalog.CancelPending(ctx, tx, request.ExternalID); err != nil {
				return nil, err
			}
		}
		view, err := company.Execute(ctx, tx, request)
		if err != nil {
			return nil, err
		}
		result = render(chatID, view)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	saved := db.SaveTelegramResponseParams{UpdateID: update.ID, Response: encoded}
	if err := q.SaveTelegramResponse(ctx, saved); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &result, nil
}

func (p processor) refreshCatalog(ctx context.Context, updateID int64, original response) (response, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return response{}, err
	}
	defer tx.Rollback(ctx)
	allowed, err := catalog.DeliveryAllowed(ctx, tx, original.ChatID, original.CatalogCompanyID, original.CatalogOwnerOnly)
	if err != nil {
		return response{}, err
	}
	result := original
	if !allowed {
		result = render(original.ChatID, company.View{Kind: "menu", Notice: "Компания или права доступа изменились. Откройте каталог заново."})
	} else if original.CatalogRequest != nil {
		request := *original.CatalogRequest
		request.ExternalID, request.ExpectedCompanyID = original.ChatID, original.CatalogCompanyID
		view, err := catalog.Refresh(ctx, tx, request)
		if err != nil {
			return response{}, err
		}
		result = renderCatalog(original.ChatID, updateID, view, request)
	}
	if err := tx.Commit(ctx); err != nil {
		return response{}, err
	}
	return result, nil
}

func (p processor) pending(ctx context.Context) ([]db.TelegramUpdate, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return db.New(p.pool).ListPendingTelegramUpdates(ctx)
}

func storedResponse(stored db.TelegramUpdate) (*response, error) {
	var result response
	if err := json.Unmarshal(stored.Response, &result); err != nil {
		return nil, err
	}
	if result.ChatID != stored.ChatID || result.ChatID != stored.TelegramUserID {
		return nil, errors.New("stored response identity mismatch")
	}
	return &result, nil
}

func (p processor) delivered(ctx context.Context, id int64) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return db.New(p.pool).MarkTelegramDelivered(ctx, id)
}
