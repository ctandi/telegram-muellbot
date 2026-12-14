package bot

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ctandi/telegram-muellbot/internal/coverage"
	"github.com/ctandi/telegram-muellbot/internal/provider"
	"github.com/ctandi/telegram-muellbot/internal/streets"
	"github.com/ctandi/telegram-muellbot/internal/waste"
)

// Tests for the "several services" part of the setup (PLAN.md §3.6): Braunschweig's blue bin
// is emptied by ALBA or by Cederbaum, the other bins only by ALBA.

// fakeSvc is a provider that either knows the test address or not, and returns fixed dates.
type fakeSvc struct {
	id       string
	knows    bool
	pickups  []provider.Pickup
	resolves int
}

func (f *fakeSvc) ID() string                { return f.id }
func (f *fakeSvc) DisplayName(string) string { return f.id }
func (f *fakeSvc) Resolve(_ context.Context, _ coverage.Area, a provider.NormalizedAddress) ([]provider.Address, error) {
	f.resolves++
	if !f.knows {
		return nil, nil
	}
	return []provider.Address{{Provider: f.id, Key: f.id + ":altstadtmarkt7", Label: a.Street + " " + a.HouseNumber + a.Suffix, City: "Braunschweig"}}, nil
}
func (f *fakeSvc) NextStep(_ context.Context, _ coverage.Area, addr provider.Address, _ []provider.Answer) (provider.Step, provider.Address, error) {
	return provider.Step{Kind: provider.StepDone}, addr, nil
}
func (f *fakeSvc) SearchStreets(context.Context, coverage.Area, string) ([]string, error) {
	return []string{"Altstadtmarkt"}, nil
}
func (f *fakeSvc) Fetch(context.Context, provider.Address) ([]provider.Pickup, error) {
	return f.pickups, nil
}

// bsStreets knows one street in Braunschweig.
type bsStreets struct{ fakeStreets }

func (bsStreets) Match(zip string, _ []string, input string) streets.Result {
	if strings.EqualFold(input, "Rathausmarkt 5") {
		c := streets.Candidate{Name: "Rathausmarkt", ZIP: "20095", Municipality: "Hamburg"}
		return streets.Result{Kind: streets.Exact, Candidates: []streets.Candidate{c}, Street: "Rathausmarkt", Number: "5"}
	}
	if strings.EqualFold(input, "Altstadtmarkt 7") {
		c := streets.Candidate{Name: "Altstadtmarkt", ZIP: "38100", Municipality: "Braunschweig"}
		return streets.Result{Kind: streets.Exact, Candidates: []streets.Candidate{c}, Street: "Altstadtmarkt", Number: "7"}
	}
	return streets.Result{Kind: streets.None}
}

func braunschweigArea() coverage.Area {
	alba := coverage.Option{Operator: "ALBA", Source: "alba_bs", Hint: "Aufkleber „ALBA“"}
	ced := coverage.Option{Operator: "Cederbaum", Source: "cederbaum_bs", Hint: "Aufkleber „Cederbaum“"}
	return coverage.Area{
		ID: "braunschweig", Name: "Braunschweig", RegionalKeys: []string{"03101000"}, ZIPs: []string{"38100"},
		Bins: []coverage.Bin{
			{Type: waste.Residual, Options: []coverage.Option{alba}},
			{Type: waste.Bio, Options: []coverage.Option{alba}},
			{Type: waste.Paper, Options: []coverage.Option{alba, ced}},
			{Type: waste.Packaging, Options: []coverage.Option{alba}},
		},
	}
}

// albaDates are ALBA's dates; withPaper says whether ALBA lists the blue bin for this address.
func albaDates(withPaper bool) []provider.Pickup {
	p := []provider.Pickup{
		{Day: "2030-01-15", Type: waste.Residual, RawLabel: "Restabfall"},
		{Day: "2030-01-16", Type: waste.Bio, RawLabel: "Bioabfall"},
		{Day: "2030-01-17", Type: waste.Packaging, RawLabel: "Gelber Sack"},
	}
	if withPaper {
		p = append(p, provider.Pickup{Day: "2030-01-22", Type: waste.Paper, RawLabel: "Papier"})
	}
	return p
}

func cederbaumDates() []provider.Pickup {
	return []provider.Pickup{{Day: "2030-01-18", Type: waste.Paper, RawLabel: "Blaue Tonne"}}
}

// bsRig is a rig with Braunschweig and the two fake services. The clock stands at Monday 2030-01-14.
func bsRig(t *testing.T, alba, ced *fakeSvc) *rig {
	t.Helper()
	loc, _ := time.LoadLocation("Europe/Berlin")
	return newRigOpts(t, func(o *Options) {
		cov := newFakeCov()
		cov.areas = append(cov.areas, braunschweigArea())
		o.Coverage = cov
		o.Streets = bsStreets{}
		o.Providers = map[string]provider.Provider{"alba_bs": alba, "cederbaum_bs": ced}
		o.Clock = func() time.Time { return time.Date(2030, 1, 14, 10, 0, 0, 0, loc) }
	})
}

// startBS goes to the service question for the blue bin.
func startBS(t *testing.T, r *rig) {
	t.Helper()
	r.say(t, 1, priv, "de", "/start")
	r.press(t, 1, priv, "wiz:start")
	r.say(t, 1, priv, "de", "38100")
	r.expectEdit(t, "bins", "Welche Tonnen")
	r.press(t, 1, priv, "wiz:binsdone")
	r.expectEdit(t, "service question", "Wer leert deine Tonne", "ALBA", "Cederbaum", "Aufkleber „Cederbaum“", "wiz:svc:0", "wiz:svc:1", "wiz:svc:both", "wiz:svc:unk")
}

func finish(t *testing.T, r *rig) {
	t.Helper()
	r.press(t, 1, priv, "wiz:ok")
	r.press(t, 1, priv, "wiz:remdone")
	r.expectEdit(t, "done", "Fertig")
}

func TestServiceAlbaOnlyAsksAlba(t *testing.T) {
	alba, ced := &fakeSvc{id: "alba_bs", knows: true, pickups: albaDates(true)}, &fakeSvc{id: "cederbaum_bs", knows: true, pickups: cederbaumDates()}
	r := bsRig(t, alba, ced)
	startBS(t, r)
	r.press(t, 1, priv, "wiz:svc:0")
	r.expectEdit(t, "ask address", "Braunschweig", "38100")
	r.say(t, 1, priv, "de", "Altstadtmarkt 7")
	r.expectEdit(t, "confirm", "Altstadtmarkt 7", "Papier", "Stimmt das?")
	if ced.resolves != 0 {
		t.Errorf("Cederbaum was asked %d times although the household has ALBA", ced.resolves)
	}
	if strings.Contains(r.lastEdit(t).form["text"], "Cederbaum") {
		t.Error("the confirm screen should not mention Cederbaum")
	}
	finish(t, r)
	rows, err := r.st.ChatSources(context.Background(), 1)
	if err != nil || len(rows) != 1 || rows[0].AddressKey != "alba_bs:altstadtmarkt7" || rows[0].Unsure || rows[0].Both {
		t.Fatalf("chat sources = %+v (%v)", rows, err)
	}
}

func TestServiceCederbaumTakesOnlyTheBlueBin(t *testing.T) {
	alba, ced := &fakeSvc{id: "alba_bs", knows: true, pickups: albaDates(true)}, &fakeSvc{id: "cederbaum_bs", knows: true, pickups: cederbaumDates()}
	r := bsRig(t, alba, ced)
	startBS(t, r)
	r.press(t, 1, priv, "wiz:svc:1")
	r.say(t, 1, priv, "de", "Altstadtmarkt 7")
	// ALBA still empties the other bins, so both are asked; only the blue bin comes from Cederbaum.
	r.expectEdit(t, "confirm", "Altstadtmarkt 7", "Restmüll", "Fr, 18.01.", "Papier")
	if strings.Contains(r.lastEdit(t).form["text"], "22.01.") {
		t.Error("ALBA's paper date must not be shown when the household has Cederbaum")
	}
	finish(t, r)
	rows, _ := r.st.ChatSources(context.Background(), 1)
	if len(rows) != 2 {
		t.Fatalf("chat sources = %+v, want ALBA and Cederbaum", rows)
	}
	for _, row := range rows {
		isCed := strings.HasPrefix(row.AddressKey, "cederbaum_bs:")
		if isCed && row.TypesMask != waste.Paper.Bit() {
			t.Errorf("Cederbaum mask = %d, want only paper", row.TypesMask)
		}
		if !isCed && row.TypesMask&waste.Paper.Bit() != 0 {
			t.Errorf("ALBA mask = %d must not contain paper", row.TypesMask)
		}
	}
	r.say(t, 1, priv, "de", "/next")
	got := r.lastSent(t).form["text"]
	if !strings.Contains(got, "Papier") || strings.Contains(got, "ALBA") || strings.Contains(got, "Cederbaum") {
		t.Errorf("/next should show paper without naming services:\n%s", got)
	}
}

func TestServiceUnknownFindsTheOnlyServiceWithDates(t *testing.T) {
	// ALBA has no blue-bin dates for this address, Cederbaum has: "Weiß nicht" settles it alone.
	alba, ced := &fakeSvc{id: "alba_bs", knows: true, pickups: albaDates(false)}, &fakeSvc{id: "cederbaum_bs", knows: true, pickups: cederbaumDates()}
	r := bsRig(t, alba, ced)
	startBS(t, r)
	r.press(t, 1, priv, "wiz:svc:unk")
	r.say(t, 1, priv, "de", "Altstadtmarkt 7")
	r.expectEdit(t, "confirm", "Papier", "Cederbaum", "Stimmt das?")
	if strings.Contains(r.lastEdit(t).form["reply_markup"], "wiz:pick:") {
		t.Error("no second question needed when only one service has dates")
	}
	finish(t, r)
}

func TestServiceUnknownWithTwoCandidatesAsksAgain(t *testing.T) {
	alba, ced := &fakeSvc{id: "alba_bs", knows: true, pickups: albaDates(true)}, &fakeSvc{id: "cederbaum_bs", knows: true, pickups: cederbaumDates()}
	r := bsRig(t, alba, ced)
	startBS(t, r)
	r.press(t, 1, priv, "wiz:svc:unk")
	r.say(t, 1, priv, "de", "Altstadtmarkt 7")
	// Both have dates: the second question shows them side by side.
	r.expectEdit(t, "settle", "ALBA", "Di, 22.01.", "Cederbaum", "Fr, 18.01.", "wiz:pick:0", "wiz:pick:1", "wiz:pick:both", "wiz:pick:unk")
	r.press(t, 1, priv, "wiz:pick:1") // Cederbaum
	r.expectEdit(t, "confirm", "Cederbaum", "Stimmt das?")
	if strings.Contains(r.lastEdit(t).form["text"], "22.01.") {
		t.Error("ALBA's blue-bin date should be gone after choosing Cederbaum")
	}
	finish(t, r)
	if n := r.unclear(t); n != 0 {
		t.Errorf("unclear mask = %d, want 0 after choosing a service", n)
	}
}

func TestServiceStillUnknownKeepsBothAndNamesTheOperator(t *testing.T) {
	alba, ced := &fakeSvc{id: "alba_bs", knows: true, pickups: albaDates(true)}, &fakeSvc{id: "cederbaum_bs", knows: true, pickups: cederbaumDates()}
	r := bsRig(t, alba, ced)
	startBS(t, r)
	r.press(t, 1, priv, "wiz:svc:unk")
	r.say(t, 1, priv, "de", "Altstadtmarkt 7")
	r.press(t, 1, priv, "wiz:pick:unk")
	r.expectEdit(t, "confirm", "Stimmt das?", "für beide Entsorger")
	finish(t, r)

	if n := r.unclear(t); n&waste.Paper.Bit() == 0 {
		t.Errorf("unclear mask = %d, the blue bin should be marked unclear", n)
	}
	r.say(t, 1, priv, "de", "/next")
	got := r.lastSent(t).form["text"]
	if !strings.Contains(got, "Papier (ALBA)") && !strings.Contains(got, "Papier (Cederbaum)") {
		t.Errorf("the paper lines should name their service:\n%s", got)
	}
	// The bins screen tells the household that this is still unclear.
	r.press(t, 1, priv, "m:bins")
	r.expectEdit(t, "bins", "Entsorger unklar")
}

func TestServiceBothKeepsBothSources(t *testing.T) {
	alba, ced := &fakeSvc{id: "alba_bs", knows: true, pickups: albaDates(true)}, &fakeSvc{id: "cederbaum_bs", knows: true, pickups: cederbaumDates()}
	r := bsRig(t, alba, ced)
	startBS(t, r)
	r.press(t, 1, priv, "wiz:svc:both")
	r.say(t, 1, priv, "de", "Altstadtmarkt 7")
	r.expectEdit(t, "confirm", "Stimmt das?", "18.01.", "für beide Entsorger")
	finish(t, r)
	r.say(t, 1, priv, "de", "/next")
	got := r.lastSent(t).form["text"]
	// /next shows the next date of every bin; here that is Cederbaum's.
	if !strings.Contains(got, "Papier (Cederbaum)") {
		t.Errorf("with both services the paper lines should name theirs:\n%s", got)
	}
	if n := r.unclear(t); n != 0 {
		t.Errorf("'both' is not unclear, mask = %d", n)
	}
}

func TestServiceUnknownAndNobodyKnowsTheAddressForTheBin(t *testing.T) {
	// Neither service lists a blue bin: the bin is dropped and the user is told.
	alba, ced := &fakeSvc{id: "alba_bs", knows: true, pickups: albaDates(false)}, &fakeSvc{id: "cederbaum_bs", knows: false}
	r := bsRig(t, alba, ced)
	startBS(t, r)
	r.press(t, 1, priv, "wiz:svc:unk")
	r.say(t, 1, priv, "de", "Altstadtmarkt 7")
	r.expectEdit(t, "confirm", "Restmüll", "Stimmt das?")
	text := r.lastEdit(t).form["text"]
	if !strings.Contains(text, "diese Tonne lasse ich aus") {
		t.Errorf("the blue bin should be reported as not found:\n%s", text)
	}
	finish(t, r)
	r.say(t, 1, priv, "de", "/next")
	if strings.Contains(r.lastSent(t).form["text"], "Papier") {
		t.Error("the dropped bin must not appear in /next")
	}
}

func TestServiceQuestionIsSkippedWhenTheBinIsOff(t *testing.T) {
	alba, ced := &fakeSvc{id: "alba_bs", knows: true, pickups: albaDates(true)}, &fakeSvc{id: "cederbaum_bs", knows: true, pickups: cederbaumDates()}
	r := bsRig(t, alba, ced)
	r.say(t, 1, priv, "de", "/start")
	r.press(t, 1, priv, "wiz:start")
	r.say(t, 1, priv, "de", "38100")
	r.press(t, 1, priv, "wiz:bin:paper") // no blue bin
	r.press(t, 1, priv, "wiz:binsdone")
	r.expectEdit(t, "ask address", "Braunschweig", "38100")
	r.say(t, 1, priv, "de", "Altstadtmarkt 7")
	if ced.resolves != 0 {
		t.Error("Cederbaum must not be asked without a blue bin")
	}
}

func TestSwitchingAnUnsetBinOnStartsTheSetup(t *testing.T) {
	alba, ced := &fakeSvc{id: "alba_bs", knows: true, pickups: albaDates(true)}, &fakeSvc{id: "cederbaum_bs", knows: true, pickups: cederbaumDates()}
	r := bsRig(t, alba, ced)
	r.say(t, 1, priv, "de", "/start")
	r.press(t, 1, priv, "wiz:start")
	r.say(t, 1, priv, "de", "38100")
	r.press(t, 1, priv, "wiz:bin:paper")
	r.press(t, 1, priv, "wiz:binsdone")
	r.say(t, 1, priv, "de", "Altstadtmarkt 7")
	finish(t, r)

	// The blue bin was left out. Switching it on later needs the service question first.
	r.press(t, 1, priv, "m:bins")
	r.press(t, 1, priv, "m:bin:paper")
	answers := r.tg.callsOf("answerCallbackQuery")
	if last := answers[len(answers)-1]; last.form["text"] == "" {
		t.Error("expected a toast that says the blue bin needs its setup")
	}
	r.expectEdit(t, "setup starts", "Postleitzahl")
}

// unclear is the bins of chat 1 whose service the household does not know.
func (r *rig) unclear(t *testing.T) int {
	t.Helper()
	return r.bot.unclearMask(context.Background(), 1)
}

// Hamburg has one service for every bin: no service question, the setup is the same as in Hannover.
func TestHamburgSetupHasNoServiceQuestion(t *testing.T) {
	srh := &fakeSvc{id: "srh", knows: true, pickups: albaDates(true)}
	loc, _ := time.LoadLocation("Europe/Berlin")
	r := newRigOpts(t, func(o *Options) {
		cov := newFakeCov()
		srhOpt := []coverage.Option{{Operator: "Stadtreinigung Hamburg", Source: "srh"}}
		cov.areas = append(cov.areas, coverage.Area{
			ID: "hamburg", Name: "Hamburg", RegionalKeys: []string{"02000000"}, ZIPs: []string{"20095"},
			Bins: []coverage.Bin{
				{Type: waste.Residual, Options: srhOpt}, {Type: waste.Bio, Options: srhOpt},
				{Type: waste.Paper, Options: srhOpt}, {Type: waste.Packaging, Options: srhOpt},
			},
		})
		o.Coverage = cov
		o.Streets = bsStreets{}
		o.Providers = map[string]provider.Provider{"srh": srh}
		o.Clock = func() time.Time { return time.Date(2030, 1, 14, 10, 0, 0, 0, loc) }
	})
	r.say(t, 1, priv, "de", "/start")
	r.press(t, 1, priv, "wiz:start")
	r.say(t, 1, priv, "de", "20095")
	r.expectEdit(t, "bins", "Welche Tonnen")
	r.press(t, 1, priv, "wiz:binsdone")
	r.expectEdit(t, "ask address", "Hamburg", "20095")
	r.say(t, 1, priv, "de", "Rathausmarkt 5")
	r.expectEdit(t, "confirm", "Rathausmarkt 5", "Restmüll", "Papier", "Stimmt das?")
	finish(t, r)
	r.say(t, 1, priv, "de", "/next")
	got := r.lastSent(t).form["text"]
	if !strings.Contains(got, "Restmüll") || strings.Contains(got, "Stadtreinigung") {
		t.Errorf("/next:\n%s", got)
	}
}

// The status page counts how street input was resolved. Only counters: nothing typed is stored.
func TestStreetInputIsCountedWithoutStoringTheText(t *testing.T) {
	r, _ := newWizardRig(t)
	r.say(t, 1, priv, "de", "/start")
	r.press(t, 1, priv, "wiz:start")
	r.say(t, 1, priv, "de", "30159")
	r.press(t, 1, priv, "wiz:binsdone")
	r.say(t, 1, priv, "de", "Trampplatz 2") // typo: suggestions
	r.press(t, 1, priv, "wiz:retype")
	r.say(t, 1, priv, "de", "Nirgendwo 1") // not in the index
	r.press(t, 1, priv, "wiz:search")      // provider list fallback
	r.press(t, 1, priv, "wiz:retype")
	r.say(t, 1, priv, "de", "Trammplatz 2") // exact

	ctx := context.Background()
	for key, want := range map[string]int{"street_suggest": 1, "street_none": 1, "street_provider": 1, "street_exact": 1} {
		if got, _ := r.st.Stat(ctx, "2030-01-14", key); got != want {
			t.Errorf("%s = %d, want %d", key, got, want)
		}
	}
	rows, err := r.st.R.Query("SELECT key FROM stats_daily")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		rows.Scan(&k)
		if strings.Contains(strings.ToLower(k), "tramm") || strings.Contains(strings.ToLower(k), "nirgend") {
			t.Errorf("a counter key contains typed text: %q", k)
		}
	}
}
