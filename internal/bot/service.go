package bot

import (
	"context"
	"strconv"

	"github.com/ctandi/telegram-muellbot/internal/bot/screens"
	"github.com/ctandi/telegram-muellbot/internal/coverage"
	"github.com/ctandi/telegram-muellbot/internal/waste"
)

// This file is the "several services" part of the setup wizard (PLAN.md §3.6): in some places a
// bin can be emptied by more than one service (Braunschweig's blue bin: ALBA or Cederbaum). The
// household says which one it has, "both", or "Weiß nicht" and the bot then looks at all of them.

// binOfKey finds the area's bin by its waste type key.
func binOfKey(area coverage.Area, key string) (coverage.Bin, bool) {
	for _, bin := range area.Bins {
		if bin.Type.Key() == key {
			return bin, true
		}
	}
	return coverage.Bin{}, false
}

// afterBins runs when the bin toggles are done: ask the service question for every wanted bin that
// has a choice, then the address.
func (b *Bot) afterBins(ctx context.Context, s src, msgID int, st *wizState) {
	area, ok := b.area(st)
	if !ok {
		return
	}
	st.Svc, st.SvcQ = map[string]string{}, nil
	for _, bin := range choiceBins(area, st.Mask) {
		st.SvcQ = append(st.SvcQ, bin.Type.Key())
	}
	b.askNextService(ctx, s, msgID, st)
}

func (b *Bot) askNextService(ctx context.Context, s src, msgID int, st *wizState) {
	area, ok := b.area(st)
	if !ok {
		return
	}
	for len(st.SvcQ) > 0 {
		bin, found := binOfKey(area, st.SvcQ[0])
		if !found {
			st.SvcQ = st.SvcQ[1:]
			continue
		}
		opts := make([]screens.ServiceOption, len(bin.Options))
		for i, o := range bin.Options {
			opts[i] = screens.ServiceOption{Operator: o.Operator, Hint: o.Hint}
		}
		b.save(ctx, s, msgID, flowSetup, stepService, st)
		b.edit(ctx, s.chatID, msgID, screens.PickService(s.lang, bin.Type, opts))
		return
	}
	b.askAddress(ctx, s, msgID, st)
}

// onServiceChoice handles "wiz:svc:<index|both|unk>".
func (b *Bot) onServiceChoice(ctx context.Context, s src, msgID int, st *wizState, arg string) {
	area, ok := b.area(st)
	if !ok || len(st.SvcQ) == 0 {
		return
	}
	bin, found := binOfKey(area, st.SvcQ[0])
	if !found {
		return
	}
	if st.Svc == nil {
		st.Svc = map[string]string{} // an empty map is not stored in the session, so it is nil after loading
	}
	switch i, err := strconv.Atoi(arg); {
	case arg == "both":
		st.Svc[bin.Type.Key()] = "both"
	case arg == "unk":
		st.Svc[bin.Type.Key()] = "?"
	case err == nil && i >= 0 && i < len(bin.Options):
		st.Svc[bin.Type.Key()] = arg
	default:
		return
	}
	st.SvcQ = st.SvcQ[1:]
	b.askNextService(ctx, s, msgID, st)
}

// afterLookups runs when every service has been asked about the address. For bins with a service
// choice it decides what the household gets: the chosen service, both, or — after "Weiß nicht" —
// whichever really has dates. Several services with dates need a second question.
func (b *Bot) afterLookups(ctx context.Context, s src, msgID int, st *wizState) {
	area, ok := b.area(st)
	if !ok {
		return
	}
	if len(st.Resolved) == 0 {
		// Every service was only a guess and none knows the address.
		b.save(ctx, s, msgID, flowSetup, stepSuggest, st)
		b.edit(ctx, s.chatID, msgID, screens.AddressNotFound(s.lang))
		return
	}
	st.Notes, st.Settle = nil, nil
	for _, bin := range choiceBins(area, st.Mask) {
		key, bit := bin.Type.Key(), bin.Type.Bit()
		var have []int // the resolved schedules that provide this bin and really have dates for it
		for i, r := range st.Resolved {
			if r.Mask&bit != 0 && r.Types&bit != 0 {
				have = append(have, i)
			}
		}
		switch v := st.Svc[key]; {
		case v == "both":
			for i, r := range st.Resolved {
				if r.Mask&bit != 0 {
					st.Resolved[i].Both = true
				}
			}
			st.Notes = append(st.Notes, noteItem{Kind: screens.NoteBoth, Bin: key})
		case v == "" || v == "?":
			switch len(have) {
			case 0:
				st.Mask &^= bit // nobody has dates: the bin is left out, and the user is told
				b.keepBinOnlyIn(st, bit, nil)
				st.Notes = append(st.Notes, noteItem{Kind: screens.NoteNone, Bin: key})
			case 1:
				b.keepBinOnlyIn(st, bit, have)
				st.Notes = append(st.Notes, noteItem{Kind: screens.NoteFoundAt, Bin: key, Op: operatorOf(bin, st.Resolved[have[0]].Prov)})
			default:
				b.keepBinOnlyIn(st, bit, have)
				st.Settle = append(st.Settle, key)
			}
		}
		// A service the user named keeps its bin, even if it has no dates yet.
	}
	b.settleNext(ctx, s, msgID, st)
}

// keepBinOnlyIn takes the bin away from every resolved schedule that is not listed in keep.
func (b *Bot) keepBinOnlyIn(st *wizState, bit int, keep []int) {
	for i := range st.Resolved {
		kept := false
		for _, k := range keep {
			kept = kept || k == i
		}
		if !kept {
			st.Resolved[i].Mask &^= bit
		}
	}
}

// operatorOf is the operator's name for a provider in a bin's options.
func operatorOf(bin coverage.Bin, providerID string) string {
	for _, o := range bin.Options {
		if o.Source == providerID {
			return o.Operator
		}
	}
	return screens.OperatorName(providerID)
}

// settleNext asks the second question for the next bin that needs it, or shows the confirm screen.
func (b *Bot) settleNext(ctx context.Context, s src, msgID int, st *wizState) {
	area, ok := b.area(st)
	if !ok {
		return
	}
	for len(st.Settle) > 0 {
		bin, found := binOfKey(area, st.Settle[0])
		if !found {
			st.Settle = st.Settle[1:]
			continue
		}
		bit := bin.Type.Bit()
		chat, _, _ := b.store.GetChat(ctx, s.chatID)
		today := b.today(chat.TZ)
		st.SettleP = nil
		var opts []screens.ServiceOption
		for _, r := range st.Resolved {
			if r.Mask&bit == 0 {
				continue
			}
			st.SettleP = append(st.SettleP, r.Prov)
			opt := screens.ServiceOption{Operator: operatorOf(bin, r.Prov)}
			rows, err := b.store.PreviewPickups(ctx, r.Key, today, 60)
			if err != nil {
				b.log.Warn("cannot read preview", "err", "database")
			}
			for _, row := range rows {
				if row.TypeBit == bit && len(opt.Dates) < 2 {
					opt.Dates = append(opt.Dates, row.Day)
				}
			}
			opts = append(opts, opt)
		}
		b.save(ctx, s, msgID, flowSetup, stepSettle, st)
		b.edit(ctx, s.chatID, msgID, screens.SettleService(s.lang, bin.Type, opts))
		return
	}
	// Schedules that provide no bin any more are not needed.
	kept := st.Resolved[:0]
	for _, r := range st.Resolved {
		if r.Mask != 0 {
			kept = append(kept, r)
		}
	}
	st.Resolved = kept
	b.showConfirm(ctx, s, msgID, st)
}

// onSettleChoice handles "wiz:pick:<index|both|unk>" (the second question).
func (b *Bot) onSettleChoice(ctx context.Context, s src, msgID int, st *wizState, arg string) {
	area, ok := b.area(st)
	if !ok || len(st.Settle) == 0 {
		return
	}
	bin, found := binOfKey(area, st.Settle[0])
	if !found {
		return
	}
	key, bit := bin.Type.Key(), bin.Type.Bit()
	switch i, err := strconv.Atoi(arg); {
	case arg == "both":
		for j, r := range st.Resolved {
			if r.Mask&bit != 0 {
				st.Resolved[j].Both = true
			}
		}
		st.Notes = append(st.Notes, noteItem{Kind: screens.NoteBoth, Bin: key})
	case arg == "unk":
		for j, r := range st.Resolved {
			if r.Mask&bit != 0 {
				st.Resolved[j].Unsure = true
			}
		}
		st.Notes = append(st.Notes, noteItem{Kind: screens.NoteUnsure, Bin: key})
	case err == nil && i >= 0 && i < len(st.SettleP):
		var keep []int
		for j, r := range st.Resolved {
			if r.Mask&bit != 0 && r.Prov == st.SettleP[i] {
				keep = append(keep, j)
			}
		}
		b.keepBinOnlyIn(st, bit, keep)
		st.Notes = append(st.Notes, noteItem{Kind: screens.NoteFoundAt, Bin: key, Op: operatorOf(bin, st.SettleP[i])})
	default:
		return
	}
	st.Settle = st.Settle[1:]
	b.settleNext(ctx, s, msgID, st)
}

// confirmNotes turns the stored notes into screen notes.
func confirmNotes(st *wizState) []screens.Note {
	var out []screens.Note
	for _, n := range st.Notes {
		ty, ok := waste.FromKey(n.Bin)
		if !ok {
			continue
		}
		out = append(out, screens.Note{Kind: n.Kind, Bin: ty, Operator: n.Op})
	}
	return out
}

// unclearMask is the bins of a chat whose service the household does not know.
func (b *Bot) unclearMask(ctx context.Context, chatID int64) int {
	rows, err := b.store.ChatSources(ctx, chatID)
	if err != nil {
		b.log.Error("cannot read the chat's sources", "err", "database")
		return 0
	}
	m := 0
	for _, r := range rows {
		if r.Unsure {
			m |= r.TypesMask
		}
	}
	return m
}

// coveredMask is every bin that one of the chat's services provides.
func (b *Bot) coveredMask(ctx context.Context, chatID int64) int {
	rows, err := b.store.ChatSources(ctx, chatID)
	if err != nil {
		return 0
	}
	m := 0
	for _, r := range rows {
		m |= r.TypesMask
	}
	return m
}
