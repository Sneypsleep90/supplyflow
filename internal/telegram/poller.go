package telegram

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supplyflow/internal/company"
)

type Bot struct {
	client    client
	processor processor
	logger    *slog.Logger
}

func New(token string, pool *pgxpool.Pool, logger *slog.Logger) *Bot {
	return &Bot{
		client: client{endpoint: "https://api.telegram.org/bot" + token + "/", http: &http.Client{
			Timeout:       40 * time.Second,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
		}},
		processor: processor{pool: pool}, logger: logger,
	}
}

func (b *Bot) Run(ctx context.Context) error {
	b.logger.Info("Telegram long polling started")
	defer b.logger.Info("Telegram long polling stopped")
	var offset int64
	delay := time.Second
	lastUpdate := time.Now()
	for ctx.Err() == nil {
		// Telegram may choose a random update ID after a week of inactivity.
		if time.Since(lastUpdate) > 6*24*time.Hour {
			offset = 0
		}
		pending, err := b.processor.pending(ctx)
		if err == nil {
			for _, stored := range pending {
				var result *response
				result, err = storedResponse(stored)
				if err == nil {
					err = b.deliver(ctx, stored.UpdateID, *result)
				}
				if err != nil {
					break
				}
			}
		}
		if err == nil && len(pending) == 100 {
			continue
		}
		if err == nil {
			var updates []Update
			updates, err = b.client.updates(ctx, offset)
			for _, update := range updates {
				if err = b.handle(ctx, update); err != nil {
					break
				}
				if update.ID >= 0 {
					offset = update.ID + 1
				}
				lastUpdate = time.Now()
			}
		}
		if ctx.Err() != nil {
			return nil
		}
		if err == nil {
			delay = time.Second
			continue
		}
		var apiErr *apiError
		if errors.As(err, &apiErr) {
			isClientError := apiErr.code >= 400 && apiErr.code < 500
			if isClientError && apiErr.code != 429 {
				return apiErr
			}
			if apiErr.retryAfter > 0 {
				delay = time.Duration(min(apiErr.retryAfter, 3600)) * time.Second
			}
		}
		// SQL errors may contain contact fields; log metadata, never raw errors.
		b.logger.Warn("Telegram processing will retry", "next_offset", offset)
		if !wait(ctx, delay) {
			return nil
		}
		delay = min(delay*2, 30*time.Second)
	}
	return nil
}

func (b *Bot) handle(ctx context.Context, update Update) error {
	if update.Callback != nil {
		b.client.answer(ctx, update.Callback.ID)
	}
	result, err := b.processor.prepare(ctx, update)
	if err != nil || result == nil {
		return err
	}
	return b.deliver(ctx, update.ID, *result)
}

func (b *Bot) deliver(ctx context.Context, updateID int64, result response) error {
	if result.CatalogCompanyID != 0 {
		refreshed, err := b.processor.refreshCatalog(ctx, updateID, result)
		if err != nil {
			return err
		}
		result = refreshed
	}
	if len(result.AccessCompanyIDs) > 0 {
		authCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		allowed, err := company.CanAccessCompanies(authCtx, b.processor.pool, result.ChatID, result.AccessCompanyIDs)
		cancel()
		if err != nil {
			return err
		}
		if !allowed {
			result = render(result.ChatID, company.View{Kind: "menu", Notice: "Доступ к компании изменился. Откройте /menu."})
		}
	}
	if err := b.client.send(ctx, result); err != nil {
		var apiErr *apiError
		if !errors.As(err, &apiErr) {
			return err
		}
		// A blocked/deleted chat or rejected message cannot be repaired by retries.
		permanent := apiErr.code == 400 || apiErr.code == 403
		if !permanent {
			return err
		}
		b.logger.Warn("Telegram response rejected", "update_id", updateID, "code", apiErr.code)
	}
	return b.processor.delivered(ctx, updateID)
}

func wait(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
