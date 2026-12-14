package screens

import "github.com/go-telegram/bot/models"

// Callback data is limited to 64 bytes by Telegram, so buttons carry only short
// codes like "wiz:sug:2" ("third suggestion"). The long values (street names, option
// lists) are kept in the wizard session in the database (PLAN.md §4.1).
// The scheme is "<area>:<action>[:<argument>]".
const (
	CbLangPrefix = "set:lang:" // + language code

	CbWizStart     = "wiz:start"
	CbWizCancel    = "wiz:cancel"
	CbWizZip       = "wiz:zip"       // enter another postcode
	CbWizRetype    = "wiz:retype"    // enter the address again
	CbWizAreaPfx   = "wiz:area:"     // + index
	CbWizBinPfx    = "wiz:bin:"      // + waste type key (toggle)
	CbWizBinsDone  = "wiz:binsdone"  //
	CbWizSugPfx    = "wiz:sug:"      // + index into the street suggestions
	CbWizNotListed = "wiz:notlisted" // street missing from the public index
	CbWizSearch    = "wiz:search"    // "search anyway" in the provider's list
	CbWizPSugPfx   = "wiz:psug:"     // + index into the provider's street suggestions
	CbWizCandPfx   = "wiz:cand:"     // + index into the provider's address candidates
	CbWizOptPfx    = "wiz:opt:"      // + index into a provider step's options
	CbWizPagePfx   = "wiz:page:"     // + page number
	CbWizOK        = "wiz:ok"
	CbWizChange    = "wiz:change"
	CbWizRetry     = "wiz:retry"
	CbWizSvcPfx    = "wiz:svc:"  // + option index | both | unk: who empties the bin
	CbWizPickPfx   = "wiz:pick:" // + service index | both | unk: which service has the right dates

	CbCityStart = "cr:start" // from the "postcode unknown" screen (postcode already known)
	CbCityBegin = "cr:begin" // from /help (ask the postcode first)
	CbCitySkip  = "cr:skip"  // skip the optional postcode

	CbWizPresetPfx = "wiz:preset:"  // + index of the reminder preset (toggle)
	CbWizRemDone   = "wiz:remdone"  // finish the setup with the chosen presets
	CbWizRemOther  = "wiz:remother" // finish, then open the reminders screen for another window

	CbReminders  = "m:rem" // the reminders list
	CbRemNew     = "rem:new"
	CbRemOffPfx  = "rem:off:" // + "m1" (day before) or "0" (pickup day)
	CbRemWinPfx  = "rem:win:" // + start hour
	CbRemBinPfx  = "rem:bin:" // + waste type key (toggle)
	CbRemAll     = "rem:all"
	CbRemSave    = "rem:save"
	CbRemEditPfx = "rem:edit:" // + reminder id
	CbRemDelPfx  = "rem:del:"  // + reminder id

	CbPause     = "m:pause"
	CbPausePfx  = "pause:" // + 3d | 1w | 2w | inf | resume
	CbSettings  = "m:settings"
	CbSetLang   = "s:lang"
	CbSetNagPfx = "s:nag:"   // + minutes, 0 = off
	CbSetUntil  = "s:until:" // + minutes since midnight
	CbSetSkip   = "s:skip"

	CbGroupCopy = "grp:copy" // private chat: copy the settings into a group
	CbRotation  = "m:rot"    // the rotation panel (groups)
	CbRotJoin   = "rot:join"
	CbRotLeave  = "rot:leave"
	CbRotSkip   = "rot:skip"
	CbRotOrder  = "rot:ord"
	CbRotSelPfx = "rot:sel:" // + user id: pick the person to move
	CbRotUpPfx  = "rot:up:"  // + user id
	CbRotDnPfx  = "rot:dn:"  // + user id

	CbHome      = "m:home"
	CbDonePfx   = "d:ok:"        // + pickup day as YYYYMMDD: "Rausgestellt"
	CbSnoozePfx = "d:snz:"       // + pickup day as YYYYMMDD: "In 1 Std. nochmal"
	CbPrivacy   = "m:privacy"    // what is stored
	CbDelete    = "m:delete"     // ask before deleting everything
	CbDeleteYes = "m:delete:yes" // really delete
	CbHelp      = "m:help"       // the /help screen, reachable from the menu
	CbNext      = "m:next"       // /next: first pickup of every bin
	CbWeek      = "m:week"       // /week: the next 7 days
	CbDatesDate = "m:dates:date"
	CbDatesBin  = "m:dates:bin"
	CbBins      = "m:bins"
	CbBinPfx    = "m:bin:" // + waste type key (toggle)
	CbAddress   = "m:addr"
	CbLanguage  = "m:lang"
)

// btn makes one inline button.
func btn(text, data string) models.InlineKeyboardButton {
	return models.InlineKeyboardButton{Text: text, CallbackData: data}
}

// kb makes a keyboard from rows of buttons.
func kb(rows ...[]models.InlineKeyboardButton) *models.InlineKeyboardMarkup {
	return &models.InlineKeyboardMarkup{InlineKeyboard: rows}
}

// row makes one row of buttons.
func row(b ...models.InlineKeyboardButton) []models.InlineKeyboardButton { return b }

// pageSize is how many choices one screen shows. Longer lists get "‹ ›" buttons.
const pageSize = 8

// choiceRows builds one button per choice for the page, with paging buttons if needed.
// prefix is the callback prefix of the choices ("wiz:opt:"); the index is the position
// in the FULL list, so the session only has to store the full list once.
func choiceRows(lang, prefix string, labels []string, page int) [][]models.InlineKeyboardButton {
	pages := (len(labels) + pageSize - 1) / pageSize
	if page < 0 || page >= pages {
		page = 0
	}
	from := page * pageSize
	to := from + pageSize
	if to > len(labels) {
		to = len(labels)
	}
	var rows [][]models.InlineKeyboardButton
	for i := from; i < to; i++ {
		rows = append(rows, row(btn(labels[i], prefix+itoa(i))))
	}
	if pages > 1 {
		var nav []models.InlineKeyboardButton
		if page > 0 {
			nav = append(nav, btn(t(lang, "btn_page_prev"), CbWizPagePfx+itoa(page-1)))
		}
		if page < pages-1 {
			nav = append(nav, btn(t(lang, "btn_page_next"), CbWizPagePfx+itoa(page+1)))
		}
		rows = append(rows, nav)
	}
	return rows
}
