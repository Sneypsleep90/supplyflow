package company

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type Registration struct {
	Token               string
	Version             int64
	Step                string
	IsBuyer, IsSupplier bool
	Name, City          string
	Address, Contact    string
	ExpiresAt           time.Time
}

func advance(session Registration, text string) (Registration, error) {
	text = strings.TrimSpace(text)
	limit := 0
	switch session.Step {
	case "name":
		limit = 200
	case "city":
		limit = 120
	case "address", "contact":
		limit = 500
	default:
		return session, errors.New("Используйте кнопки под сообщением.")
	}
	invalidControl := strings.ContainsFunc(text, func(r rune) bool { return unicode.IsControl(r) && r != '\n' })
	if !utf8.ValidString(text) || invalidControl {
		return session, errors.New("Текст содержит недопустимые символы.")
	}
	length := utf8.RuneCountInString(text)
	if length == 0 || length > limit {
		return session, fmt.Errorf("Введите текст длиной от 1 до %d символов.", limit)
	}
	switch session.Step {
	case "name":
		session.Name, session.Step = text, "city"
	case "city":
		session.City, session.Step = text, "address"
	case "address":
		session.Address, session.Step = text, "contact"
	case "contact":
		session.Contact, session.Step = text, "confirm"
	}
	session.Version++
	return session, nil
}
