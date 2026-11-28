package telegram

import (
	"strings"
	"testing"

	"supplyflow/internal/company"
)

func TestDecodePrivateIdentity(t *testing.T) {
	t.Parallel()
	update := Update{ID: 1, Message: &Message{
		From: &User{ID: 5000000000001}, Chat: Chat{ID: 5000000000001, Type: "private"}, Text: "/start",
	}}
	request, chat, ok := decode(update)
	if !ok || chat != request.ExternalID || request.Action != company.Start || request.ExternalID != 5000000000001 {
		t.Fatal("private Telegram identity/command incorrectly decoded")
	}
	update.Message.Chat.Type = "group"
	if _, _, ok := decode(update); ok {
		t.Fatal("group registration must be ignored")
	}
	update.Message.Chat.Type = "private"
	update.Message.Chat.ID = 2
	if _, _, ok := decode(update); ok {
		t.Fatal("mismatched private sender/chat must be ignored")
	}
}

func TestConfirmationKeyboardRoundTrip(t *testing.T) {
	t.Parallel()
	view := company.View{Kind: "registration", Registration: company.Registration{
		Token: "abcdefghijklmnopqrstuvwxyz", Version: 6, Step: "confirm", IsBuyer: true, IsSupplier: true,
		Name: "Кофейня", City: "Москва", Address: "Лесная 1", Contact: "hello@example.test",
	}}
	response := render(42, view)
	for _, expected := range []string{"Кофейня", "Москва", "Лесная 1", "hello@example.test", "поставщик"} {
		if !strings.Contains(response.Text, expected) {
			t.Fatalf("confirmation summary missing %q", expected)
		}
	}
	for _, row := range response.Markup.Rows {
		for _, button := range row {
			if len(button.Data) > 64 {
				t.Fatal("callback exceeds Telegram limit")
			}
		}
	}
	request := callbackRequest(response.Markup.Rows[0][0].Data)
	if request.Action != company.Confirm || request.Token != view.Registration.Token || request.Version != 6 {
		t.Fatal("confirmation button did not preserve its identity and version")
	}
	if request := callbackRequest("r:wrong:bad:confirm"); request.Action == company.Confirm {
		t.Fatal("malformed callback was accepted")
	}
}
