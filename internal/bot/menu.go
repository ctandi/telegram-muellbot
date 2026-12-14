package bot

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/ctandi/telegram-muellbot/internal/bot/screens"
	"github.com/ctandi/telegram-muellbot/internal/i18n"
	"github.com/ctandi/telegram-muellbot/internal/store"
	"github.com/ctandi/telegram-muellbot/internal/waste"
)

func (b *Bot) t(key, lang string) string { return i18n.T(lang, key) }

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// index parses "<prefix><n>" and checks that n is a valid position in a list of length n.
func index(data, prefix string, length int) (int, bool) {
	i, err := strconv.Atoi(strings.TrimPrefix(data, prefix))
	if err != nil || i < 0 || i >= length {
		return 0, false
	}
	return i, true
}

func paramsJSON(m map[string]string) string {
	if m == nil {
		m = map[string]string{}
	}
	out, _ := json.Marshal(m) // a map of strings always marshals
	return string(out)
}

// groupDays turns pickup rows (sorted by day) into screen days. maxDays <= 0 means no limit.
func groupDays(rows []store.ChatPickup, maxDays int) []screens.Day {
	return groupDaysFor(rows, maxDays, 0)
}

// groupDaysFor is groupDays for a chat: lines of bins with a service choice (choice mask) name
// their services when the household has both or doesn't know which one it has (PLAN.md §3.6).
func groupDaysFor(rows []store.ChatPickup, maxDays, choice int) []screens.Day {
	var days []screens.Day
	for _, r := range rows {
		ty, _ := waste.FromBit(r.TypeBit)
		it := screens.Item{Type: ty, Label: r.RawLabel, Shifted: r.Shifted,
			Operators: screens.OperatorsFor(r.Providers, r.Mode, choice&r.TypeBit != 0)}
		if n := len(days); n > 0 && days[n-1].Date == r.Day {
			days[n-1].Items = append(days[n-1].Items, it)
			continue
		}
		if maxDays > 0 && len(days) >= maxDays {
			break
		}
		days = append(days, screens.Day{Date: r.Day, Items: []screens.Item{it}})
	}
	return days
}

// nextPerBin keeps only the first collection of each bin and groups them by day, so a bin
// that is collected later than the next few days is still listed. (Showing "the next 3
// days" hid the paper bin for a real address: paper came on the 4th pickup day.)
func nextPerBin(rows []store.ChatPickup) []screens.Day { return nextPerBinFor(rows, 0) }

func nextPerBinFor(rows []store.ChatPickup, choice int) []screens.Day {
	seen := map[int]bool{}
	var first []store.ChatPickup
	for _, r := range rows {
		if !seen[r.TypeBit] {
			seen[r.TypeBit] = true
			first = append(first, r)
		}
	}
	return groupDaysFor(first, 0, choice)
}

// perBin lists the first n dates of every bin.
func perBin(rows []store.ChatPickup, n int) map[waste.Type][]string {
	out := map[waste.Type][]string{}
	for _, r := range rows {
		ty, _ := waste.FromBit(r.TypeBit)
		if len(out[ty]) < n {
			out[ty] = append(out[ty], r.Day)
		}
	}
	return out
}

// pickups reads the pickups of a chat for the next `days` days, counting today.
func (b *Bot) pickups(ctx context.Context, chat store.Chat, days int) (today string, rows []store.ChatPickup) {
	today = b.today(chat.TZ)
	rows, err := b.store.ChatPickups(ctx, chat.ID, today, plusDays(today, days-1))
	if err != nil {
		b.log.Error("cannot read pickups", "err", err)
	}
	return today, rows
}

// homeScreen renders the main menu with the nearest pickup.
func (b *Bot) homeScreen(ctx context.Context, chat store.Chat) screens.Screen {
	today, rows := b.pickups(ctx, chat, 60)
	var next *screens.Day
	if d := groupDaysFor(rows, 1, b.choiceMask(chat.AreaID)); len(d) > 0 {
		next = &d[0]
	}
	return screens.Home(chat.Lang, chat.AddressLabel, today, next, b.pausedUntilText(chat), chat.Type != "private")
}

// chatOrSetup loads the chat. If the chat has not finished the setup, it answers with the
// "set up first" hint and returns ok=false.
func (b *Bot) chatOrSetup(ctx context.Context, chatID int64, private bool, replyTo func(screens.Screen)) (store.Chat, bool) {
	chat, ok, err := b.store.GetChat(ctx, chatID)
	if err != nil {
		b.log.Error("cannot read chat", "err", err)
		return chat, false
	}
	if !ok || !chat.SetupDone {
		lang := chat.Lang
		if lang == "" {
			lang = "de"
		}
		if private {
			replyTo(screens.NeedsSetup(lang))
		} else {
			replyTo(screens.Screen{Text: i18n.T(lang, "menu_group_hint")})
		}
		return chat, false
	}
	return chat, true
}

// onMenuCommand answers /menu, /next and /week.
func (b *Bot) onMenuCommand(ctx context.Context, chatID int64, private bool, which string) {
	reply := func(s screens.Screen) { b.sendScreen(ctx, chatID, s) }
	chat, ok := b.chatOrSetup(ctx, chatID, private, reply)
	if !ok {
		return
	}
	switch which {
	case "menu":
		reply(b.homeScreen(ctx, chat))
	case "next":
		today, rows := b.pickups(ctx, chat, 90)
		reply(screens.Next(chat.Lang, today, nextPerBinFor(rows, b.choiceMask(chat.AreaID))))
	case "week":
		today, rows := b.pickups(ctx, chat, 7)
		reply(screens.Week(chat.Lang, today, groupDaysFor(rows, 0, b.choiceMask(chat.AreaID))))
	case "bins":
		reply(b.binsScreen(ctx, chat))
	case "reminders":
		reply(b.remindersScreen(ctx, chat))
	case "settings":
		reply(b.settingsScreen(chat))
	case "pause":
		reply(screens.Pause(chat.Lang, b.pausedUntilText(chat)))
	case "resume":
		if err := b.store.SetPause(ctx, chat.ID, 0); err != nil {
			b.log.Error("cannot resume", "err", err)
			return
		}
		chat.PausedUntil = 0
		reply(b.homeScreen(ctx, chat))
	}
}

// choiceMask is the bins of the chat's area that have a service choice.
func (b *Bot) choiceMask(areaID string) int {
	if area, ok := b.cov.ByID(areaID); ok {
		return choiceMaskOf(area)
	}
	return 0
}

func (b *Bot) binsScreen(ctx context.Context, chat store.Chat) screens.Screen {
	area, ok := b.cov.ByID(chat.AreaID)
	if !ok {
		return screens.NeedsSetup(chat.Lang)
	}
	return screens.Bins(chat.Lang, binChoices(area, chat.TypesMask, b.unclearMask(ctx, chat.ID)))
}

// onMenuCallback handles the "m:" buttons of the menu.
func (b *Bot) onMenuCallback(ctx context.Context, s src, data string) (toast string) {
	chat, ok, err := b.store.GetChat(ctx, s.chatID)
	if err != nil || !ok || !chat.SetupDone {
		return ""
	}
	edit := func(sc screens.Screen) { b.edit(ctx, s.chatID, s.msgID, sc) }
	switch {
	case data == screens.CbHome:
		edit(b.homeScreen(ctx, chat))
	case data == screens.CbDatesDate:
		today, rows := b.pickups(ctx, chat, 14)
		edit(screens.Dates(chat.Lang, today, false, groupDaysFor(rows, 0, b.choiceMask(chat.AreaID)), nil))
	case data == screens.CbDatesBin:
		today, rows := b.pickups(ctx, chat, 200)
		edit(screens.Dates(chat.Lang, today, true, nil, perBin(rows, 3)))
	case data == screens.CbBins:
		edit(b.binsScreen(ctx, chat))
	case data == screens.CbHelp:
		if s.private {
			edit(screens.Help(chat.Lang, true))
		} else {
			edit(screens.HelpGroup(chat.Lang, true))
		}
	case data == screens.CbNext:
		today, rows := b.pickups(ctx, chat, 90)
		edit(screens.Next(chat.Lang, today, nextPerBinFor(rows, b.choiceMask(chat.AreaID))))
	case data == screens.CbWeek:
		today, rows := b.pickups(ctx, chat, 7)
		edit(screens.Week(chat.Lang, today, groupDaysFor(rows, 0, b.choiceMask(chat.AreaID))))
	case data == screens.CbReminders:
		edit(b.remindersScreen(ctx, chat))
	case data == screens.CbPause:
		edit(screens.Pause(chat.Lang, b.pausedUntilText(chat)))
	case data == screens.CbSettings:
		edit(b.settingsScreen(chat))
	case strings.HasPrefix(data, screens.CbBinPfx):
		area, ok := b.cov.ByID(chat.AreaID)
		ty, tok := waste.FromKey(strings.TrimPrefix(data, screens.CbBinPfx))
		if !ok || !tok || areaMask(area)&ty.Bit() == 0 {
			return ""
		}
		mask := chat.TypesMask ^ ty.Bit()
		if mask&areaMask(area) == 0 {
			return i18n.T(chat.Lang, "toast_one_bin")
		}
		// A bin with a service choice that was left out at the setup has no service yet: the
		// setup asks which one empties it (PLAN.md §3.6).
		if mask&ty.Bit() != 0 && b.coveredMask(ctx, chat.ID)&ty.Bit() == 0 {
			b.startSetup(ctx, s, s.msgID)
			return i18n.T(chat.Lang, "toast_bin_needs_setup")
		}
		if err := b.store.SetTypesMask(ctx, chat.ID, mask); err != nil {
			b.log.Error("cannot save bins", "err", err)
			return ""
		}
		chat.TypesMask = mask
		edit(b.binsScreen(ctx, chat))
		return i18n.T(chat.Lang, "toast_saved")
	case data == screens.CbAddress:
		b.startSetup(ctx, s, s.msgID)
	case data == screens.CbLanguage:
		other := "de"
		if chat.Lang == "de" {
			other = "en"
		}
		if _, err := b.store.SetLang(ctx, chat.ID, other); err != nil {
			b.log.Error("cannot change language", "err", err)
			return ""
		}
		chat.Lang = other
		edit(b.homeScreen(ctx, chat))
		return i18n.T(other, "toast_lang_changed")
	}
	return ""
}

// hasPrefixID reports whether data is "<prefix><number>".
func hasPrefixID(data, prefix string) bool {
	return strings.HasPrefix(data, prefix) && idOf(data, prefix) != 0
}

// idOf reads the Telegram user ID behind a button prefix (0 if there is none).
func idOf(data, prefix string) int64 {
	n, err := strconv.ParseInt(strings.TrimPrefix(data, prefix), 10, 64)
	if err != nil {
		return 0
	}
	return n
}
