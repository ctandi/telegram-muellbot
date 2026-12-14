package screens

// CityAskZIP asks (optionally) for the postcode when a city is requested from /help.
func CityAskZIP(lang string) Screen {
	return Screen{Text: t(lang, "city_ask_zip"), Keyboard: kb(
		row(btn(t(lang, "btn_skip"), CbCitySkip)),
		row(btn(t(lang, "btn_cancel"), CbWizCancel)),
	)}
}

// CityAskCity asks for the name of the city.
func CityAskCity(lang string, invalid bool) Screen {
	text := t(lang, "city_ask_city")
	if invalid {
		text = t(lang, "city_invalid")
	}
	return Screen{Text: text, Keyboard: kb(row(btn(t(lang, "btn_cancel"), CbWizCancel)))}
}

// CityThanks confirms the request. It promises nothing: no date, no notification (PLAN.md §4.8).
func CityThanks(lang, city string, count int) Screen {
	text := t(lang, "city_thanks_one", "city", city)
	if count > 1 {
		text = t(lang, "city_thanks_many", "count", itoa(count), "city", city)
	}
	return Screen{Text: text, Keyboard: kb(
		row(btn(t(lang, "btn_other_zip"), CbWizZip), btn(t(lang, "btn_back"), CbWizCancel)),
	)}
}

// CityLimit is shown when the chat already requested too many cities today.
func CityLimit(lang string) Screen {
	return Screen{Text: t(lang, "city_limit")}
}
