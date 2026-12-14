package screens

import (
	"strings"
	"testing"

	"github.com/ctandi/telegram-muellbot/internal/waste"
)

// A fixed "today" (a Monday), so dates in the golden files never change.
const today = "2030-01-14"

var sampleDays = []Day{
	{Date: "2030-01-14", Items: []Item{{Type: waste.Residual}, {Type: waste.Packaging, Shifted: true}}},
	{Date: "2030-01-15", Items: []Item{{Type: waste.Bio}}},
	{Date: "2030-01-17", Items: []Item{{Type: waste.Paper}, {Type: waste.Other, Label: "Sperrmüll"}}},
	{Date: "2030-01-30", Items: []Item{{Type: waste.Residual}}},
}

var sampleBins = []BinChoice{
	{Type: waste.Residual, On: true},
	{Type: waste.Bio, On: true},
	{Type: waste.Paper, On: false},
	{Type: waste.Packaging, On: true, Operator: "Remondis"},
}

// every screen, for the golden files AND for the generic checks below
func allScreens() map[string]Screen {
	out := map[string]Screen{}
	long := []string{"Abholplatz A", "Abholplatz B", "Abholplatz C", "Abholplatz D", "Abholplatz E",
		"Abholplatz F", "Abholplatz G", "Abholplatz H", "Abholplatz I", "Abholplatz J"}
	for _, lang := range []string{"de", "en"} {
		add := func(name string, s Screen) { out[name+"_"+lang] = s }
		add("ask_zip", AskZIP(lang, false))
		add("ask_zip_invalid", AskZIP(lang, true))
		add("zip_unknown", ZIPUnknown(lang, "99999"))
		add("pick_area", PickArea(lang, "30823", []string{"Garbsen", "Seelze"}))
		add("pick_bins", PickBins(lang, sampleBins))
		add("ask_address", AskAddress(lang, "Hannover", "30159"))
		add("ask_number", AskNumber(lang, "Lister Meile"))
		add("suggest", Suggest(lang, []string{"Lister Meile 20", "Listerstraße 20 (30163)"}, false))
		add("suggest_provider", Suggest(lang, []string{"Lister Meile"}, true))
		add("street_not_found", StreetNotFound(lang, "30159"))
		add("provider_street_not_found", ProviderStreetNotFound(lang))
		add("resolving", Resolving(lang))
		add("address_not_found", AddressNotFound(lang))
		add("pick_candidate", PickCandidate(lang, []string{"Zabelweg 1 (Ost)", "Zabelweg 1 (West)"}, 0))
		add("pick_option_ladeort", PickOption(lang, "ladeort", long, 0))
		add("pick_option_ladeort_page2", PickOption(lang, "ladeort", long, 1))
		add("pick_option_generic", PickOption(lang, "something", long[:2], 0))
		add("confirm", Confirm(lang, "Trammplatz 2, 30159 Hannover", today, sampleDays, nil))
		add("confirm_empty", Confirm(lang, "Trammplatz 2, 30159 Hannover", today, nil, nil))
		add("confirm_notes", Confirm(lang, "Altstadtmarkt 7, 38100 Braunschweig", today, sampleDays, []Note{
			{Kind: NoteFoundAt, Bin: waste.Paper, Operator: "Cederbaum"}, {Kind: NoteNone, Bin: waste.Packaging},
			{Kind: NoteUnsure, Bin: waste.Paper}, {Kind: NoteBoth, Bin: waste.Paper}}))
		svc := []ServiceOption{{Operator: "ALBA", Hint: "Aufkleber „ALBA“ auf der blauen Tonne"}, {Operator: "Cederbaum", Hint: "Aufkleber „Cederbaum“ auf der blauen Tonne"}}
		add("pick_service", PickService(lang, waste.Paper, svc))
		add("settle_service", SettleService(lang, waste.Paper, []ServiceOption{
			{Operator: "ALBA", Dates: []string{"2030-01-15", "2030-01-29"}}, {Operator: "Cederbaum", Dates: []string{"2030-01-17", "2030-01-31"}}}))
		add("bins_unclear", Bins(lang, []BinChoice{{Type: waste.Residual, On: true}, {Type: waste.Paper, On: true, Unclear: true}}))
		add("dates_with_operators", Next(lang, today, []Day{{Date: "2030-01-15", Items: []Item{
			{Type: waste.Paper, Operators: []string{"ALBA", "Cederbaum"}}, {Type: waste.Residual}}}}))
		add("setup_done", SetupDone(lang, "Trammplatz 2, Hannover", true))
		add("setup_done_group", SetupDone(lang, "Trammplatz 2, Hannover", false))
		add("setup_error", SetupError(lang))
		add("expired", Expired(lang))
		add("home", Home(lang, "Trammplatz 2, Hannover", today, &sampleDays[0], "", false))
		add("home_paused", Home(lang, "Trammplatz 2, Hannover", today, &sampleDays[0], "28.12.", false))
		add("home_paused_forever", Home(lang, "Trammplatz 2, Hannover", today, nil, "forever", false))
		add("home_nothing", Home(lang, "Trammplatz 2, Hannover", today, nil, "", false))
		add("dates_by_date", Dates(lang, today, false, sampleDays, nil))
		add("dates_by_bin", Dates(lang, today, true, nil, map[waste.Type][]string{
			waste.Residual: {"2030-01-14", "2030-01-30"}, waste.Paper: {"2030-01-17"}}))
		add("dates_empty", Dates(lang, today, false, nil, nil))
		add("next", Next(lang, today, sampleDays[:2]))
		add("week", Week(lang, today, sampleDays[:3]))
		add("week_empty", Week(lang, today, nil))
		add("bins", Bins(lang, sampleBins))
		add("needs_setup", NeedsSetup(lang))
		add("city_ask_zip", CityAskZIP(lang))
		add("city_ask_city", CityAskCity(lang, false))
		add("city_ask_city_invalid", CityAskCity(lang, true))
		add("city_thanks_one", CityThanks(lang, "Musterstadt", 1))
		add("city_thanks_many", CityThanks(lang, "Musterstadt", 4))
		add("city_limit", CityLimit(lang))
		rv := []ReminderView{{ID: 1, DayOffset: -1, StartHour: 15}, {ID: 2, DayOffset: 0, StartHour: 6, Bins: []waste.Type{waste.Residual, waste.Packaging}}}
		add("reminders", Reminders(lang, rv, true, ""))
		add("reminders_full", Reminders(lang, rv, false, ""))
		add("reminders_empty", Reminders(lang, nil, true, ""))
		add("reminders_paused", Reminders(lang, rv, true, "28.12."))
		add("reminders_paused_forever", Reminders(lang, rv, true, "forever"))
		add("help_menu", Help(lang, true))
		add("reminder_day", ReminderDay(lang))
		add("reminder_window_before", ReminderWindow(lang, -1))
		add("reminder_window_of", ReminderWindow(lang, 0))
		add("reminder_bins", ReminderBins(lang, -1, 15, sampleBins))
		add("setup_reminders", SetupReminders(lang, []bool{true, false, false}))
		add("pause", Pause(lang, ""))
		add("pause_active", Pause(lang, "28.12."))
		add("pause_forever", Pause(lang, "forever"))
		add("settings", Settings(lang, SettingsView{NagIntervalMin: 60, NagUntilMin: 22 * 60, SkipAfterDone: true, Private: true}))
		add("settings_group", Settings(lang, SettingsView{NagIntervalMin: 60, NagUntilMin: 22 * 60, SkipAfterDone: true}))
		add("reminder_message_tomorrow", ReminderMessage(lang, "2030-01-15", "2030-01-14", sampleDays[0].Items))
		add("reminder_message_today", ReminderMessage(lang, "2030-01-15", "2030-01-15", sampleDays[1].Items))
		add("reminder_message_later", ReminderMessage(lang, "2030-01-17", "2030-01-14", sampleDays[2].Items))
		add("followup_tomorrow", FollowUpMessage(lang, "2030-01-15", "2030-01-14", sampleDays[0].Items))
		add("followup_today", FollowUpMessage(lang, "2030-01-15", "2030-01-15", sampleDays[1].Items))
		add("home_group", Home(lang, "Trammplatz 2, Hannover", today, &sampleDays[0], "", true))
		add("welcome_group", Welcome(lang, false))
		members := []Member{{UserID: 11, Name: "Anna"}, {UserID: 22, Name: "Ben"}, {UserID: 33, Name: "Carla Müller"}}
		add("rotation", Rotation(lang, members, 1, "2030-01-15"))
		add("rotation_one", Rotation(lang, members[:1], 0, ""))
		add("rotation_empty", Rotation(lang, nil, -1, ""))
		add("rotation_order", RotationOrder(lang, members, 0))
		add("rotation_order_selected", RotationOrder(lang, members, 22))
		add("copy_to_group", CopyToGroup(lang, "https://t.me/TonnenTickerBot?startgroup=copy_abc"))
		add("copy_done", CopyDone(lang, "Trammplatz 2, Hannover"))
		add("help_group", HelpGroup(lang, true))
		add("admin_only", AdminOnly(lang))
		add("rotation_private", RotationPrivate(lang))
		add("copy_not_set_up", CopyNotSetUp(lang))
		add("copy_invalid", CopyInvalid(lang))
		add("copy_failed", CopyFailed(lang))
		add("reminder_with_duty", WithDuty(lang, ReminderMessage(lang, "2030-01-15", "2030-01-14", sampleDays[0].Items), Duty{UserID: 22, Name: "Ben <b>&"}))
		add("done_private", Done(lang, "", "19:42"))
		add("done_by_name", Done(lang, "Anna", "19:42"))
	}
	return out
}

func TestGoldenScreens(t *testing.T) {
	for name, s := range allScreens() {
		checkGolden(t, name, s)
	}
}

// Telegram rejects callback data longer than 64 bytes, and a button without data does nothing.
func TestAllCallbackDataIsValid(t *testing.T) {
	for name, s := range allScreens() {
		if s.Text == "" {
			t.Errorf("%s: empty text", name)
		}
		if strings.HasPrefix(s.Text, "step_") || strings.Contains(s.Text, "{") {
			t.Errorf("%s: text has a missing key or unfilled placeholder: %q", name, s.Text)
		}
		if s.Keyboard == nil {
			continue
		}
		for _, r := range s.Keyboard.InlineKeyboard {
			for _, b := range r {
				if b.URL != "" {
					continue // a link button opens a URL and has no callback data
				}
				if b.CallbackData == "" || len(b.CallbackData) > 64 {
					t.Errorf("%s: callback data %q is empty or longer than 64 bytes", name, b.CallbackData)
				}
				if b.Text == "" || strings.Contains(b.Text, "_") && !strings.Contains(b.Text, " ") {
					t.Errorf("%s: button text %q looks like a missing key", name, b.Text)
				}
			}
		}
	}
}

func TestFriendlyDate(t *testing.T) {
	cases := []struct{ lang, date, want string }{
		{"de", "2030-01-14", "Heute (Mo, 14.01.)"},
		{"de", "2030-01-15", "Morgen (Di, 15.01.)"},
		{"de", "2030-01-17", "In 3 Tagen (Do, 17.01.)"},
		{"de", "2030-01-30", "Mi, 30.01."},
		{"en", "2030-01-15", "Tomorrow (Tue, 15.01.)"},
		{"de", "kaputt", "kaputt"},
	}
	for _, c := range cases {
		if got := FriendlyDate(c.lang, c.date, today); got != c.want {
			t.Errorf("FriendlyDate(%s,%s) = %q, want %q", c.lang, c.date, got, c.want)
		}
	}
}
