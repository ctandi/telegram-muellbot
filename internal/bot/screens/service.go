package screens

import (
	"sort"
	"strings"

	"github.com/go-telegram/bot/models"

	"github.com/ctandi/telegram-muellbot/internal/waste"
)

// operatorNames are the names people know the services by. A provider that is not listed is shown
// by its ID, which is better than showing nothing.
var operatorNames = map[string]string{
	"aha":          "aha",
	"srh":          "Stadtreinigung Hamburg",
	"alba_bs":      "ALBA",
	"cederbaum_bs": "Cederbaum",
}

// OperatorName is the name of a data source as shown to people.
func OperatorName(provider string) string {
	if n, ok := operatorNames[provider]; ok {
		return n
	}
	return provider
}

// OperatorsFor decides whether a pickup line names its services (PLAN.md §3.6) and returns the
// names. It does so only for bins with a service choice (choiceBin), and only if two services
// delivered the line, or the household said "both" or "don't know" (mode 1 or 2, see store.SourceRow).
func OperatorsFor(providers []string, mode int, choiceBin bool) []string {
	if !choiceBin || (len(providers) < 2 && mode == 0) {
		return nil
	}
	names := make([]string, 0, len(providers))
	for _, p := range providers {
		names = append(names, OperatorName(p))
	}
	sort.Strings(names)
	return names
}

// ServiceOption is one service for a bin: who empties it and how to recognise the bin.
type ServiceOption struct {
	Operator string
	Hint     string
	Dates    []string // only for the "which one is right" screen: the next dates ("YYYY-MM-DD")
}

// PickService is the question "who empties your blue bin?" (PLAN.md §3.6). The buttons carry the
// index of the option, "both" or "unknown".
func PickService(lang string, bin waste.Type, opts []ServiceOption) Screen {
	hints := make([]string, 0, len(opts))
	for _, o := range opts {
		if o.Hint != "" {
			hints = append(hints, "• "+o.Operator+": "+o.Hint)
		}
	}
	text := t(lang, "svc_title", "emoji", bin.Emoji(), "bin", bin.Name(lang))
	if len(hints) > 0 {
		text += "\n\n" + strings.Join(hints, "\n")
	}
	rows := make([][]models.InlineKeyboardButton, 0, len(opts)+3)
	for i, o := range opts {
		rows = append(rows, row(btn(o.Operator, CbWizSvcPfx+itoa(i))))
	}
	rows = append(rows,
		row(btn(t(lang, "btn_svc_both"), CbWizSvcPfx+"both")),
		row(btn(t(lang, "btn_svc_unknown"), CbWizSvcPfx+"unk")),
		cancelRow(lang))
	return Screen{Text: text, Keyboard: kb(rows...)}
}

// SettleService is the second question, after the bot found dates at several services: it shows
// the dates side by side and asks again, with "Weiß immer noch nicht" as the way out.
func SettleService(lang string, bin waste.Type, opts []ServiceOption) Screen {
	lines := make([]string, 0, len(opts))
	for _, o := range opts {
		dates := make([]string, 0, len(o.Dates))
		for _, d := range o.Dates {
			dates = append(dates, ShortDate(lang, d))
		}
		lines = append(lines, "• "+o.Operator+": "+strings.Join(dates, ", "))
	}
	text := t(lang, "settle_title", "emoji", bin.Emoji(), "bin", bin.Name(lang)) + "\n\n" + strings.Join(lines, "\n") + "\n\n" + t(lang, "settle_question")
	rows := make([][]models.InlineKeyboardButton, 0, len(opts)+3)
	for i, o := range opts {
		rows = append(rows, row(btn(o.Operator, CbWizPickPfx+itoa(i))))
	}
	rows = append(rows,
		row(btn(t(lang, "btn_svc_both"), CbWizPickPfx+"both")),
		row(btn(t(lang, "btn_svc_still_unknown"), CbWizPickPfx+"unk")),
		cancelRow(lang))
	return Screen{Text: text, Keyboard: kb(rows...)}
}

// Note kinds for the confirm screen: what the bot found out about a bin with a service choice.
const (
	NoteFoundAt = "note_found_at" // exactly one service has dates
	NoteNone    = "note_none"     // no service has dates: the bin is left out
	NoteUnsure  = "note_unsure"   // the household doesn't know: reminders name the operator
	NoteBoth    = "note_both"     // the household has both
)

// Note is one line under the confirm screen's date list.
type Note struct {
	Kind     string
	Bin      waste.Type
	Operator string // for NoteFoundAt
}

func noteText(lang string, n Note) string {
	return t(lang, n.Kind, "emoji", n.Bin.Emoji(), "bin", n.Bin.Name(lang), "operator", n.Operator)
}
