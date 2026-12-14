package screens

import (
	"strings"
	"testing"

	"github.com/ctandi/telegram-muellbot/internal/waste"
)

func TestDayTokenRoundTripAndStaysSmall(t *testing.T) {
	tok := DayToken("2030-01-15")
	if tok != "20300115" {
		t.Fatalf("token = %q", tok)
	}
	if day, ok := ParseDayToken(tok); !ok || day != "2030-01-15" {
		t.Errorf("ParseDayToken = %q, %v", day, ok)
	}
	for _, bad := range []string{"", "2030", "20301315", "2030-01-15", "abcdefgh", "203001155"} {
		if _, ok := ParseDayToken(bad); ok {
			t.Errorf("%q must not parse", bad)
		}
	}
	// Telegram allows 64 bytes of callback data (PLAN.md §4.1).
	for _, cb := range []string{CbDonePfx + tok, CbSnoozePfx + tok} {
		if len(cb) > 64 {
			t.Errorf("%q is %d bytes", cb, len(cb))
		}
	}
}

func TestReminderButtonsCarryThePickupDay(t *testing.T) {
	kb := ReminderMessage("de", "2030-01-15", "2030-01-14", sampleDays[0].Items).Keyboard
	if kb == nil || len(kb.InlineKeyboard) != 1 || len(kb.InlineKeyboard[0]) != 2 {
		t.Fatalf("keyboard = %+v", kb)
	}
	b := kb.InlineKeyboard[0]
	if b[0].CallbackData != "d:ok:20300115" || b[1].CallbackData != "d:snz:20300115" {
		t.Errorf("callback data = %q, %q", b[0].CallbackData, b[1].CallbackData)
	}
	if !strings.Contains(b[0].Text, "Rausgestellt") || !strings.Contains(b[1].Text, "1 Std") {
		t.Errorf("button texts = %q, %q", b[0].Text, b[1].Text)
	}
	if Done("de", "", "19:42").Keyboard != nil && len(Done("de", "", "19:42").Keyboard.InlineKeyboard) != 0 {
		t.Error("the done message must have no buttons")
	}
}

// A name is user text: in the HTML reminder it must never become markup (PLAN.md §4.7).
func TestDutyLineEscapesTheNameAndMentionsThePerson(t *testing.T) {
	scr := WithDuty("de", ReminderMessage("de", "2030-01-15", "2030-01-14", sampleDays[0].Items), Duty{UserID: 42, Name: `Ben <script>&"x"`})
	if !scr.HTML {
		t.Fatal("the message must be sent as HTML")
	}
	if strings.Contains(scr.Text, "<script>") {
		t.Errorf("the name was not escaped: %s", scr.Text)
	}
	if !strings.Contains(scr.Text, `<a href="tg://user?id=42">Ben &lt;script&gt;&amp;&#34;x&#34;</a>`) {
		t.Errorf("mention missing: %s", scr.Text)
	}
	if scr.Keyboard == nil {
		t.Error("the buttons must stay")
	}
}

func TestPromptForMentionsTheAnswerer(t *testing.T) {
	got := PromptFor("Bitte antworte 👇", 7, "<Anna>")
	if !strings.Contains(got, `tg://user?id=7">&lt;Anna&gt;</a>`) {
		t.Errorf("got %q", got)
	}
}

func TestOperatorsAreNamedOnlyWhenNeeded(t *testing.T) {
	alba, ced := []string{"alba_bs"}, []string{"cederbaum_bs"}
	both := []string{"alba_bs", "cederbaum_bs"}
	for name, tc := range map[string]struct {
		providers []string
		mode      int
		choiceBin bool
		want      string
	}{
		"single service, sure":      {alba, 0, true, ""},
		"not a choice bin":          {both, 2, false, ""}, // residual waste never names the service
		"both services one day":     {both, 0, true, "ALBA + Cederbaum"},
		"household has both":        {ced, 2, true, "Cederbaum"},
		"household does not know":   {alba, 1, true, "ALBA"},
		"unknown provider id shown": {[]string{"zzz"}, 1, true, "zzz"},
	} {
		got := strings.Join(OperatorsFor(tc.providers, tc.mode, tc.choiceBin), " + ")
		if got != tc.want {
			t.Errorf("%s: got %q, want %q", name, got, tc.want)
		}
	}
	it := Item{Type: waste.Paper, Operators: []string{"ALBA", "Cederbaum"}}
	if got := ItemText("de", it); got != "🔵 Papier (ALBA + Cederbaum)" {
		t.Errorf("ItemText = %q", got)
	}
}
