package telegram

import (
	"strconv"
	"strings"

	"supplyflow/internal/company"
)

func decode(update Update) (company.Request, int64, bool) {
	if update.ID < 0 {
		return company.Request{}, 0, false
	}
	var actor *User
	var message *Message
	request := company.Request{Action: company.Text}
	if update.Callback != nil {
		actor, message = &update.Callback.From, update.Callback.Message
		request = callbackRequest(update.Callback.Data)
	} else if update.Message != nil {
		actor, message = update.Message.From, update.Message
		request.Text = message.Text
		if fields := strings.Fields(message.Text); len(fields) > 0 && strings.HasPrefix(fields[0], "/") {
			command, _, _ := strings.Cut(fields[0][1:], "@")
			switch command {
			case "start", "help", "menu", "profile", "cancel":
				request.Action = company.Action(command)
			default:
				request.Action = company.Help
			}
		}
	}
	if actor == nil || message == nil {
		return company.Request{}, 0, false
	}
	private := message.Chat.Type == "private" && message.Chat.ID == actor.ID
	if actor.ID <= 0 || actor.IsBot || !private {
		return company.Request{}, 0, false
	}
	request.ExternalID = actor.ID
	return request, message.Chat.ID, true
}

func callbackRequest(data string) company.Request {
	request := company.Request{}
	if len(data) > 64 {
		return request
	}
	switch data {
	case "start":
		request.Action = company.Start
	case "menu":
		request.Action = company.Menu
	case "profile":
		request.Action = company.Profile
	case "help":
		request.Action = company.Help
	case "register":
		request.Action = company.Register
	}
	parts := strings.Split(data, ":")
	if len(parts) == 2 {
		number, err := strconv.ParseInt(parts[1], 10, 32)
		if parts[0] == "c" {
			number, err = strconv.ParseInt(parts[1], 10, 64)
		}
		if err != nil || number < 0 {
			return company.Request{}
		}
		switch parts[0] {
		case "c":
			request.Action, request.CompanyID = company.Switch, number
		case "l":
			request.Action, request.Page = company.Companies, int32(number)
		}
	}
	if len(parts) == 4 && parts[0] == "r" {
		version, err := strconv.ParseInt(parts[2], 10, 64)
		if err != nil || version <= 0 || len(parts[1]) != 26 {
			return company.Request{}
		}
		request.Token, request.Version = parts[1], version
		switch parts[3] {
		case "buyer", "supplier", "both":
			request.Action, request.Activity = company.Activity, parts[3]
		case "confirm":
			request.Action = company.Confirm
		case "cancel":
			request.Action = company.Cancel
		}
	}
	return request
}
