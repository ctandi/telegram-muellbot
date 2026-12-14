package bot

import (
	"context"
	"errors"

	"github.com/ctandi/telegram-muellbot/internal/bot/screens"
	"github.com/ctandi/telegram-muellbot/internal/store"
)

// rotationScreen builds the panel: who is in, in what order, and who is up at the next pickup.
func (b *Bot) rotationScreen(ctx context.Context, chat store.Chat) screens.Screen {
	members := b.members(ctx, chat.ID)
	_, rows := b.pickups(ctx, chat, 60)
	nextDay, idx := "", -1
	if d := groupDaysFor(rows, 1, b.choiceMask(chat.AreaID)); len(d) > 0 {
		nextDay = d[0].Date
		if m, ok, err := b.store.NextDuty(ctx, chat.ID, nextDay); err != nil {
			b.log.Error("cannot read the next duty", "err", err)
		} else if ok {
			for i, x := range members {
				if x.UserID == m.UserID {
					idx = i
				}
			}
		}
	}
	return screens.Rotation(chat.Lang, members, idx, nextDay)
}

func (b *Bot) members(ctx context.Context, chatID int64) []screens.Member {
	list, err := b.store.RotationList(ctx, chatID)
	if err != nil {
		b.log.Error("cannot read the rotation", "err", err)
	}
	out := make([]screens.Member, len(list))
	for i, m := range list {
		out[i] = screens.Member{UserID: m.UserID, Name: m.Name}
	}
	return out
}

// onRotationCallback handles "m:rot" and the "rot:" buttons. Joining and leaving are open to
// every member; skipping and reordering were already limited to admins by the router.
func (b *Bot) onRotationCallback(ctx context.Context, s src, chat store.Chat, data string) (toast string) {
	if s.private {
		return b.t("toast_private_only", s.lang)
	}
	if !chat.SetupDone {
		return ""
	}
	edit := func(sc screens.Screen) { b.edit(ctx, s.chatID, s.msgID, sc) }
	switch {
	case data == screens.CbRotation:
		edit(b.rotationScreen(ctx, chat))
	case data == screens.CbRotJoin:
		added, err := b.store.RotationJoin(ctx, s.chatID, s.userID, s.display)
		if errors.Is(err, store.ErrRotationFull) {
			return b.t("toast_rotation_full", s.lang)
		}
		if err != nil {
			b.log.Error("cannot join the rotation", "err", err)
			return ""
		}
		edit(b.rotationScreen(ctx, chat))
		if added {
			return b.t("toast_joined", s.lang)
		}
		return b.t("toast_already_in", s.lang)
	case data == screens.CbRotLeave:
		removed, err := b.store.RotationLeave(ctx, s.chatID, s.userID)
		if err != nil {
			b.log.Error("cannot leave the rotation", "err", err)
			return ""
		}
		edit(b.rotationScreen(ctx, chat))
		if removed {
			return b.t("toast_left", s.lang)
		}
		return b.t("toast_not_in", s.lang)
	case data == screens.CbRotSkip:
		if _, _, err := b.store.RotationSkip(ctx, s.chatID); err != nil {
			b.log.Error("cannot skip", "err", err)
			return ""
		}
		edit(b.rotationScreen(ctx, chat))
		return b.t("toast_skipped", s.lang)
	case data == screens.CbRotOrder:
		edit(screens.RotationOrder(s.lang, b.members(ctx, s.chatID), 0))
	case hasPrefixID(data, screens.CbRotSelPfx):
		edit(screens.RotationOrder(s.lang, b.members(ctx, s.chatID), idOf(data, screens.CbRotSelPfx)))
	case hasPrefixID(data, screens.CbRotUpPfx), hasPrefixID(data, screens.CbRotDnPfx):
		pfx, delta := screens.CbRotUpPfx, -1
		if hasPrefixID(data, screens.CbRotDnPfx) {
			pfx, delta = screens.CbRotDnPfx, 1
		}
		id := idOf(data, pfx)
		if err := b.store.RotationMove(ctx, s.chatID, id, delta); err != nil {
			b.log.Error("cannot move in the rotation", "err", err)
			return ""
		}
		edit(screens.RotationOrder(s.lang, b.members(ctx, s.chatID), id))
	}
	return ""
}

// onRotationCommand answers /join, /leave and /rotation: they change the list the same way the
// buttons do, then show the panel.
func (b *Bot) onRotationCommand(ctx context.Context, which string, chat store.Chat, userID int64, name string) {
	switch which {
	case "join":
		if _, err := b.store.RotationJoin(ctx, chat.ID, userID, name); err != nil {
			if !b.rotationFull(ctx, chat.ID, chat.Lang, err) {
				b.log.Error("cannot join the rotation", "err", err)
			}
			return
		}
	case "leave":
		if _, err := b.store.RotationLeave(ctx, chat.ID, userID); err != nil {
			b.log.Error("cannot leave the rotation", "err", err)
			return
		}
	}
	b.sendScreen(ctx, chat.ID, b.rotationScreen(ctx, chat))
}
