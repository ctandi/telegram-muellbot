package store

import (
	"context"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2030, 1, 10, 12, 0, 0, 0, time.UTC)

// addAddr creates a schedule through the same function the bot uses, then sets its plan.
func addAddr(t *testing.T, s *Store, key, provider string, until string, reason string, next *time.Time) {
	t.Helper()
	err := s.SavePickups(context.Background(), AddressRow{Key: key, Provider: provider, ParamsJSON: `{}`, City: "X"},
		[]PickupRow{{Day: until, TypeBit: 1, RawLabel: "Restabfall"}}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	var n any
	if next != nil {
		n = next.Unix()
	}
	if _, err := s.W.Exec("UPDATE addresses SET next_refresh_at = ?, refresh_reason = ? WHERE address_key = ?", n, reason, key); err != nil {
		t.Fatal(err)
	}
}

func follow(t *testing.T, s *Store, chat int64, key string) {
	t.Helper()
	newChat(t, s, chat)
	if err := s.SaveSetup(context.Background(), SetupResult{ChatID: chat, TypesMask: 255,
		Sources: []SourceRow{{AddressKey: key, TypesMask: 255}}}); err != nil {
		t.Fatal(err)
	}
}

func TestDueAddresses(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	past, future := t0.Add(-time.Hour), t0.Add(time.Hour)
	addAddr(t, s, "aha:a", "aha", "2030-03-01", "verify", &past)
	addAddr(t, s, "aha:b", "aha", "2030-03-01", "verify", &future)
	addAddr(t, s, "aha:c", "aha", "2030-03-01", "wait", nil)
	addAddr(t, s, "srh:d", "srh", "2030-03-01", "verify", &past)
	// SavePickups leaves unused_since set; "a" and "d" are unused until somebody follows them.
	got, err := s.DueAddresses(ctx, "aha", t0, 10)
	if err != nil || len(got) != 0 {
		t.Fatalf("unused addresses must be skipped: %+v err %v", got, err)
	}
	follow(t, s, 1, "aha:a")
	follow(t, s, 2, "aha:b")
	got, err = s.DueAddresses(ctx, "aha", t0, 10)
	if err != nil || len(got) != 1 || got[0].Key != "aha:a" || got[0].DataUntil != "2030-03-01" || got[0].Reason != "verify" {
		t.Fatalf("due = %+v err %v", got, err)
	}
	info, ok, err := s.GetAddressInfo(ctx, "aha:c")
	if err != nil || !ok || info.NextRefreshAt != 0 || info.Reason != "wait" {
		t.Fatalf("info = %+v ok %v err %v", info, ok, err)
	}
}

func TestApplyFetchOKAndChangeDetection(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	next := t0
	addAddr(t, s, "aha:a", "aha", "2030-01-20", "verify", &next)
	follow(t, s, 1, "aha:a")
	if _, err := s.W.Exec("UPDATE addresses SET fail_count = 2, last_fetch_err = 'timeout' WHERE address_key = 'aha:a'"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetProviderBreaker(ctx, "aha", 2, time.Time{}); err != nil {
		t.Fatal(err)
	}
	// A pickup in the past must survive; future ones are replaced.
	if _, err := s.W.Exec("INSERT INTO pickups VALUES ('aha:a','2030-01-09',2,'Bio',0)"); err != nil {
		t.Fatal(err)
	}
	plan := FetchPlan{Reason: "verify", At: t0.Add(30 * 24 * time.Hour)}
	mk := func(days ...string) []PickupRow {
		var r []PickupRow
		for _, d := range days {
			r = append(r, PickupRow{Day: d, TypeBit: 1, RawLabel: "Restabfall"})
		}
		return r
	}
	in := func(p []PickupRow) FetchOK {
		return FetchOK{Key: "aha:a", Provider: "aha", Pickups: p, Now: t0, Today: "2030-01-10", Plan: plan}
	}

	// Same dates, further ahead: not a change (the provider only published more).
	res, err := s.ApplyFetchOK(ctx, in(mk("2030-01-20", "2030-02-03")))
	if err != nil || res.Changed || res.DataUntil != "2030-02-03" {
		t.Fatalf("res = %+v err %v", res, err)
	}
	if res.PublishedBefore != "" || res.PublishedAfter != "2030-02-03" {
		t.Fatalf("published = %q -> %q", res.PublishedBefore, res.PublishedAfter)
	}
	info, _, _ := s.GetAddressInfo(ctx, "aha:a")
	if info.FailCount != 0 || info.Reason != "verify" || info.NextRefreshAt != plan.At.Unix() || info.DataUntil != "2030-02-03" {
		t.Fatalf("info = %+v", info)
	}
	var errText *string
	s.R.QueryRow("SELECT last_fetch_err FROM addresses WHERE address_key = 'aha:a'").Scan(&errText)
	if errText != nil {
		t.Fatalf("last_fetch_err must be cleared, is %q", *errText)
	}
	st, _ := s.GetProviderState(ctx, "aha")
	if st.ConsecutiveFail != 0 || st.PublishedUntil != "2030-02-03" {
		t.Fatalf("state = %+v", st)
	}
	var n int
	s.R.QueryRow("SELECT COUNT(*) FROM pickups WHERE address_key = 'aha:a'").Scan(&n)
	if n != 3 { // the past one + two new
		t.Fatalf("pickups = %d, want 3", n)
	}

	// A known day is gone: that is a change.
	res, _ = s.ApplyFetchOK(ctx, in(mk("2030-02-03")))
	if !res.Changed {
		t.Fatal("a dropped day must count as changed")
	}
	// A known day moved: change.
	res, _ = s.ApplyFetchOK(ctx, in(mk("2030-02-04")))
	if !res.Changed {
		t.Fatal("a moved day must count as changed")
	}
	// Identical again: no change. Published never goes backwards.
	res, _ = s.ApplyFetchOK(ctx, in(mk("2030-02-04")))
	if res.Changed || res.PublishedAfter != "2030-02-04" {
		t.Fatalf("res = %+v", res)
	}
	var changedAt *int64
	s.R.QueryRow("SELECT last_changed_at FROM addresses WHERE address_key = 'aha:a'").Scan(&changedAt)
	if changedAt == nil {
		t.Fatal("last_changed_at must be set")
	}

	// 'wait' stores NULL.
	if _, err := s.ApplyFetchOK(ctx, FetchOK{Key: "aha:a", Provider: "aha", Pickups: mk("2030-02-04"), Now: t0,
		Today: "2030-01-10", Plan: FetchPlan{Reason: "wait"}}); err != nil {
		t.Fatal(err)
	}
	w, _ := s.WaitingAddresses(ctx, "aha")
	if len(w) != 1 || w[0].Key != "aha:a" {
		t.Fatalf("waiting = %+v", w)
	}

	// A schedule that vanished meanwhile is ignored without error.
	if _, err := s.ApplyFetchOK(ctx, FetchOK{Key: "aha:gone", Provider: "aha", Pickups: mk("2030-02-04"), Now: t0,
		Today: "2030-01-10", Plan: plan}); err != nil {
		t.Fatal(err)
	}
}

func TestRecordFetchFail(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	next := t0
	addAddr(t, s, "aha:a", "aha", "2030-03-01", "verify", &next)
	for i := 1; i <= 3; i++ {
		n, err := s.RecordFetchFail(ctx, "aha:a", "timeout", t0.Add(time.Duration(i)*time.Hour))
		if err != nil || n != i {
			t.Fatalf("fail %d: n=%d err=%v", i, n, err)
		}
	}
	info, _, _ := s.GetAddressInfo(ctx, "aha:a")
	if info.Reason != "retry" || info.NextRefreshAt != t0.Add(3*time.Hour).Unix() || info.FailCount != 3 || info.DataUntil != "2030-03-01" {
		t.Fatalf("info = %+v", info)
	}
	if n, err := s.RecordFetchFail(ctx, "aha:nope", "error", t0); err != nil || n != 0 {
		t.Fatalf("unknown key: n=%d err=%v", n, err)
	}
}

func TestProviderStateAndProbe(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	if st, err := s.GetProviderState(ctx, "aha"); err != nil || st.Provider != "aha" || st.PausedUntil != 0 {
		t.Fatalf("empty state = %+v err %v", st, err)
	}
	next := t0
	addAddr(t, s, "aha:a", "aha", "2030-03-01", "verify", &next)
	addAddr(t, s, "aha:b", "aha", "2030-03-01", "verify", &next)
	addAddr(t, s, "aha:c", "aha", "2030-03-01", "verify", &next) // unused
	addAddr(t, s, "srh:z", "srh", "2030-03-01", "verify", &next)
	follow(t, s, 1, "aha:a")
	follow(t, s, 2, "aha:b")
	follow(t, s, 3, "aha:b")
	follow(t, s, 4, "srh:z")
	c, ok, err := s.ProbeCandidate(ctx, "aha")
	if err != nil || !ok || c.Key != "aha:b" {
		t.Fatalf("probe = %+v ok %v err %v (want the most followed schedule)", c, ok, err)
	}
	if _, ok, _ := s.ProbeCandidate(ctx, "alba_bs"); ok {
		t.Fatal("no schedules, no probe")
	}
	if err := s.SetProbe(ctx, "aha", "aha:b", t0); err != nil {
		t.Fatal(err)
	}
	pause := t0.Add(6 * time.Hour)
	if err := s.SetProviderBreaker(ctx, "aha", 3, pause); err != nil {
		t.Fatal(err)
	}
	st, _ := s.GetProviderState(ctx, "aha")
	if st.ProbeAddressKey != "aha:b" || st.LastProbeAt != t0.Unix() || st.PausedUntil != pause.Unix() || st.ConsecutiveFail != 3 {
		t.Fatalf("state = %+v", st)
	}
	if err := s.SetProviderBreaker(ctx, "aha", 0, time.Time{}); err != nil {
		t.Fatal(err)
	}
	st, _ = s.GetProviderState(ctx, "aha")
	if st.PausedUntil != 0 || st.ConsecutiveFail != 0 || st.ProbeAddressKey != "aha:b" {
		t.Fatalf("state after reset = %+v", st)
	}
}

func TestWaitingAndRelease(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	addAddr(t, s, "aha:late", "aha", "2030-03-20", "wait", nil)
	addAddr(t, s, "aha:early", "aha", "2030-03-01", "wait", nil)
	soon := t0
	addAddr(t, s, "aha:busy", "aha", "2030-03-01", "verify", &soon)
	addAddr(t, s, "srh:other", "srh", "2030-03-01", "wait", nil)
	w, err := s.WaitingAddresses(ctx, "aha")
	if err != nil || len(w) != 2 || w[0].Key != "aha:early" || w[1].Key != "aha:late" {
		t.Fatalf("waiting = %+v err %v (most urgent first)", w, err)
	}
	n, err := s.ReleaseWaiting(ctx, []Release{
		{"aha:early", t0.Add(time.Hour)},
		{"aha:late", t0.Add(2 * time.Hour)},
		{"aha:busy", t0.Add(3 * time.Hour)}, // not waiting: must stay as it is
	})
	if err != nil || n != 2 {
		t.Fatalf("released %d err %v", n, err)
	}
	info, _, _ := s.GetAddressInfo(ctx, "aha:early")
	if info.Reason != "horizon" || info.NextRefreshAt != t0.Add(time.Hour).Unix() {
		t.Fatalf("early = %+v", info)
	}
	busy, _, _ := s.GetAddressInfo(ctx, "aha:busy")
	if busy.Reason != "verify" || busy.NextRefreshAt != t0.Unix() {
		t.Fatalf("busy was touched: %+v", busy)
	}
	if w, _ := s.WaitingAddresses(ctx, "aha"); len(w) != 0 {
		t.Fatalf("still waiting: %+v", w)
	}
	if err := s.SetNextRefresh(ctx, "aha:early", FetchPlan{Reason: "wait"}); err != nil {
		t.Fatal(err)
	}
	if w, _ := s.WaitingAddresses(ctx, "aha"); len(w) != 1 {
		t.Fatalf("SetNextRefresh with a zero time must make it wait: %+v", w)
	}
}

// Every hot refresh query must use an index (PLAN.md §5.5).
func TestRefreshQueriesUseIndexes(t *testing.T) {
	s := openTemp(t)
	cases := map[string]struct {
		sql     string
		args    []any
		mustUse string // part of the plan that must appear (the index we rely on)
	}{
		"due":         {dueSQL, []any{"aha", 1, 10}, "addresses_refresh"},
		"waiting":     {waitingSQL, []any{"aha"}, "addresses_waiting"},
		"probe":       {probeSQL, []any{"aha:", "aha;", "aha"}, ""},
		"address":     {addressInfoSQL, []any{"aha:x"}, ""},
		"state":       {"SELECT probe_address_key FROM provider_state WHERE provider = ?", []any{"aha"}, ""},
		"fetch old":   {"SELECT day, type_bit FROM pickups WHERE address_key = ? AND day >= ?", []any{"a", "b"}, ""},
		"fetch purge": {"DELETE FROM pickups WHERE address_key = ? AND day >= ?", []any{"a", "b"}, ""},
		"fail":        {"UPDATE addresses SET fail_count = fail_count + 1 WHERE address_key = ?", []any{"a"}, ""},
		"release":     {"UPDATE addresses SET next_refresh_at = 1 WHERE address_key = ? AND next_refresh_at IS NULL", []any{"a"}, ""},
	}
	for name, c := range cases {
		rows, err := s.R.Query("EXPLAIN QUERY PLAN "+c.sql, c.args...)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
			if strings.HasPrefix(detail, "SCAN ") && !strings.Contains(detail, "INDEX") && !strings.Contains(detail, "TEMP B-TREE") {
				t.Errorf("%s: full table scan: %s", name, detail)
			}
		}
		rows.Close()
		if c.mustUse != "" && !strings.Contains(strings.Join(plan, " | "), c.mustUse) {
			t.Errorf("%s: plan %v does not use %s", name, plan, c.mustUse)
		}
	}
}
