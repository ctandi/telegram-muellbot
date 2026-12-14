package screens

import (
	"strings"

	"github.com/go-telegram/bot/models"

	"github.com/ctandi/telegram-muellbot/internal/waste"
)

func cancelRow(lang string) []models.InlineKeyboardButton {
	return row(btn(t(lang, "btn_cancel"), CbWizCancel))
}

// AskZIP is the first setup step. invalid adds the "that's not a postcode" hint.
func AskZIP(lang string, invalid bool) Screen {
	text := t(lang, "ask_zip")
	if invalid {
		text = t(lang, "zip_invalid")
	}
	return Screen{Text: text, Keyboard: kb(cancelRow(lang))}
}

// ZIPUnknown is shown when no area of the coverage registry has this postcode.
func ZIPUnknown(lang, zip string) Screen {
	return Screen{Text: t(lang, "zip_unknown", "zip", zip), Keyboard: kb(
		row(btn(t(lang, "btn_wish_city"), CbCityStart)),
		row(btn(t(lang, "btn_other_zip"), CbWizZip)),
		cancelRow(lang),
	)}
}

// PickArea lets the user choose when one postcode belongs to several places.
func PickArea(lang, zip string, names []string) Screen {
	rows := choiceRowsPlain(CbWizAreaPfx, names)
	rows = append(rows, cancelRow(lang))
	return Screen{Text: t(lang, "pick_area", "zip", zip), Keyboard: kb(rows...)}
}

func choiceRowsPlain(prefix string, labels []string) [][]models.InlineKeyboardButton {
	rows := make([][]models.InlineKeyboardButton, 0, len(labels)+1)
	for i, l := range labels {
		rows = append(rows, row(btn(l, prefix+itoa(i))))
	}
	return rows
}

// BinChoice is one bin in the "which bins do you have" screens.
type BinChoice struct {
	Type     waste.Type
	On       bool
	Operator string // who empties it, shown when it differs from the data source ("Remondis")
	Unclear  bool   // the household doesn't know which service empties this bin (PLAN.md §3.6)
}

func binToggleRows(lang, prefix string, bins []BinChoice) [][]models.InlineKeyboardButton {
	var rows [][]models.InlineKeyboardButton
	var pair []models.InlineKeyboardButton
	for _, b := range bins {
		mark := "⬜ "
		if b.On {
			mark = "✅ "
		}
		pair = append(pair, btn(mark+b.Type.Emoji()+" "+b.Type.Name(lang), prefix+b.Type.Key()))
		if len(pair) == 2 {
			rows = append(rows, pair)
			pair = nil
		}
	}
	if len(pair) > 0 {
		rows = append(rows, pair)
	}
	return rows
}

func operatorLines(lang string, bins []BinChoice) string {
	var lines []string
	for _, b := range bins {
		if b.Operator != "" {
			lines = append(lines, t(lang, "bins_operator_line", "emoji", b.Type.Emoji(), "name", b.Type.Name(lang), "operator", b.Operator))
		}
		if b.Unclear {
			lines = append(lines, t(lang, "bins_unclear_line", "emoji", b.Type.Emoji(), "name", b.Type.Name(lang)))
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return "\n\n" + strings.Join(lines, "\n")
}

// PickBins is setup step 2: toggles for the bins the area has.
func PickBins(lang string, bins []BinChoice) Screen {
	rows := binToggleRows(lang, CbWizBinPfx, bins)
	rows = append(rows, row(btn(t(lang, "btn_continue"), CbWizBinsDone)), cancelRow(lang))
	return Screen{Text: t(lang, "pick_bins") + operatorLines(lang, bins), Keyboard: kb(rows...)}
}

// AskAddress is setup step 4: street and house number in one message.
func AskAddress(lang, area, zip string) Screen {
	return Screen{Text: t(lang, "ask_address", "area", area, "zip", zip), Keyboard: kb(cancelRow(lang))}
}

// AskNumber asks for the house number when the street was clear but the number missing.
func AskNumber(lang, street string) Screen {
	return Screen{Text: t(lang, "ask_number", "street", street), Keyboard: kb(cancelRow(lang))}
}

// Suggest is the "Meintest du …?" screen (PLAN.md §3.9 step 5).
func Suggest(lang string, labels []string, fromProvider bool) Screen {
	title := t(lang, "suggest_title")
	if fromProvider {
		title = t(lang, "provider_search_title")
	}
	prefix := CbWizSugPfx
	if fromProvider {
		prefix = CbWizPSugPfx
	}
	rows := choiceRowsPlain(prefix, labels)
	last := []models.InlineKeyboardButton{btn(t(lang, "btn_retype"), CbWizRetype)}
	if !fromProvider {
		last = append(last, btn(t(lang, "btn_not_listed"), CbWizNotListed))
	}
	rows = append(rows, last, cancelRow(lang))
	return Screen{Text: title, Keyboard: kb(rows...)}
}

// StreetNotFound is shown when nothing in the street index is close enough.
func StreetNotFound(lang, zip string) Screen {
	return Screen{Text: t(lang, "suggest_none", "zip", zip), Keyboard: kb(
		row(btn(t(lang, "btn_retype"), CbWizRetype)),
		row(btn(t(lang, "btn_other_zip"), CbWizZip), btn(t(lang, "btn_search_anyway"), CbWizSearch)),
		cancelRow(lang),
	)}
}

// ProviderStreetNotFound: not even the waste company's own list has the street.
func ProviderStreetNotFound(lang string) Screen {
	return Screen{Text: t(lang, "provider_search_none"), Keyboard: kb(
		row(btn(t(lang, "btn_retype"), CbWizRetype), btn(t(lang, "btn_other_zip"), CbWizZip)),
		cancelRow(lang),
	)}
}

// Resolving is the short "I'm looking up the dates" message.
func Resolving(lang string) Screen { return Screen{Text: t(lang, "resolving")} }

// AddressNotFound: the provider doesn't know street + number (for example a wrong house number).
func AddressNotFound(lang string) Screen {
	return Screen{Text: t(lang, "address_not_found"), Keyboard: kb(
		row(btn(t(lang, "btn_retype"), CbWizRetype), btn(t(lang, "btn_other_zip"), CbWizZip)),
		cancelRow(lang),
	)}
}

// PickCandidate: the provider found several matching addresses.
func PickCandidate(lang string, labels []string, page int) Screen {
	rows := choiceRows(lang, CbWizCandPfx, labels, page)
	rows = append(rows, cancelRow(lang))
	return Screen{Text: t(lang, "pick_candidate"), Keyboard: kb(rows...)}
}

// PickOption shows a provider's follow-up question (for aha: the collection point).
// stepID selects the question text ("step_<id>"), unknown ids get a generic text.
func PickOption(lang, stepID string, labels []string, page int) Screen {
	title := t(lang, "step_"+stepID)
	if title == "step_"+stepID { // no text for this question: i18n returns the key itself
		title = t(lang, "pick_option")
	}
	rows := choiceRows(lang, CbWizOptPfx, labels, page)
	rows = append(rows, cancelRow(lang))
	return Screen{Text: title, Keyboard: kb(rows...)}
}

// Confirm is setup step 6: show the address and the next pickups, ask "is this right?".
func Confirm(lang, address, today string, days []Day, notes []Note) Screen {
	text := t(lang, "confirm_title", "address", address) + "\n"
	if len(days) == 0 {
		text += "\n" + t(lang, "confirm_empty")
	} else {
		text += "\n" + DayList(lang, days, today)
	}
	if len(notes) > 0 {
		lines := make([]string, 0, len(notes))
		for _, n := range notes {
			lines = append(lines, noteText(lang, n))
		}
		text += "\n\n" + strings.Join(lines, "\n")
	}
	if len(days) > 0 {
		text += "\n\n" + t(lang, "confirm_question")
	}
	return Screen{Text: text, Keyboard: kb(
		row(btn(t(lang, "btn_yes_ok"), CbWizOK), btn(t(lang, "btn_change"), CbWizChange)),
	)}
}

// SetupDone is the last setup message.
func SetupDone(lang, address string, private bool) Screen {
	if !private {
		return Screen{Text: t(lang, "group_setup_done", "address", address), Keyboard: kb(
			row(btn(t(lang, "btn_join"), CbRotJoin)),
			row(btn(t(lang, "btn_menu"), CbHome)),
		)}
	}
	return Screen{Text: t(lang, "setup_done", "address", address), Keyboard: kb(
		row(btn(t(lang, "btn_copy_group"), CbGroupCopy)),
		row(btn(t(lang, "btn_menu"), CbHome)),
	)}
}

// SetupError: a provider failed. The user can try again.
func SetupError(lang string) Screen {
	return Screen{Text: t(lang, "setup_error"), Keyboard: kb(
		row(btn(t(lang, "btn_retry"), CbWizRetry)),
		cancelRow(lang),
	)}
}

// Expired is shown when a button of an old, expired flow is pressed.
func Expired(lang string) Screen {
	return Screen{Text: t(lang, "session_expired"), Keyboard: kb(
		row(btn(t(lang, "btn_restart"), CbWizStart)),
	)}
}

// ReplyPrompt is the short message with the "reply here" field (ForceReply). Its text is
// only a hint, the real question is in the main wizard message.
func ReplyPrompt(lang, kind string) string { return t(lang, "reply_hint_"+kind) }

// ReplyPlaceholder is the grey hint inside the input field.
func ReplyPlaceholder(lang, kind string) string { return t(lang, "prompt_"+kind) }
