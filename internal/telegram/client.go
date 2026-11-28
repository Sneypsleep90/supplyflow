package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"supplyflow/internal/catalog"
)

type Update struct {
	ID       int64     `json:"update_id"`
	Message  *Message  `json:"message"`
	Callback *Callback `json:"callback_query"`
}

type User struct {
	ID    int64 `json:"id"`
	IsBot bool  `json:"is_bot"`
}

type Chat struct {
	ID   int64  `json:"id"`
	Type string `json:"type"`
}

type Message struct {
	From *User  `json:"from"`
	Chat Chat   `json:"chat"`
	Text string `json:"text"`
}

type Callback struct {
	ID      string   `json:"id"`
	From    User     `json:"from"`
	Message *Message `json:"message"`
	Data    string   `json:"data"`
}

type button struct {
	Text string `json:"text"`
	Data string `json:"callback_data"`
}

type keyboard struct {
	Rows [][]button `json:"inline_keyboard"`
}

type response struct {
	ChatID           int64            `json:"chat_id"`
	Text             string           `json:"text"`
	Markup           *keyboard        `json:"reply_markup,omitempty"`
	AccessCompanyIDs []int64          `json:"access_company_ids,omitempty"`
	CatalogRequest   *catalog.Request `json:"catalog_request,omitempty"`
	CatalogCompanyID int64            `json:"catalog_company_id,omitempty"`
	CatalogOwnerOnly bool             `json:"catalog_owner_only,omitempty"`
}

type client struct {
	endpoint string
	http     *http.Client
}

type apiError struct{ code, retryAfter int }

func (e *apiError) Error() string { return fmt.Sprintf("Telegram API failed (code %d)", e.code) }

func (c client) call(ctx context.Context, method string, input any) (json.RawMessage, error) {
	body, err := json.Marshal(input)
	if err != nil {
		return nil, &apiError{}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint+method, bytes.NewReader(body))
	if err != nil {
		return nil, &apiError{}
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// net/http errors include the token-bearing URL; never wrap them.
		return nil, &apiError{}
	}
	defer res.Body.Close()
	var envelope struct {
		OK         bool            `json:"ok"`
		Result     json.RawMessage `json:"result"`
		Code       int             `json:"error_code"`
		Parameters struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&envelope); err != nil {
		return nil, &apiError{code: res.StatusCode}
	}
	if !envelope.OK || res.StatusCode != http.StatusOK {
		code := envelope.Code
		if code == 0 {
			code = res.StatusCode
		}
		return nil, &apiError{code: code, retryAfter: envelope.Parameters.RetryAfter}
	}
	return envelope.Result, nil
}

func (c client) updates(ctx context.Context, offset int64) ([]Update, error) {
	result, err := c.call(ctx, "getUpdates", struct {
		Offset  int64    `json:"offset"`
		Timeout int      `json:"timeout"`
		Limit   int      `json:"limit"`
		Allowed []string `json:"allowed_updates"`
	}{Offset: offset, Timeout: 30, Limit: 100, Allowed: []string{"message", "callback_query"}})
	if err != nil {
		return nil, err
	}
	updates := []Update{}
	if err := json.Unmarshal(result, &updates); err != nil {
		return nil, &apiError{}
	}
	return updates, nil
}

func (c client) send(ctx context.Context, message response) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// Internal authorization metadata is stored in PostgreSQL, not sent to Telegram.
	_, err := c.call(ctx, "sendMessage", struct {
		ChatID int64     `json:"chat_id"`
		Text   string    `json:"text"`
		Markup *keyboard `json:"reply_markup,omitempty"`
	}{ChatID: message.ChatID, Text: message.Text, Markup: message.Markup})
	return err
}

func (c client) answer(ctx context.Context, id string) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// Expired/already answered callback queries must not block business processing.
	_, _ = c.call(ctx, "answerCallbackQuery", map[string]string{"callback_query_id": id})
}
