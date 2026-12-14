package bot

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ctandi/telegram-muellbot/internal/bot/screens"
	"github.com/ctandi/telegram-muellbot/internal/coverage"
	"github.com/ctandi/telegram-muellbot/internal/provider"
	"github.com/ctandi/telegram-muellbot/internal/store"
	"github.com/ctandi/telegram-muellbot/internal/streets"
	"github.com/ctandi/telegram-muellbot/internal/waste"
)

// The steps of the setup wizard (PLAN.md §4.2). The step is stored in the session, so a
// typed answer or a button press is always interpreted in the right context.
const (
	stepZip       = "zip"
	stepZipNoArea = "zipunknown" // postcode not covered: waiting for "request city" or another postcode
	stepArea      = "area"
	stepBins      = "bins"
	stepService   = "svc"    // who empties a bin that has several services (PLAN.md §3.6)
	stepSettle    = "settle" // which service has the right dates, after "Weiß nicht"
	stepAddr      = "addr"
	stepNumber    = "number"
	stepSuggest   = "suggest"
	stepPSuggest  = "psuggest"
	stepCand      = "cand"
	stepOpt       = "opt"
	stepConfirm   = "confirm"
	stepRemind    = "remind" // setup step 7: reminder presets
	stepError     = "error"
)

// providerTimeout bounds every network step while a user waits.
const providerTimeout = 40 * time.Second

// sugItem is one street suggestion. Long values live here, in the session, so the buttons
// only carry an index (callback data is limited to 64 bytes).
type sugItem struct {
	Name string `json:"n"`
	ZIP  string `json:"z"`
	Muni string `json:"m"`
}

// source is one data provider needed for the selected bins, with the bins it provides.
type source struct {
	Provider string `json:"p"`
	Mask     int    `json:"m"`
	// Maybe are the bins in Mask that were asked only because the household said "Weiß nicht": if
	// that service doesn't know the address, it is dropped without a question (PLAN.md §3.6).
	Maybe int `json:"q,omitempty"`
}

// resolved is one schedule found for the household.
type resolved struct {
	Key    string `json:"k"`
	Prov   string `json:"p"`
	Mask   int    `json:"m"`           // the bins this schedule will provide
	Types  int    `json:"t"`           // the bins it really has dates for
	Both   bool   `json:"b,omitempty"` // "Beide"
	Unsure bool   `json:"u,omitempty"` // "Weiß nicht"
}

// noteItem is one line for the confirm screen (see screens.Note); the bin is stored by key.
type noteItem struct {
	Kind string `json:"k"`
	Bin  string `json:"b"`
	Op   string `json:"o,omitempty"`
}

// wizState is everything the setup wizard remembers between taps (table wizard_sessions).
type wizState struct {
	ZIP     string   `json:"zip,omitempty"`
	AreaIDs []string `json:"areas,omitempty"` // when one postcode belongs to several areas
	AreaID  string   `json:"area,omitempty"`
	Mask    int      `json:"mask,omitempty"` // bins the user wants

	// The confirmed street. It comes from the street index and is what the providers get.
	Street string `json:"street,omitempty"`
	Number string `json:"nr,omitempty"`
	Suffix string `json:"sfx,omitempty"`
	StZIP  string `json:"szip,omitempty"`
	Muni   string `json:"muni,omitempty"`
	Typed  string `json:"typed,omitempty"` // the street part as typed: only needed for "search anyway"; lives at most 30 minutes

	Sugs    []sugItem          `json:"sugs,omitempty"`
	PSugs   []string           `json:"psugs,omitempty"`
	Cands   []provider.Address `json:"cands,omitempty"`
	Addr    *provider.Address  `json:"addr,omitempty"`
	Answers []provider.Answer  `json:"answers,omitempty"`
	Options []provider.Option  `json:"opts,omitempty"`
	StepID  string             `json:"stepid,omitempty"`
	Page    int                `json:"page,omitempty"`

	Sources  []source   `json:"srcs,omitempty"`
	SrcIdx   int        `json:"si,omitempty"`
	Resolved []resolved `json:"res,omitempty"`

	Presets []bool `json:"presets,omitempty"` // setup step 7: which reminder presets are on

	// Bins with several services (PLAN.md §3.6). Svc holds the answer per bin key: an option index
	// ("0", "1"), "both" or "?" (Weiß nicht). SvcQ are the bins still to ask. After the lookups,
	// Settle are the bins that need the second question and SettleP the services found for the
	// one being asked.
	Svc     map[string]string `json:"svc,omitempty"`
	SvcQ    []string          `json:"svcq,omitempty"`
	Settle  []string          `json:"settle,omitempty"`
	SettleP []string          `json:"settlep,omitempty"`
	Notes   []noteItem        `json:"notes,omitempty"`

	PromptMsg int `json:"prompt,omitempty"` // the ForceReply message to delete after the answer
}

// ---- starting and leaving -------------------------------------------------

// startSetup begins (or restarts) the wizard in message msgID. If msgID is 0, a new message is sent.
func (b *Bot) startSetup(ctx context.Context, s src, msgID int) {
	if !b.setupAllowed(s.chatID) {
		if msgID == 0 {
			b.sendScreen(ctx, s.chatID, screens.RateLimited(s.lang))
		} else {
			b.edit(ctx, s.chatID, msgID, screens.RateLimited(s.lang))
		}
		return
	}
	scr := screens.AskZIP(s.lang, false)
	if msgID == 0 {
		msgID = b.sendScreen(ctx, s.chatID, scr)
	} else {
		b.edit(ctx, s.chatID, msgID, scr)
	}
	if msgID == 0 {
		return
	}
	st := &wizState{PromptMsg: b.sendPrompt(ctx, s, "zip")}
	b.save(ctx, s, msgID, flowSetup, stepZip, st)
}

func (b *Bot) save(ctx context.Context, s src, msgID int, flow, step string, st *wizState) {
	if err := b.putSession(ctx, s, msgID, flow, step, st); err != nil {
		b.log.Error("cannot save wizard session", "err", err)
	}
}

// cancelFlow ends any flow and goes back to the start screen or the menu.
func (b *Bot) cancelFlow(ctx context.Context, s src, msgID int, st *wizState) {
	b.deleteMsg(ctx, s.chatID, st.PromptMsg)
	if err := b.store.DeleteSession(ctx, s.chatID, int64(msgID)); err != nil {
		b.log.Warn("cannot delete session", "err", err)
	}
	chat, ok, err := b.store.GetChat(ctx, s.chatID)
	if err == nil && ok && chat.SetupDone {
		b.edit(ctx, s.chatID, msgID, b.homeScreen(ctx, chat))
		return
	}
	b.edit(ctx, s.chatID, msgID, screens.Welcome(s.lang, s.private))
}

// ---- typed answers ---------------------------------------------------------

var numberRe = regexp.MustCompile(`^\s*(\d{1,4})\s*([A-Za-z])?\s*$`)

// onSetupText handles what the user typed while the wizard waits for text.
func (b *Bot) onSetupText(ctx context.Context, s src, ss store.Session, text string) {
	var st wizState
	if err := loadState(ss, &st); err != nil {
		b.log.Error("broken wizard session", "err", err)
		return
	}
	msgID := int(ss.MessageID)
	// Tidy up: remove the user's answer (private chats only: the bot may delete there)
	// and our "reply here" prompt. The main wizard message is edited from here on.
	b.deleteMsg(ctx, s.chatID, s.msgID)

	switch ss.Step {
	case stepZip:
		zip := strings.TrimSpace(text)
		if len(zip) != 5 || strings.Trim(zip, "0123456789") != "" {
			b.edit(ctx, s.chatID, msgID, screens.AskZIP(s.lang, true))
			return // the prompt stays open: the user can simply answer again
		}
		b.deleteMsg(ctx, s.chatID, st.PromptMsg)
		st.PromptMsg = 0
		b.afterZip(ctx, s, msgID, &st, zip)
	case stepAddr:
		b.deleteMsg(ctx, s.chatID, st.PromptMsg)
		st.PromptMsg = 0
		b.afterAddressText(ctx, s, msgID, &st, text)
	case stepNumber:
		m := numberRe.FindStringSubmatch(text)
		if m == nil {
			b.edit(ctx, s.chatID, msgID, screens.AskNumber(s.lang, st.Street))
			return
		}
		b.deleteMsg(ctx, s.chatID, st.PromptMsg)
		st.PromptMsg = 0
		st.Number, st.Suffix = m[1], strings.ToLower(m[2])
		b.resolveAll(ctx, s, msgID, &st)
	}
}

func (b *Bot) area(st *wizState) (coverage.Area, bool) { return b.cov.ByID(st.AreaID) }

// afterZip decides what happens once a valid postcode is known.
func (b *Bot) afterZip(ctx context.Context, s src, msgID int, st *wizState, zip string) {
	st.ZIP = zip
	areas := b.cov.ByZIP(zip)
	switch len(areas) {
	case 0:
		b.save(ctx, s, msgID, flowSetup, stepZipNoArea, st)
		b.edit(ctx, s.chatID, msgID, screens.ZIPUnknown(s.lang, zip))
	case 1:
		st.AreaID = areas[0].ID
		b.showBins(ctx, s, msgID, st)
	default:
		st.AreaIDs = nil
		names := make([]string, 0, len(areas))
		for _, a := range areas {
			st.AreaIDs = append(st.AreaIDs, a.ID)
			names = append(names, a.Name)
		}
		b.save(ctx, s, msgID, flowSetup, stepArea, st)
		b.edit(ctx, s.chatID, msgID, screens.PickArea(s.lang, zip, names))
	}
}

// binChoices lists the bins of the area with their toggle state. The operator is shown
// when somebody else than the data source empties the bin (e.g. Remondis in the Umland).
func binChoices(area coverage.Area, mask, unclear int) []screens.BinChoice {
	out := make([]screens.BinChoice, 0, len(area.Bins))
	for _, bin := range area.Bins {
		c := screens.BinChoice{Type: bin.Type, On: mask&bin.Type.Bit() != 0, Unclear: unclear&bin.Type.Bit() != 0}
		// Name the operator only when it is not simply the service the dates come from
		// (aha's calendar for Remondis's yellow bin), otherwise every line would repeat the obvious.
		if len(bin.Options) == 1 && !strings.EqualFold(bin.Options[0].Operator, screens.OperatorName(bin.Options[0].Source)) {
			c.Operator = bin.Options[0].Operator
		}
		out = append(out, c)
	}
	return out
}

func areaMask(area coverage.Area) int {
	m := 0
	for _, bin := range area.Bins {
		m |= bin.Type.Bit()
	}
	return m
}

func (b *Bot) showBins(ctx context.Context, s src, msgID int, st *wizState) {
	area, ok := b.area(st)
	if !ok {
		b.log.Error("unknown area in wizard session")
		return
	}
	if st.Mask == 0 {
		st.Mask = areaMask(area) // all bins on by default
	}
	b.save(ctx, s, msgID, flowSetup, stepBins, st)
	b.edit(ctx, s.chatID, msgID, screens.PickBins(s.lang, binChoices(area, st.Mask, 0)))
}

func (b *Bot) askAddress(ctx context.Context, s src, msgID int, st *wizState) {
	area, ok := b.area(st)
	if !ok {
		return
	}
	st.PromptMsg = b.sendPrompt(ctx, s, "address")
	b.save(ctx, s, msgID, flowSetup, stepAddr, st)
	scr := screens.AskAddress(s.lang, area.Name, st.ZIP)
	if !s.private {
		scr = screens.WithGroupNote(s.lang, scr) // everybody in a group can read the address
	}
	b.edit(ctx, s.chatID, msgID, scr)
}

// afterAddressText checks what the user typed against the street index (PLAN.md §3.9).
// Nothing typed is logged or sent anywhere: only a confirmed street goes to a city website.
func (b *Bot) afterAddressText(ctx context.Context, s src, msgID int, st *wizState, text string) {
	area, ok := b.area(st)
	if !ok {
		return
	}
	if !b.allowAddress(s.chatID) {
		b.edit(ctx, s.chatID, msgID, screens.RateLimited(s.lang))
		return
	}
	res := b.streets.Match(st.ZIP, area.RegionalKeys, text)
	st.Typed = res.Street
	st.Number, st.Suffix = res.Number, strings.ToLower(res.Suffix)
	switch res.Kind {
	case streets.Exact:
		b.countToday(ctx, "street_exact")
		c := res.Candidates[0]
		b.confirmStreet(ctx, s, msgID, st, c.Name, c.ZIP, c.Municipality)
	case streets.Suggest:
		b.countToday(ctx, "street_suggest")
		st.Sugs = st.Sugs[:0]
		labels := make([]string, 0, len(res.Candidates))
		for _, c := range res.Candidates {
			st.Sugs = append(st.Sugs, sugItem{Name: c.Name, ZIP: c.ZIP, Muni: c.Municipality})
			labels = append(labels, suggestionLabel(c, st, st.ZIP))
		}
		b.save(ctx, s, msgID, flowSetup, stepSuggest, st)
		b.edit(ctx, s.chatID, msgID, screens.Suggest(s.lang, labels, false))
	default:
		b.countToday(ctx, "street_none")
		b.save(ctx, s, msgID, flowSetup, stepSuggest, st)
		b.edit(ctx, s.chatID, msgID, screens.StreetNotFound(s.lang, st.ZIP))
	}
}

// suggestionLabel is "Lister Meile 20" or, for a street of a neighbouring postcode, "Lister Meile 20 (30163)".
func suggestionLabel(c streets.Candidate, st *wizState, enteredZIP string) string {
	l := c.Name
	if st.Number != "" {
		l += " " + st.Number + st.Suffix
	}
	if c.ZIP != "" && c.ZIP != enteredZIP {
		l += " (" + c.ZIP + ")"
	}
	return l
}

// confirmStreet fixes the street. Without a house number the bot asks for it, otherwise
// it goes on to ask the providers.
func (b *Bot) confirmStreet(ctx context.Context, s src, msgID int, st *wizState, name, zip, muni string) {
	st.Street, st.StZIP, st.Muni = name, zip, muni
	if st.StZIP == "" {
		st.StZIP = st.ZIP
	}
	if st.Number == "" {
		st.PromptMsg = b.sendPrompt(ctx, s, "number")
		b.save(ctx, s, msgID, flowSetup, stepNumber, st)
		b.edit(ctx, s.chatID, msgID, screens.AskNumber(s.lang, name))
		return
	}
	b.resolveAll(ctx, s, msgID, st)
}

// ---- asking the providers --------------------------------------------------

// choiceBins lists the bins of the area that more than one service can empty, and the household
// wants (PLAN.md §3.6).
func choiceBins(area coverage.Area, mask int) []coverage.Bin {
	var out []coverage.Bin
	for _, bin := range area.Bins {
		if len(bin.Options) > 1 && mask&bin.Type.Bit() != 0 {
			out = append(out, bin)
		}
	}
	return out
}

// choiceMaskOf is the mask of all bins of the area that have a service choice, wanted or not.
// Pickup lines of these bins name the service when the household has both or doesn't know.
func choiceMaskOf(area coverage.Area) int {
	m := 0
	for _, bin := range area.Bins {
		if len(bin.Options) > 1 {
			m |= bin.Type.Bit()
		}
	}
	return m
}

// ChoiceMask is choiceMaskOf by area ID (for the scheduler, which only knows the ID).
func ChoiceMask(reg Coverage) func(areaID string) int {
	return func(areaID string) int {
		if area, ok := reg.ByID(areaID); ok {
			return choiceMaskOf(area)
		}
		return 0
	}
}

// sourcesFor lists the distinct data providers needed, with the bins each one provides.
//
// Bins with a single service are always included, wanted or not: the chat's own bin list filters
// what is sent, so switching a bin on later in the menu works without a new setup. A bin with
// several services is included only if the household wants it, and then according to its answer
// (svc): one service, both, or "Weiß nicht" = all of them, marked Maybe.
func sourcesFor(area coverage.Area, mask int, svc map[string]string) []source {
	var out []source
	idx := map[string]int{}
	add := func(provider string, bit int, maybe bool) {
		i, ok := idx[provider]
		if !ok {
			i = len(out)
			idx[provider] = i
			out = append(out, source{Provider: provider})
		}
		out[i].Mask |= bit
		if maybe {
			out[i].Maybe |= bit
		}
	}
	for _, bin := range area.Bins {
		bit := bin.Type.Bit()
		switch {
		case len(bin.Options) == 0:
		case len(bin.Options) == 1:
			add(bin.Options[0].Source, bit, false)
		case mask&bit != 0:
			v := svc[bin.Type.Key()]
			if i, err := strconv.Atoi(v); err == nil && i >= 0 && i < len(bin.Options) {
				add(bin.Options[i].Source, bit, false)
				continue
			}
			for _, o := range bin.Options {
				add(o.Source, bit, v != "both")
			}
		}
	}
	return out
}

// resolveAll starts asking the providers, one after the other.
func (b *Bot) resolveAll(ctx context.Context, s src, msgID int, st *wizState) {
	area, ok := b.area(st)
	if !ok {
		return
	}
	st.Sources = sourcesFor(area, st.Mask, st.Svc)
	st.SrcIdx, st.Resolved, st.Addr, st.Answers, st.Cands = 0, nil, nil, nil, nil
	b.resolveSource(ctx, s, msgID, st)
}

// onlyMaybe is true when every bin of the source was asked only because of "Weiß nicht".
func (s source) onlyMaybe() bool { return s.Mask != 0 && s.Mask&^s.Maybe == 0 }

// skipSource goes on with the next service without telling the user.
func (b *Bot) skipSource(ctx context.Context, s src, msgID int, st *wizState) {
	st.SrcIdx++
	st.Addr, st.Answers, st.Cands, st.Options = nil, nil, nil, nil
	b.resolveSource(ctx, s, msgID, st)
}

func (b *Bot) fail(ctx context.Context, s src, msgID int, st *wizState, err error) {
	// The error text may contain URLs but never the user's input; still, log the class only.
	b.log.Warn("provider step failed", "err", errClass(err))
	b.save(ctx, s, msgID, flowSetup, stepError, st)
	b.edit(ctx, s.chatID, msgID, screens.SetupError(s.lang))
}

func errClass(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, provider.ErrNotFound):
		return "not found"
	}
	return "error"
}

// resolveSource handles the provider at st.SrcIdx: find the address, ask the follow-up
// questions, fetch the dates. When all providers are done it shows the confirm screen.
func (b *Bot) resolveSource(ctx context.Context, s src, msgID int, st *wizState) {
	if st.SrcIdx >= len(st.Sources) {
		b.afterLookups(ctx, s, msgID, st)
		return
	}
	area, ok := b.area(st)
	if !ok {
		return
	}
	src := st.Sources[st.SrcIdx]
	p, ok := b.providers[src.Provider]
	if !ok {
		b.fail(ctx, s, msgID, st, fmt.Errorf("provider %q is not available", src.Provider))
		return
	}
	if !b.allowLookup(s.chatID) {
		b.edit(ctx, s.chatID, msgID, screens.RateLimited(s.lang))
		return
	}
	b.edit(ctx, s.chatID, msgID, screens.Resolving(s.lang))
	cctx, cancel := context.WithTimeout(ctx, providerTimeout)
	defer cancel()

	if st.Addr == nil {
		cands, err := p.Resolve(cctx, area, provider.NormalizedAddress{
			ZIP: st.StZIP, Municipality: st.Muni, Street: st.Street, HouseNumber: st.Number, Suffix: st.Suffix,
		})
		if err != nil && !errors.Is(err, provider.ErrNotFound) {
			b.fail(ctx, s, msgID, st, err)
			return
		}
		switch len(cands) {
		case 0:
			if src.onlyMaybe() { // asked only for "Weiß nicht": this service doesn't know the address, so skip it
				b.skipSource(ctx, s, msgID, st)
				return
			}
			b.providerStreetFallback(cctx, ctx, s, msgID, st, p, area)
			return
		case 1:
			st.Addr = &cands[0]
		default:
			st.Cands = cands
			labels := make([]string, len(cands))
			for i, c := range cands {
				labels[i] = c.Label
			}
			b.save(ctx, s, msgID, flowSetup, stepCand, st)
			b.edit(ctx, s.chatID, msgID, screens.PickCandidate(s.lang, labels, st.Page))
			return
		}
	}
	b.continueSource(cctx, ctx, s, msgID, st, p, area)
}

// providerStreetFallback runs when a provider doesn't know the street under the index's
// spelling: search the provider's own street list (PLAN.md §3.9 step 6).
func (b *Bot) providerStreetFallback(cctx, ctx context.Context, s src, msgID int, st *wizState, p provider.Provider, area coverage.Area) {
	names, err := p.SearchStreets(cctx, area, st.Street)
	if err != nil {
		b.fail(ctx, s, msgID, st, err)
		return
	}
	res := streets.MatchNames(names, st.Street)
	if res.Kind == streets.None || len(res.Candidates) == 0 {
		b.save(ctx, s, msgID, flowSetup, stepSuggest, st)
		b.edit(ctx, s.chatID, msgID, screens.AddressNotFound(s.lang))
		return
	}
	b.countToday(ctx, "street_provider")
	st.PSugs = st.PSugs[:0]
	for _, c := range res.Candidates {
		st.PSugs = append(st.PSugs, c.Name)
	}
	b.save(ctx, s, msgID, flowSetup, stepPSuggest, st)
	b.edit(ctx, s.chatID, msgID, screens.Suggest(s.lang, st.PSugs, true))
}

// continueSource asks the provider's follow-up questions, and fetches the dates when done.
func (b *Bot) continueSource(cctx, ctx context.Context, s src, msgID int, st *wizState, p provider.Provider, area coverage.Area) {
	step, addr, err := p.NextStep(cctx, area, *st.Addr, st.Answers)
	if errors.Is(err, provider.ErrNotFound) && st.Sources[st.SrcIdx].onlyMaybe() {
		b.skipSource(ctx, s, msgID, st)
		return
	}
	if errors.Is(err, provider.ErrNotFound) {
		b.save(ctx, s, msgID, flowSetup, stepSuggest, st)
		b.edit(ctx, s.chatID, msgID, screens.AddressNotFound(s.lang))
		return
	}
	if err != nil {
		b.fail(ctx, s, msgID, st, err)
		return
	}
	if step.Kind == provider.StepChoice {
		st.Options, st.StepID, st.Page = step.Options, step.ID, 0
		b.save(ctx, s, msgID, flowSetup, stepOpt, st)
		b.edit(ctx, s.chatID, msgID, screens.PickOption(s.lang, step.ID, optionLabels(step.Options), 0))
		return
	}
	pickups, err := p.Fetch(cctx, addr)
	if err != nil {
		b.fail(ctx, s, msgID, st, err)
		return
	}
	row := store.AddressRow{Key: addr.Key, Provider: addr.Provider, ParamsJSON: paramsJSON(addr.Params), City: addr.City}
	rows := make([]store.PickupRow, 0, len(pickups))
	for _, pk := range pickups {
		rows = append(rows, store.PickupRow{Day: pk.Day, TypeBit: pk.Type.Bit(), RawLabel: pk.RawLabel, Shifted: pk.Shifted})
	}
	// The first routine re-check is planned 28–42 days ahead, at a random moment (PLAN.md §3.5).
	delay := time.Duration(28*24+rand.IntN(14*24)) * time.Hour
	if err := b.store.SavePickups(ctx, row, rows, delay); err != nil {
		b.fail(ctx, s, msgID, st, err)
		return
	}
	if b.onNewSchedule != nil {
		b.onNewSchedule(ctx, addr.Key)
	}
	types := 0
	for _, pk := range pickups {
		types |= pk.Type.Bit()
	}
	st.Resolved = append(st.Resolved, resolved{Key: addr.Key, Prov: addr.Provider, Mask: st.Sources[st.SrcIdx].Mask, Types: types})
	st.SrcIdx++
	st.Addr, st.Answers, st.Cands, st.Options = nil, nil, nil, nil
	b.resolveSource(ctx, s, msgID, st)
}

func optionLabels(opts []provider.Option) []string {
	out := make([]string, len(opts))
	for i, o := range opts {
		out[i] = o.Label
	}
	return out
}

// ---- confirm and finish -----------------------------------------------------

func (st *wizState) label() string {
	return fmt.Sprintf("%s %s%s, %s %s", st.Street, st.Number, st.Suffix, st.StZIP, st.Muni)
}

// previewDays merges the next pickups of all resolved schedules, limited to the chosen bins.
func (b *Bot) previewDays(ctx context.Context, st *wizState, today string) []screens.Day {
	var all []store.ChatPickup
	for _, r := range st.Resolved {
		rows, err := b.store.PreviewPickups(ctx, r.Key, today, 200)
		if err != nil {
			b.log.Warn("cannot read preview", "err", err)
			continue
		}
		for _, row := range rows {
			if row.TypeBit&r.Mask != 0 && row.TypeBit&st.Mask != 0 {
				all = append(all, row)
			}
		}
	}
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].Day != all[j].Day {
			return all[i].Day < all[j].Day
		}
		return all[i].TypeBit < all[j].TypeBit
	})
	return nextPerBin(all)
}

func (b *Bot) showConfirm(ctx context.Context, s src, msgID int, st *wizState) {
	chat, _, _ := b.store.GetChat(ctx, s.chatID)
	today := b.today(chat.TZ)
	b.save(ctx, s, msgID, flowSetup, stepConfirm, st)
	b.edit(ctx, s.chatID, msgID, screens.Confirm(s.lang, st.label(), today, b.previewDays(ctx, st, today), confirmNotes(st)))
}

// finishSetup stores the finished setup and the reminders chosen in step 7. If openReminders is
// true the reminders screen opens afterwards ("other time window").
func (b *Bot) finishSetup(ctx context.Context, s src, msgID int, st *wizState, openReminders bool) {
	res := store.SetupResult{ChatID: s.chatID, ZIP: st.ZIP, AreaID: st.AreaID, AddressLabel: st.label(), TypesMask: st.Mask}
	for _, r := range st.Resolved {
		res.Sources = append(res.Sources, store.SourceRow{AddressKey: r.Key, TypesMask: r.Mask, Unsure: r.Unsure, Both: r.Both && !r.Unsure})
	}
	if err := b.store.SaveSetup(ctx, res); err != nil {
		b.log.Error("cannot save setup", "err", err)
		b.edit(ctx, s.chatID, msgID, screens.SetupError(s.lang))
		return
	}
	for i, p := range screens.Presets {
		if i < len(st.Presets) && st.Presets[i] {
			if _, err := b.store.AddReminder(ctx, store.Reminder{ChatID: s.chatID, DayOffset: p.DayOffset, WindowStartMin: p.StartHour * 60}); err != nil {
				b.log.Error("cannot save reminder", "err", err)
			}
		}
	}
	b.noteSetupDone(s.chatID)
	if err := b.store.DeleteSession(ctx, s.chatID, int64(msgID)); err != nil {
		b.log.Warn("cannot delete session", "err", err)
	}
	if openReminders {
		if chat, ok, _ := b.store.GetChat(ctx, s.chatID); ok {
			b.edit(ctx, s.chatID, msgID, b.remindersScreen(ctx, chat))
			return
		}
	}
	b.edit(ctx, s.chatID, msgID, screens.SetupDone(s.lang, st.label(), s.private))
}

// afterConfirm runs when the user confirmed the address: ask for reminder windows (step 7),
// unless the chat has reminders already (it only changes its address).
func (b *Bot) afterConfirm(ctx context.Context, s src, msgID int, st *wizState) {
	if list, err := b.store.ListReminders(ctx, s.chatID); err == nil && len(list) > 0 {
		b.finishSetup(ctx, s, msgID, st, false)
		return
	}
	st.Presets = []bool{true, false, false} // "Vorabend 18–19" is on by default
	b.save(ctx, s, msgID, flowSetup, stepRemind, st)
	b.edit(ctx, s.chatID, msgID, screens.SetupReminders(s.lang, st.Presets))
}

// ---- button presses ----------------------------------------------------------

// onWizardCallback handles every "wiz:" button. The session of the pressed message holds the context.
func (b *Bot) onWizardCallback(ctx context.Context, s src, data string) (toast string) {
	if data == screens.CbWizStart {
		b.startSetup(ctx, s, s.msgID)
		return ""
	}
	ss, ok, err := b.store.SessionByMessage(ctx, s.chatID, int64(s.msgID), b.now())
	if err != nil {
		b.log.Error("cannot read session", "err", err)
		return ""
	}
	if !ok {
		// The session expired, or the message is from an older flow.
		if data == screens.CbWizZip || data == screens.CbWizCancel {
			if data == screens.CbWizZip {
				b.startSetup(ctx, s, s.msgID)
			} else {
				b.edit(ctx, s.chatID, s.msgID, screens.Welcome(s.lang, s.private))
			}
			return ""
		}
		b.edit(ctx, s.chatID, s.msgID, screens.Expired(s.lang))
		return b.t("toast_expired", s.lang)
	}
	// In a group everybody sees the wizard's buttons, but only the person who started it may use them.
	if !s.private && ss.UserID != s.userID {
		return b.t("toast_not_your_setup", s.lang)
	}
	var st wizState
	if err := loadState(ss, &st); err != nil {
		b.log.Error("broken wizard session", "err", err)
		return ""
	}
	msgID := s.msgID
	area, _ := b.area(&st)

	switch {
	case data == screens.CbWizCancel:
		b.cancelFlow(ctx, s, msgID, &st)
	case data == screens.CbWizZip:
		b.deleteMsg(ctx, s.chatID, st.PromptMsg)
		b.startSetup(ctx, s, msgID)
	case data == screens.CbWizRetype:
		b.deleteMsg(ctx, s.chatID, st.PromptMsg)
		st.Addr, st.Answers, st.Cands = nil, nil, nil
		b.askAddress(ctx, s, msgID, &st)
	case data == screens.CbWizChange:
		b.deleteMsg(ctx, s.chatID, st.PromptMsg)
		b.startSetup(ctx, s, msgID)
	case strings.HasPrefix(data, screens.CbWizAreaPfx):
		if i, ok := index(data, screens.CbWizAreaPfx, len(st.AreaIDs)); ok {
			st.AreaID = st.AreaIDs[i]
			b.showBins(ctx, s, msgID, &st)
		}
	case strings.HasPrefix(data, screens.CbWizBinPfx):
		key := strings.TrimPrefix(data, screens.CbWizBinPfx)
		if ty, ok := waste.FromKey(key); ok && area.ID != "" && areaMask(area)&ty.Bit() != 0 {
			st.Mask ^= ty.Bit()
			b.save(ctx, s, msgID, flowSetup, stepBins, &st)
			b.edit(ctx, s.chatID, msgID, screens.PickBins(s.lang, binChoices(area, st.Mask, 0)))
		}
	case data == screens.CbWizBinsDone:
		if st.Mask&areaMask(area) == 0 {
			return b.t("toast_one_bin", s.lang)
		}
		b.afterBins(ctx, s, msgID, &st)
	case strings.HasPrefix(data, screens.CbWizSvcPfx) && ss.Step == stepService:
		b.onServiceChoice(ctx, s, msgID, &st, strings.TrimPrefix(data, screens.CbWizSvcPfx))
	case strings.HasPrefix(data, screens.CbWizPickPfx) && ss.Step == stepSettle:
		b.onSettleChoice(ctx, s, msgID, &st, strings.TrimPrefix(data, screens.CbWizPickPfx))
	case strings.HasPrefix(data, screens.CbWizSugPfx):
		if i, ok := index(data, screens.CbWizSugPfx, len(st.Sugs)); ok {
			sg := st.Sugs[i]
			b.confirmStreet(ctx, s, msgID, &st, sg.Name, sg.ZIP, sg.Muni)
		}
	case data == screens.CbWizNotListed || data == screens.CbWizSearch:
		// The street may be missing from OpenStreetMap: look in the provider's own list.
		st.Muni = firstNonEmpty(st.Muni, area.Name)
		st.StZIP = firstNonEmpty(st.StZIP, st.ZIP)
		st.Street = firstNonEmpty(st.Typed, st.Street)
		if st.Number == "" {
			st.Number = "" // asked after the street is chosen
		}
		st.Sources = sourcesFor(area, st.Mask, st.Svc)
		if len(st.Sources) == 0 {
			return ""
		}
		st.SrcIdx = 0
		p, ok := b.providers[st.Sources[0].Provider]
		if !ok {
			return ""
		}
		b.edit(ctx, s.chatID, msgID, screens.Resolving(s.lang))
		cctx, cancel := context.WithTimeout(ctx, providerTimeout)
		defer cancel()
		b.providerStreetFallback(cctx, ctx, s, msgID, &st, p, area)
	case strings.HasPrefix(data, screens.CbWizPSugPfx):
		if i, ok := index(data, screens.CbWizPSugPfx, len(st.PSugs)); ok {
			// The provider's own spelling is used as it is. Only the street name changes.
			st.Street = st.PSugs[i]
			st.Muni = firstNonEmpty(st.Muni, area.Name)
			st.StZIP = firstNonEmpty(st.StZIP, st.ZIP)
			b.confirmStreet(ctx, s, msgID, &st, st.Street, st.StZIP, st.Muni)
		}
	case strings.HasPrefix(data, screens.CbWizCandPfx):
		if i, ok := index(data, screens.CbWizCandPfx, len(st.Cands)); ok {
			c := st.Cands[i]
			st.Addr, st.Cands = &c, nil
			b.resolveSource(ctx, s, msgID, &st)
		}
	case strings.HasPrefix(data, screens.CbWizOptPfx):
		if i, ok := index(data, screens.CbWizOptPfx, len(st.Options)); ok {
			st.Answers = append(st.Answers, provider.Answer{StepID: st.StepID, OptionID: st.Options[i].ID})
			st.Options = nil
			b.resolveSource(ctx, s, msgID, &st)
		}
	case strings.HasPrefix(data, screens.CbWizPagePfx):
		page := atoi(strings.TrimPrefix(data, screens.CbWizPagePfx))
		st.Page = page
		b.save(ctx, s, msgID, flowSetup, ss.Step, &st)
		switch ss.Step {
		case stepCand:
			b.edit(ctx, s.chatID, msgID, screens.PickCandidate(s.lang, candLabels(st.Cands), page))
		case stepOpt:
			b.edit(ctx, s.chatID, msgID, screens.PickOption(s.lang, st.StepID, optionLabels(st.Options), page))
		}
	case data == screens.CbWizRetry:
		b.resolveSource(ctx, s, msgID, &st)
	case data == screens.CbWizOK:
		if ss.Step == stepConfirm {
			b.afterConfirm(ctx, s, msgID, &st)
		}
	case strings.HasPrefix(data, screens.CbWizPresetPfx):
		if i, ok := index(data, screens.CbWizPresetPfx, len(screens.Presets)); ok && ss.Step == stepRemind {
			for len(st.Presets) < len(screens.Presets) {
				st.Presets = append(st.Presets, false)
			}
			st.Presets[i] = !st.Presets[i]
			b.save(ctx, s, msgID, flowSetup, stepRemind, &st)
			b.edit(ctx, s.chatID, msgID, screens.SetupReminders(s.lang, st.Presets))
		}
	case data == screens.CbWizRemDone || data == screens.CbWizRemOther:
		if ss.Step != stepRemind {
			return ""
		}
		any := false
		for _, on := range st.Presets {
			any = any || on
		}
		if !any && data == screens.CbWizRemDone {
			return b.t("toast_choose_one", s.lang)
		}
		b.finishSetup(ctx, s, msgID, &st, data == screens.CbWizRemOther)
	}
	return ""
}

func candLabels(c []provider.Address) []string {
	out := make([]string, len(c))
	for i, a := range c {
		out[i] = a.Label
	}
	return out
}
