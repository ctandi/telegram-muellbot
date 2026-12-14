package bot

import (
	"context"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ctandi/telegram-muellbot/internal/bot/screens"
	"github.com/ctandi/telegram-muellbot/internal/store"
)

// Steps of the "request a city" flow (PLAN.md §4.8).
const (
	stepCityZip  = "cityzip"
	stepCityName = "cityname"
)

// cityNorm makes city names comparable: "Müster-Stadt", "muester stadt" and "Muester Stadt" count as one city.
func cityNorm(s string) string {
	r := strings.NewReplacer("ä", "ae", "ö", "oe", "ü", "ue", "ß", "ss", "-", " ")
	s = r.Replace(strings.ToLower(strings.TrimSpace(s)))
	return strings.Join(strings.Fields(s), " ")
}

// validCityName accepts 2–60 characters with at least two letters. It rejects obvious junk
// (only digits or symbols, very long text) without trying to be clever.
func validCityName(s string) bool {
	s = strings.TrimSpace(s)
	if n := utf8.RuneCountInString(s); n < 2 || n > 60 {
		return false
	}
	letters := 0
	for _, r := range s {
		if unicode.IsLetter(r) {
			letters++
		}
	}
	return letters >= 2
}

// startCity begins the request flow. Started from the "postcode unknown" screen the
// postcode is already known (st.ZIP set) and only the city is asked. Started from /help it asks the postcode first.
func (b *Bot) startCity(ctx context.Context, s src, msgID int, st *wizState, askZip bool) {
	if askZip {
		b.edit(ctx, s.chatID, msgID, screens.CityAskZIP(s.lang))
		st.PromptMsg = b.sendPrompt(ctx, s.chatID, s.lang, "zip_optional")
		b.save(ctx, s, msgID, flowCity, stepCityZip, st)
		return
	}
	b.askCityName(ctx, s, msgID, st)
}

func (b *Bot) askCityName(ctx context.Context, s src, msgID int, st *wizState) {
	b.edit(ctx, s.chatID, msgID, screens.CityAskCity(s.lang, false))
	st.PromptMsg = b.sendPrompt(ctx, s.chatID, s.lang, "city")
	b.save(ctx, s, msgID, flowCity, stepCityName, st)
}

// onCityText handles what the user typed in the city flow.
func (b *Bot) onCityText(ctx context.Context, s src, ss store.Session, text string) {
	var st wizState
	if err := loadState(ss, &st); err != nil {
		return
	}
	msgID := int(ss.MessageID)
	b.deleteMsg(ctx, s.chatID, s.msgID)
	switch ss.Step {
	case stepCityZip:
		b.deleteMsg(ctx, s.chatID, st.PromptMsg)
		zip := strings.TrimSpace(text)
		if len(zip) == 5 && strings.Trim(zip, "0123456789") == "" {
			st.ZIP = zip
		} // anything else: the postcode is optional, so carry on without it
		b.askCityName(ctx, s, msgID, &st)
	case stepCityName:
		if !validCityName(text) {
			b.edit(ctx, s.chatID, msgID, screens.CityAskCity(s.lang, true))
			return
		}
		b.deleteMsg(ctx, s.chatID, st.PromptMsg)
		display := strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
		total, limited, err := b.store.AddCityRequest(ctx, s.chatID, cityNorm(display), display, st.ZIP)
		if err != nil {
			b.log.Error("cannot save city request", "err", err)
			return
		}
		if err := b.store.DeleteSession(ctx, s.chatID, int64(msgID)); err != nil {
			b.log.Warn("cannot delete session", "err", err)
		}
		if limited {
			b.edit(ctx, s.chatID, msgID, screens.CityLimit(s.lang))
			return
		}
		b.edit(ctx, s.chatID, msgID, screens.CityThanks(s.lang, display, total))
	}
}

// onCityCallback handles the "cr:" buttons.
func (b *Bot) onCityCallback(ctx context.Context, s src, data string) {
	switch data {
	case screens.CbCityBegin: // from /help
		b.startCity(ctx, s, s.msgID, &wizState{}, true)
	case screens.CbCityStart: // from "postcode unknown": keep the postcode
		var st wizState
		if ss, ok, _ := b.store.SessionByMessage(ctx, s.chatID, int64(s.msgID), b.now()); ok {
			_ = loadState(ss, &st)
		}
		b.startCity(ctx, s, s.msgID, &st, false)
	case screens.CbCitySkip:
		var st wizState
		if ss, ok, _ := b.store.SessionByMessage(ctx, s.chatID, int64(s.msgID), b.now()); ok {
			_ = loadState(ss, &st)
		}
		b.deleteMsg(ctx, s.chatID, st.PromptMsg)
		b.askCityName(ctx, s, s.msgID, &st)
	}
}
