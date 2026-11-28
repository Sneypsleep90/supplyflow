package company

import (
	"strings"
	"testing"
)

func TestRegistrationFields(t *testing.T) {
	t.Parallel()
	session := Registration{Step: "name", Version: 2, IsBuyer: true}
	for _, text := range []string{"  Кофейня  ", "Москва", "ул. Лесная, 1", "+7 900 123-45-67"} {
		next, err := advance(session, text)
		if err != nil {
			t.Fatal(err)
		}
		if next.Version != session.Version+1 {
			t.Fatal("each accepted field must invalidate old buttons")
		}
		session = next
	}
	if session.Step != "confirm" || session.Name != "Кофейня" || session.Contact != "+7 900 123-45-67" {
		t.Fatal("incomplete registration summary")
	}
	if _, err := advance(session, "да"); err == nil {
		t.Fatal("free text must not confirm registration")
	}
}

func TestRegistrationRejectsInvalidFields(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, step, text string
	}{
		{name: "blank", step: "name", text: "  "},
		{name: "long Unicode name", step: "name", text: strings.Repeat("я", 201)},
		{name: "long city", step: "city", text: strings.Repeat("x", 121)},
		{name: "long address", step: "address", text: strings.Repeat("x", 501)},
		{name: "long contact", step: "contact", text: strings.Repeat("x", 501)},
		{name: "NUL", step: "name", text: "bad\x00name"},
		{name: "activity requires a button", step: "activity", text: "buyer"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := advance(Registration{Step: tt.step}, tt.text); err == nil {
				t.Fatal("invalid field accepted")
			}
		})
	}
}
