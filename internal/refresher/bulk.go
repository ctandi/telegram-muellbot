package refresher

import (
	"context"
	"errors"
	"time"

	"github.com/ctandi/telegram-muellbot/internal/provider"
	"github.com/ctandi/telegram-muellbot/internal/store"
	"github.com/ctandi/telegram-muellbot/internal/waste"
)

// ReasonBulk marks schedules of a bulk provider: they have no fetch time of their own,
// the whole provider is fetched once a day (PLAN.md §3.7).
const ReasonBulk = "bulk"

// bulkTick is the loop body for a provider that publishes ONE page for all addresses
// (Cederbaum). One request brings the dates of every address, so asking once a day costs
// the same whether 3 or 3000 people use it, and no schedule needs its own fetch time.
func (r *Refresher) bulkTick(ctx context.Context, rt *runtime, st store.ProviderState) {
	now := r.now()
	if st.NextRefreshAt > now.Unix() {
		return
	}
	followed, err := r.d.Store.FollowedAddresses(ctx, rt.id)
	if err != nil {
		r.log.Warn("refresher: cannot read schedules", "provider", rt.id, "class", "database")
		return
	}
	if len(followed) == 0 {
		// Nobody uses the provider yet: nothing to fetch, look again tomorrow night.
		r.setBulkNext(ctx, rt, r.plan.NextBulk(now))
		return
	}
	// Routine fetches wait for the night. If the page was never fetched (first start) or a
	// schedule is about to run out, there is no reason to wait.
	urgent := st.NextRefreshAt == 0 || rt.bulkFails > 0 // a retry after a failure need not wait either
	for _, d := range followed {
		if left, ok := r.plan.DaysLeft(now, d.DataUntil); !ok || left <= 2 {
			urgent = true
		}
	}
	if r.beforeFetch(ctx, rt, urgent) != gateGo {
		return
	}

	cctx, cancel := context.WithTimeout(ctx, r.cfg.FetchTimeout)
	all, err := rt.bulk.FetchAll(cctx)
	cancel()
	if ctx.Err() != nil {
		return
	}
	now = r.now()
	today := r.localDay(now)
	if err != nil || len(all) == 0 {
		if err == nil {
			err = errors.New("no pickups")
		}
		r.bulkFailed(ctx, rt, errClass(err), now)
		return
	}

	updated := 0
	for _, d := range followed {
		pickups, ok := all[d.Key]
		if !ok || len(pickups) == 0 {
			// The street vanished from the page (renamed or removed). Only this schedule is
			// affected, so it does not count towards the circuit breaker.
			if _, err := r.d.Store.RecordFetchFail(ctx, d.Key, "not_found", r.plan.Retry(now, d.FailCount+1)); err != nil {
				r.log.Warn("refresher: cannot store failure", "provider", rt.id, "class", "database")
			}
			r.stat(ctx, today, "fetch_fail_"+rt.id, 1)
			continue
		}
		if r.storeBulk(ctx, rt, d.Key, pickups, now, today) {
			updated++
		}
	}
	rt.bulkFails = 0
	rt.failed = map[string]struct{}{}
	if err := r.d.Store.SetProviderBreaker(ctx, rt.id, 0, time.Time{}); err != nil {
		r.log.Warn("refresher: cannot save breaker", "provider", rt.id, "class", "database")
	}
	r.stat(ctx, today, "fetch_ok_"+rt.id, 1)
	r.setBulkNext(ctx, rt, r.plan.NextBulk(now))
	r.log.Info("refresher: bulk fetch done", "provider", rt.id, "schedules", updated)
}

// storeBulk saves one address's dates from a bulk fetch. It reports whether it worked.
func (r *Refresher) storeBulk(ctx context.Context, rt *runtime, key string, pickups []provider.Pickup, now time.Time, today string) bool {
	rows := make([]store.PickupRow, 0, len(pickups))
	for _, p := range pickups {
		if _, ok := r.plan.ParseDay(p.Day); !ok {
			if _, err := r.d.Store.RecordFetchFail(ctx, key, "bad_data", r.plan.Retry(now, 1)); err != nil {
				r.log.Warn("refresher: cannot store failure", "provider", rt.id, "class", "database")
			}
			r.stat(ctx, today, "fetch_fail_"+rt.id, 1)
			return false
		}
		if p.Type == waste.Other {
			r.warnUnknownLabel(rt.id, p.RawLabel)
		}
		rows = append(rows, store.PickupRow{Day: p.Day, TypeBit: p.Type.Bit(), RawLabel: p.RawLabel, Shifted: p.Shifted})
	}
	res, err := r.d.Store.ApplyFetchOK(ctx, store.FetchOK{
		Key: key, Provider: rt.id, Pickups: rows, Now: now, Today: today,
		Plan: store.FetchPlan{Reason: ReasonBulk}, // no own fetch time
	})
	if err != nil {
		r.log.Warn("refresher: cannot store fetch result", "provider", rt.id, "class", "database")
		return false
	}
	if res.Changed {
		r.stat(ctx, today, "schedule_changed", 1)
	}
	return true
}

// bulkFailed handles a failed page download: try again later (1 h, 4 h, … as for single
// schedules) and pause the provider after several failures in a row.
func (r *Refresher) bulkFailed(ctx context.Context, rt *runtime, class string, now time.Time) {
	rt.bulkFails++
	r.stat(ctx, r.localDay(now), "fetch_fail_"+rt.id, 1)
	r.log.Warn("refresher: fetch failed", "provider", rt.id, "class", class)
	var until time.Time
	if rt.bulkFails >= r.cfg.BreakerFails {
		until = now.Add(r.cfg.BreakerPause)
		rt.pausedUntil = until
		rt.bulkFails = 0
		r.log.Warn("refresher: provider paused", "provider", rt.id, "failures", r.cfg.BreakerFails, "hours", r.cfg.BreakerPause.Hours())
		r.alert(pausedText(rt.id, r.cfg.BreakerPause))
	}
	if err := r.d.Store.SetProviderBreaker(ctx, rt.id, rt.bulkFails, until); err != nil {
		r.log.Warn("refresher: cannot save breaker", "provider", rt.id, "class", "database")
	}
	r.setBulkNext(ctx, rt, r.plan.Retry(now, rt.bulkFails+1))
}

func (r *Refresher) setBulkNext(ctx context.Context, rt *runtime, at time.Time) {
	if err := r.d.Store.SetProviderNextRefresh(ctx, rt.id, at); err != nil {
		r.log.Warn("refresher: cannot plan the next fetch", "provider", rt.id, "class", "database")
	}
}
