package telegram

import (
	"fmt"
	"strconv"
	"strings"

	"supplyflow/internal/company"
)

func render(chatID int64, view company.View) response {
	message := response{ChatID: chatID, Markup: &keyboard{Rows: [][]button{}}}
	if view.Company.ID != 0 {
		message.AccessCompanyIDs = append(message.AccessCompanyIDs, view.Company.ID)
	}
	for _, c := range view.Companies {
		message.AccessCompanyIDs = append(message.AccessCompanyIDs, c.ID)
	}
	switch view.Kind {
	case "registration":
		return renderRegistration(chatID, view)
	case "help":
		message.Text = "/start — регистрация или продолжение\n/menu — главное меню\n" +
			"/profile — активная компания\n/help — помощь\n/cancel — отменить незавершённую регистрацию"
	case "profile":
		if view.Company.ID != 0 {
			c := view.Company
			message.Text = fmt.Sprintf(
				"Компания: %s\nДеятельность: %s\nГород: %s\nАдрес: %s\nКонтакты: %s\nВаша роль: %s",
				c.Name,
				activityLabel(c.IsBuyer, c.IsSupplier),
				c.City,
				c.Address,
				c.Contact,
				roleLabel(c.Role),
			)
		}
	case "menu":
		message.Text = "Главное меню"
		if view.Company.ID != 0 {
			message.Text += "\nАктивная компания: " + view.Company.Name
		}
	case "companies":
		message.Text = "Выберите активную компанию:"
		if len(view.Companies) == 0 {
			message.Text = "На этой странице компаний нет."
		}
		for _, c := range view.Companies {
			label := []rune(strings.ReplaceAll(c.Name, "\n", " "))
			if len(label) > 48 {
				label = append(label[:47], '…')
			}
			message.Markup.Rows = append(message.Markup.Rows, []button{{
				Text: string(label), Data: "c:" + strconv.FormatInt(c.ID, 10),
			}})
		}
		if view.Page > 0 {
			message.Markup.Rows = append(message.Markup.Rows, []button{{Text: "Назад", Data: fmt.Sprintf("l:%d", view.Page-1)}})
		}
		if view.HasNext {
			message.Markup.Rows = append(message.Markup.Rows, []button{{Text: "Далее", Data: fmt.Sprintf("l:%d", view.Page+1)}})
		}
	default:
		message.Text = "Добро пожаловать в SupplyFlow AI. Начните регистрацию компании."
	}
	message.Markup.Rows = append(message.Markup.Rows,
		[]button{{Text: "Каталог", Data: "k:home"}},
		[]button{{Text: "Профиль", Data: "profile"}, {Text: "Мои компании", Data: "l:0"}},
		[]button{{Text: "Добавить компанию", Data: "register"}},
		[]button{{Text: "Главное меню", Data: "menu"}, {Text: "Помощь", Data: "help"}},
	)
	if view.Notice != "" {
		message.Text = view.Notice + "\n\n" + message.Text
	}
	return message
}

func renderRegistration(chatID int64, view company.View) response {
	s := view.Registration
	message := response{ChatID: chatID, Markup: &keyboard{Rows: [][]button{}}}
	data := func(action string) string { return fmt.Sprintf("r:%s:%d:%s", s.Token, s.Version, action) }
	switch s.Step {
	case "activity":
		message.Text = "Выберите деятельность компании:"
		message.Markup.Rows = append(message.Markup.Rows,
			[]button{{Text: "Покупатель", Data: data("buyer")}, {Text: "Поставщик", Data: data("supplier")}},
			[]button{{Text: "Покупатель и поставщик", Data: data("both")}},
		)
	case "name":
		message.Text = "Введите название компании (до 200 символов):"
	case "city":
		message.Text = "Введите город (до 120 символов):"
	case "address":
		message.Text = "Введите адрес компании (до 500 символов):"
	case "contact":
		message.Text = "Введите контактные данные: телефон, email или контактное лицо (до 500 символов):"
	case "confirm":
		message.Text = fmt.Sprintf(
			"Подтвердите регистрацию компании:\n\nНазвание: %s\nДеятельность: %s\n"+
				"Город: %s\nАдрес: %s\nКонтакты: %s\nВаша роль: владелец\n\n"+
				"Будут созданы компания и ваше членство. Компания станет активной.",
			s.Name,
			activityLabel(s.IsBuyer, s.IsSupplier),
			s.City,
			s.Address,
			s.Contact,
		)
		message.Markup.Rows = append(message.Markup.Rows, []button{{Text: "Подтвердить регистрацию", Data: data("confirm")}})
	}
	message.Markup.Rows = append(message.Markup.Rows, []button{{Text: "Отменить", Data: data("cancel")}})
	if view.Notice != "" {
		message.Text = view.Notice + "\n\n" + message.Text
	}
	return message
}

func activityLabel(buyer, supplier bool) string {
	if buyer && supplier {
		return "покупатель и поставщик"
	}
	if supplier {
		return "поставщик"
	}
	return "покупатель"
}

func roleLabel(role string) string {
	if role == "owner" {
		return "владелец"
	}
	return "сотрудник"
}
