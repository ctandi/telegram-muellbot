package bot

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/go-telegram/bot/models"

	"github.com/ctandi/telegram-muellbot/internal/coverage"
	"github.com/ctandi/telegram-muellbot/internal/provider"
	"github.com/ctandi/telegram-muellbot/internal/store"
	"github.com/ctandi/telegram-muellbot/internal/streets"
	"github.com/ctandi/telegram-muellbot/internal/waste"
)

// ---- fakes: a tiny coverage registry, street matcher and provider ------------------------

func hannoverBins(packagingOperator string) []coverage.Bin {
	return []coverage.Bin{
		{Type: waste.Residual, Options: []coverage.Option{{Operator: "aha", Source: "aha"}}},
		{Type: waste.Bio, Options: []coverage.Option{{Operator: "aha", Source: "aha"}}},
		{Type: waste.Paper, Options: []coverage.Option{{Operator: "aha", Source: "aha"}}},
		{Type: waste.Packaging, Options: []coverage.Option{{Operator: packagingOperator, Source: "aha"}}},
	}
}

type fakeCov struct{ areas []coverage.Area }

func newFakeCov() *fakeCov {
	return &fakeCov{areas: []coverage.Area{
		{ID: "hannover", Name: "Hannover", RegionalKeys: []string{"03241001"}, ZIPs: []string{"30159"}, Bins: hannoverBins("aha")},
		{ID: "garbsen", Name: "Garbsen", RegionalKeys: []string{"03241005"}, ZIPs: []string{"30823"}, Bins: hannoverBins("Remondis")},
		{ID: "seelze", Name: "Seelze", RegionalKeys: []string{"03241011"}, ZIPs: []string{"30823"}, Bins: hannoverBins("Remondis")},
	}}
}

func (f *fakeCov) ByZIP(zip string) []coverage.Area {
	var out []coverage.Area
	for _, a := range f.areas {
		for _, z := range a.ZIPs {
			if z == zip {
				out = append(out, a)
			}
		}
	}
	return out
}

func (f *fakeCov) ByID(id string) (coverage.Area, bool) {
	for _, a := range f.areas {
		if a.ID == id {
			return a, true
		}
	}
	return coverage.Area{}, false
}

// fakeStreets understands a few fixed inputs, so tests don't depend on the real street data.
type fakeStreets struct{}

func (fakeStreets) Match(zip string, _ []string, input string) streets.Result {
	in := strings.ToLower(input)
	tp := streets.Candidate{Name: "Trammplatz", ZIP: "30159", Municipality: "Hannover"}
	switch {
	case in == "trammplatz 2":
		return streets.Result{Kind: streets.Exact, Candidates: []streets.Candidate{tp}, Street: "Trammplatz", Number: "2"}
	case in == "trammplatz":
		return streets.Result{Kind: streets.Exact, Candidates: []streets.Candidate{tp}, Street: "Trammplatz", NeedsNumber: true}
	case in == "trampplatz 2":
		other := streets.Candidate{Name: "Trammstraße", ZIP: "30163", Municipality: "Hannover"}
		return streets.Result{Kind: streets.Suggest, Candidates: []streets.Candidate{tp, other}, Street: "Trampplatz", Number: "2"}
	}
	return streets.Result{Kind: streets.None, Street: "Tramplatz", Number: "1"} // close to the provider's "Trammplatz"
}

// fakeAha is a provider that knows exactly one street.
type fakeAha struct {
	known      string // street it finds; others give 0 candidates
	resolves   int
	fetches    int
	failFetch  bool
	askLadeort bool
}

func (f *fakeAha) ID() string                { return "aha" }
func (f *fakeAha) DisplayName(string) string { return "aha" }
func (f *fakeAha) Resolve(_ context.Context, _ coverage.Area, a provider.NormalizedAddress) ([]provider.Address, error) {
	f.resolves++
	if a.Street != f.known {
		return nil, nil
	}
	return []provider.Address{{Provider: "aha", Key: "aha:test", Label: a.Street, City: a.Municipality, Params: map[string]string{"s": "1"}}}, nil
}
func (f *fakeAha) NextStep(_ context.Context, _ coverage.Area, addr provider.Address, answers []provider.Answer) (provider.Step, provider.Address, error) {
	if f.askLadeort && len(answers) == 0 {
		return provider.Step{Kind: provider.StepChoice, ID: "ladeort", Options: []provider.Option{{ID: "L1", Label: "Hof"}, {ID: "L2", Label: "Straße"}}}, addr, nil
	}
	if len(answers) > 0 {
		addr.Key += ":" + answers[0].OptionID
	}
	return provider.Step{Kind: provider.StepDone}, addr, nil
}
func (f *fakeAha) SearchStreets(context.Context, coverage.Area, string) ([]string, error) {
	return []string{"Trammplatz", "Trammstraße"}, nil
}
func (f *fakeAha) Fetch(context.Context, provider.Address) ([]provider.Pickup, error) {
	f.fetches++
	if f.failFetch {
		return nil, fmt.Errorf("website down")
	}
	return []provider.Pickup{
		{Day: "2030-01-15", Type: waste.Residual, RawLabel: "Restabfall"},
		{Day: "2030-01-15", Type: waste.Packaging, RawLabel: "Leichtverpackungen", Shifted: true},
		{Day: "2030-01-17", Type: waste.Paper, RawLabel: "Papier"},
		{Day: "2030-01-29", Type: waste.Bio, RawLabel: "Bioabfall"},
	}, nil
}

// wizardRig is a rig with the fakes plugged in. The clock stands at Monday 2030-01-14, 10:00 in Berlin.
func newWizardRig(t *testing.T) (*rig, *fakeAha) { return newWizardRigOpts(t, nil) }

// newWizardRigOpts is newWizardRig with a chance to change the bot's options.
func newWizardRigOpts(t *testing.T, tweak func(*Options)) (*rig, *fakeAha) {
	t.Helper()
	aha := &fakeAha{known: "Trammplatz", askLadeort: true}
	loc, _ := time.LoadLocation("Europe/Berlin")
	r := newRigOpts(t, func(o *Options) {
		o.Coverage = newFakeCov()
		o.Streets = fakeStreets{}
		o.Providers = map[string]provider.Provider{"aha": aha}
		o.Clock = func() time.Time { return time.Date(2030, 1, 14, 10, 0, 0, 0, loc) }
		if tweak != nil {
			tweak(o)
		}
	})
	return r, aha
}

// lastEdit returns the most recent message edit (the wizard changes one message).
func (r *rig) lastEdit(t *testing.T) call {
	t.Helper()
	e := r.tg.callsOf("editMessageText")
	if len(e) == 0 {
		t.Fatal("the bot edited no message")
	}
	return e[len(e)-1]
}

func (r *rig) expectEdit(t *testing.T, step string, parts ...string) {
	t.Helper()
	e := r.lastEdit(t)
	all := e.form["text"] + "\n" + e.form["reply_markup"]
	for _, p := range parts {
		if !strings.Contains(all, p) {
			t.Fatalf("%s: the screen should contain %q, got:\n%s", step, p, all)
		}
	}
}

const priv = models.ChatTypePrivate

// runSetup goes through the whole setup for Trammplatz 2 (with the collection-point question).
func runSetup(t *testing.T, r *rig) {
	t.Helper()
	r.say(t, 1, priv, "de", "/start")
	r.press(t, 1, priv, "wiz:start")
	r.expectEdit(t, "ask zip", "Postleitzahl")
	r.say(t, 1, priv, "de", "30159")
	r.expectEdit(t, "bins", "Welche Tonnen hast du?", "wiz:bin:residual")
	r.press(t, 1, priv, "wiz:binsdone")
	r.expectEdit(t, "ask address", "Hannover", "30159")
	r.say(t, 1, priv, "de", "Trammplatz 2")
	r.expectEdit(t, "ladeort question", "Abholplatz", "wiz:opt:0", "wiz:opt:1")
	r.press(t, 1, priv, "wiz:opt:1")
	r.expectEdit(t, "confirm", "Trammplatz 2, 30159 Hannover", "Morgen (Di, 15.01.)", "Restmüll", "Stimmt das?", "wiz:ok")
}

// ---- tests ----------------------------------------------------------------

func TestSetupWizardHappyPath(t *testing.T) {
	r, aha := newWizardRig(t)
	runSetup(t, r)
	r.press(t, 1, priv, "wiz:ok")
	r.expectEdit(t, "reminder step", "Wann soll ich dich erinnern", "wiz:preset:0", "wiz:remdone")
	r.press(t, 1, priv, "wiz:remdone") // the evening-before preset is on by default
	r.expectEdit(t, "done", "Fertig", "Trammplatz 2, 30159 Hannover")

	ctx := context.Background()
	chat, ok, err := r.st.GetChat(ctx, 1)
	if err != nil || !ok || !chat.SetupDone || chat.AreaID != "hannover" || chat.ZIP != "30159" {
		t.Fatalf("chat = %+v ok=%v err=%v", chat, ok, err)
	}
	if aha.resolves != 1 || aha.fetches != 1 {
		t.Errorf("provider asked %d/%d times, want 1/1", aha.resolves, aha.fetches)
	}
	// The wizard session is gone, and the user's answers and prompts were tidied away.
	if _, found, _ := r.st.SessionByUser(ctx, 1, 99, time.Now()); found {
		t.Error("the session should be deleted after the setup")
	}
	if n := len(r.tg.callsOf("deleteMessage")); n < 3 {
		t.Errorf("deleted %d messages, want the answers and prompts to be removed", n)
	}

	// The menu and the commands now work from the stored data.
	r.press(t, 1, priv, "m:home")
	r.expectEdit(t, "home", "Trammplatz 2, 30159 Hannover", "Nächste Abholung: Morgen (Di, 15.01.)", "m:dates:date")
	r.say(t, 1, priv, "de", "/next")
	got := r.lastSent(t).form["text"]
	for _, want := range []string{"Morgen (Di, 15.01.)", "Restmüll", "Gelbe Tonne / Gelber Sack (verschoben)", "In 3 Tagen (Do, 17.01.)", "Papier", "Biotonne"} {
		if !strings.Contains(got, want) {
			t.Errorf("/next lacks %q:\n%s", want, got)
		}
	}
	r.say(t, 1, priv, "de", "/week")
	got = r.lastSent(t).form["text"]
	if !strings.Contains(got, "Papier") || strings.Contains(got, "Biotonne") {
		t.Errorf("/week should show the next 7 days only (paper yes, bio on the 29th no):\n%s", got)
	}
	r.press(t, 1, priv, "m:dates:bin")
	r.expectEdit(t, "dates by bin", "Restmüll", "Papier", "Biotonne")
	// /start for a set-up chat opens the menu instead of the welcome screen.
	r.say(t, 1, priv, "de", "/start")
	if !strings.Contains(r.lastSent(t).form["text"], "Tonnen-Ticker · Trammplatz 2") {
		t.Errorf("/start after setup should open the menu: %q", r.lastSent(t).form["text"])
	}
}

func TestBinsCanBeSwitchedInTheMenu(t *testing.T) {
	r, _ := newWizardRig(t)
	runSetup(t, r)
	r.press(t, 1, priv, "wiz:ok")
	r.press(t, 1, priv, "wiz:remdone")

	r.press(t, 1, priv, "m:bins")
	r.press(t, 1, priv, "m:bin:residual") // switch residual waste off
	r.say(t, 1, priv, "de", "/next")
	got := r.lastSent(t).form["text"]
	if strings.Contains(got, "Restmüll") || !strings.Contains(got, "Papier") {
		t.Errorf("after switching residual off:\n%s", got)
	}
	// The last remaining bin can't be switched off, but all others can.
	for _, k := range []string{"bio", "packaging"} {
		r.press(t, 1, priv, "m:bin:"+k)
	}
	before := len(r.tg.callsOf("editMessageText"))
	r.press(t, 1, priv, "m:bin:paper")
	if len(r.tg.callsOf("editMessageText")) != before {
		t.Error("the last bin must stay on")
	}
	answers := r.tg.callsOf("answerCallbackQuery")
	if last := answers[len(answers)-1]; !strings.Contains(last.form["text"], "Mindestens eine Tonne") {
		t.Errorf("toast = %q", last.form["text"])
	}
}

func TestTyposShowSuggestions(t *testing.T) {
	r, _ := newWizardRig(t)
	r.say(t, 1, priv, "de", "/start")
	r.press(t, 1, priv, "wiz:start")
	r.say(t, 1, priv, "de", "30159")
	r.press(t, 1, priv, "wiz:binsdone")
	r.say(t, 1, priv, "de", "Trampplatz 2")
	// The keyboard of "Meintest du": two suggestions, the second with its own postcode, plus the escape hatches.
	r.expectEdit(t, "suggestions", "Meintest du", "Trammplatz 2", "Trammstraße 2 (30163)", "wiz:sug:1", "wiz:retype", "wiz:notlisted")
	r.press(t, 1, priv, "wiz:sug:0")
	r.expectEdit(t, "ladeort", "Abholplatz")
}

func TestHouseNumberIsAskedWhenMissing(t *testing.T) {
	r, _ := newWizardRig(t)
	r.say(t, 1, priv, "de", "/start")
	r.press(t, 1, priv, "wiz:start")
	r.say(t, 1, priv, "de", "30159")
	r.press(t, 1, priv, "wiz:binsdone")
	r.say(t, 1, priv, "de", "Trammplatz")
	r.expectEdit(t, "ask number", "Hausnummer", "Trammplatz")
	r.say(t, 1, priv, "de", "nonsense")
	r.expectEdit(t, "ask number again", "Hausnummer")
	r.say(t, 1, priv, "de", "2 a")
	r.expectEdit(t, "ladeort", "Abholplatz")
}

func TestStreetMissingInTheIndexFallsBackToTheProvidersList(t *testing.T) {
	r, aha := newWizardRig(t)
	r.say(t, 1, priv, "de", "/start")
	r.press(t, 1, priv, "wiz:start")
	r.say(t, 1, priv, "de", "30159")
	r.press(t, 1, priv, "wiz:binsdone")
	r.say(t, 1, priv, "de", "Nirgendwo 1")
	r.expectEdit(t, "not found", "nicht gefunden", "wiz:search", "wiz:zip")
	if aha.resolves != 0 {
		t.Fatal("the provider must not be asked before the street is confirmed")
	}
	r.press(t, 1, priv, "wiz:search")
	r.expectEdit(t, "provider list", "Liste des Entsorgers", "wiz:psug:0")
	r.press(t, 1, priv, "wiz:psug:0") // "Trammplatz"; the number 1 was typed before
	r.expectEdit(t, "ladeort", "Abholplatz")
}

func TestSeveralAreasForOnePostcodeAndOperatorNote(t *testing.T) {
	r, _ := newWizardRig(t)
	r.say(t, 1, priv, "de", "/start")
	r.press(t, 1, priv, "wiz:start")
	r.say(t, 1, priv, "de", "30823")
	r.expectEdit(t, "pick area", "mehreren Orten", "Garbsen", "Seelze", "wiz:area:1")
	r.press(t, 1, priv, "wiz:area:0")
	r.expectEdit(t, "bins", "Gelbe Tonne / Gelber Sack: geleert von Remondis")
	r.press(t, 1, priv, "wiz:bin:residual")
	if e := r.lastEdit(t).form["reply_markup"]; !strings.Contains(e, "⬜ ⚫") {
		t.Errorf("residual should now be off: %s", e)
	}
}

func TestInvalidPostcodeKeepsAsking(t *testing.T) {
	r, _ := newWizardRig(t)
	r.say(t, 1, priv, "de", "/start")
	r.press(t, 1, priv, "wiz:start")
	r.say(t, 1, priv, "de", "3015")
	r.expectEdit(t, "invalid", "genau 5 Ziffern")
	r.say(t, 1, priv, "de", "abcde")
	r.expectEdit(t, "invalid again", "genau 5 Ziffern")
	r.say(t, 1, priv, "de", "30159")
	r.expectEdit(t, "bins", "Welche Tonnen")
}

func TestProviderFailureCanBeRetried(t *testing.T) {
	r, aha := newWizardRig(t)
	aha.askLadeort = false
	aha.failFetch = true
	r.say(t, 1, priv, "de", "/start")
	r.press(t, 1, priv, "wiz:start")
	r.say(t, 1, priv, "de", "30159")
	r.press(t, 1, priv, "wiz:binsdone")
	r.say(t, 1, priv, "de", "Trammplatz 2")
	r.expectEdit(t, "error", "nicht geklappt", "wiz:retry")
	aha.failFetch = false
	r.press(t, 1, priv, "wiz:retry")
	r.expectEdit(t, "confirm", "Stimmt das?")
}

func TestExpiredAndForeignButtons(t *testing.T) {
	r, _ := newWizardRig(t)
	r.say(t, 1, priv, "de", "/start")
	r.press(t, 1, priv, "wiz:ok") // no session yet
	r.expectEdit(t, "expired", "Abgelaufen", "wiz:start")
	answers := r.tg.callsOf("answerCallbackQuery")
	if !strings.Contains(answers[len(answers)-1].form["text"], "Abgelaufen") {
		t.Errorf("toast = %q", answers[len(answers)-1].form["text"])
	}
	// Menu buttons of a chat that has no setup do nothing.
	before := len(r.tg.callsOf("editMessageText"))
	r.press(t, 1, priv, "m:dates:date")
	if len(r.tg.callsOf("editMessageText")) != before {
		t.Error("menu buttons need a finished setup")
	}
	// Commands that need an address say so.
	r.say(t, 1, priv, "de", "/next")
	if !strings.Contains(r.lastSent(t).form["text"], "Richte zuerst deine Adresse ein") {
		t.Errorf("/next without setup: %q", r.lastSent(t).form["text"])
	}
}

func TestCancelGoesBackToTheStart(t *testing.T) {
	r, _ := newWizardRig(t)
	r.say(t, 1, priv, "de", "/start")
	r.press(t, 1, priv, "wiz:start")
	r.press(t, 1, priv, "wiz:cancel")
	r.expectEdit(t, "welcome", "Hallo", "wiz:start")
	if _, found, _ := r.st.SessionByUser(context.Background(), 1, 99, time.Now()); found {
		t.Error("cancel must end the session")
	}
}

func TestCityRequestFlow(t *testing.T) {
	r, _ := newWizardRig(t)
	r.say(t, 1, priv, "de", "/start")
	r.press(t, 1, priv, "wiz:start")
	r.say(t, 1, priv, "de", "99999")
	r.expectEdit(t, "unknown postcode", "noch nicht unterwegs", "cr:start", "wiz:zip")
	r.press(t, 1, priv, "cr:start")
	r.expectEdit(t, "ask city", "Welche Stadt")
	r.say(t, 1, priv, "de", "1")
	r.expectEdit(t, "invalid city", "nicht verstanden")
	r.say(t, 1, priv, "de", "Müster-Stadt")
	r.expectEdit(t, "thanks", "Ich habe deinen Wunsch", "Müster-Stadt", "Erste")

	// A second person asks for the same city, spelled differently: counted together.
	r.say(t, 2, priv, "en", "/help")
	r.press(t, 2, priv, "cr:begin")
	r.expectEdit(t, "ask zip", "postcode", "cr:skip")
	r.press(t, 2, priv, "cr:skip")
	r.say(t, 2, priv, "en", "muester stadt")
	r.expectEdit(t, "thanks 2", "2 people already asked")

	sums, err := r.st.CityRequestSummaries(context.Background())
	if err != nil || len(sums) != 1 || sums[0].Count != 2 || sums[0].ZIP != "99999" {
		t.Fatalf("summaries = %+v err %v", sums, err)
	}
}

// Nothing the user types may reach the logs (PLAN.md §8.2 and CLAUDE.md).
func TestTypedTextAndAddressesAreNeverLogged(t *testing.T) {
	r, _ := newWizardRig(t)
	runSetup(t, r)
	r.press(t, 1, priv, "wiz:ok")
	r.press(t, 1, priv, "wiz:remdone")
	r.say(t, 1, priv, "de", "/address")
	r.say(t, 1, priv, "de", "99999")
	r.press(t, 1, priv, "cr:start")
	r.say(t, 1, priv, "de", "Geheimstadt")
	for _, secret := range []string{"Trammplatz", "Geheimstadt", "30159", "Hannover", "99999"} {
		if strings.Contains(r.logs.String(), secret) {
			t.Errorf("the logs contain %q:\n%s", secret, r.logs.String())
		}
	}
}

func TestChangingTheAddressReplacesTheOldSetup(t *testing.T) {
	r, _ := newWizardRig(t)
	runSetup(t, r)
	r.press(t, 1, priv, "wiz:ok")
	r.press(t, 1, priv, "wiz:remdone")
	r.press(t, 1, priv, "m:addr") // "Adresse" in the menu starts the wizard again
	r.expectEdit(t, "ask zip", "Postleitzahl")
	// The old setup stays in force until the new one is confirmed.
	chat, _, _ := r.st.GetChat(context.Background(), 1)
	if !chat.SetupDone || chat.AddressLabel == "" {
		t.Errorf("the old address must stay until the new one is confirmed: %+v", chat)
	}
}

// Regression: a bin collected only on the 4th pickup day must still show up in "next pickups"
// and on the confirm screen (the paper bin was missing for a real address).
func TestNextPerBinListsEveryBin(t *testing.T) {
	rows := []store.ChatPickup{
		{Day: "2030-01-15", TypeBit: waste.Packaging.Bit()},
		{Day: "2030-01-16", TypeBit: waste.Residual.Bit()},
		{Day: "2030-01-19", TypeBit: waste.Bio.Bit()},
		{Day: "2030-01-21", TypeBit: waste.Paper.Bit()},
		{Day: "2030-01-22", TypeBit: waste.Residual.Bit()}, // second residual: not needed
	}
	days := nextPerBin(rows)
	if len(days) != 4 || days[3].Date != "2030-01-21" || days[3].Items[0].Type != waste.Paper {
		t.Fatalf("days = %+v, want 4 days ending with paper on the 21st", days)
	}
}
