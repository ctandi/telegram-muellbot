package store

import (
	"context"
	"testing"
)

func names(ms []Member) []string {
	var out []string
	for _, m := range ms {
		out = append(out, m.Name)
	}
	return out
}

func newGroupWith(t *testing.T, s *Store, members ...string) {
	t.Helper()
	ctx := context.Background()
	if _, err := s.UpsertChat(ctx, -100, "supergroup", "de", "Europe/Berlin"); err != nil {
		t.Fatal(err)
	}
	for i, n := range members {
		if added, err := s.RotationJoin(ctx, -100, int64(i+1), n); err != nil || !added {
			t.Fatalf("join %s: %v %v", n, added, err)
		}
	}
}

func TestJoinLeaveAndMove(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	newGroupWith(t, s, "Anna", "Ben", "Carla")

	if added, _ := s.RotationJoin(ctx, -100, 2, "Benjamin"); added {
		t.Error("joining twice must not add a second entry")
	}
	l, _ := s.RotationList(ctx, -100)
	if got := names(l); len(got) != 3 || got[1] != "Benjamin" {
		t.Fatalf("list = %v (the name is refreshed, the place stays)", got)
	}
	if err := s.RotationMove(ctx, -100, 3, -1); err != nil { // Carla up
		t.Fatal(err)
	}
	l, _ = s.RotationList(ctx, -100)
	if got := names(l); got[0] != "Anna" || got[1] != "Carla" || got[2] != "Benjamin" {
		t.Errorf("after move = %v", got)
	}
	// Moving at the ends does nothing and is not an error.
	if err := s.RotationMove(ctx, -100, 1, -1); err != nil {
		t.Error(err)
	}
	if removed, _ := s.RotationLeave(ctx, -100, 1); !removed {
		t.Error("Anna should have left")
	}
	if removed, _ := s.RotationLeave(ctx, -100, 1); removed {
		t.Error("leaving twice")
	}
	// A new member goes to the end, even with a gap in the positions.
	s.RotationJoin(ctx, -100, 9, "Dora")
	l, _ = s.RotationList(ctx, -100)
	if got := names(l); got[len(got)-1] != "Dora" {
		t.Errorf("Dora must be last: %v", got)
	}
}

// PLAN.md §4.7: the rotation moves on every pickup date, and a day's duty never changes after it was set.
func TestDutyMovesOnEveryPickupDay(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	newGroupWith(t, s, "Anna", "Ben", "Carla")

	var seq []string
	for _, day := range []string{"2030-01-15", "2030-01-18", "2030-01-22", "2030-01-25"} {
		m, ok, err := s.AssignDuty(ctx, -100, day)
		if err != nil || !ok {
			t.Fatalf("AssignDuty(%s): %v %v", day, ok, err)
		}
		seq = append(seq, m.Name)
		// A second reminder or follow-up of the same day: same person, rotation does not move.
		again, _, _ := s.AssignDuty(ctx, -100, day)
		if again.UserID != m.UserID {
			t.Errorf("%s: duty changed from %s to %s", day, m.Name, again.Name)
		}
	}
	if want := []string{"Anna", "Ben", "Carla", "Anna"}; seq[0] != want[0] || seq[1] != want[1] || seq[2] != want[2] || seq[3] != want[3] {
		t.Errorf("sequence = %v, want %v", seq, want)
	}
	// The panel shows who is next without moving anything.
	m, _, _ := s.NextDuty(ctx, -100, "2030-02-01")
	if m.Name != "Ben" {
		t.Errorf("next after Anna's turn = %s", m.Name)
	}
	if again, _, _ := s.NextDuty(ctx, -100, "2030-02-01"); again.Name != "Ben" {
		t.Error("NextDuty must not advance the rotation")
	}
	if d, ok, _ := s.DutyFor(ctx, -100, "2030-01-15"); !ok || d.Name != "Anna" {
		t.Errorf("DutyFor = %+v %v", d, ok)
	}
}

func TestDutyWithoutMembersAndAfterLeaving(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	newGroupWith(t, s) // nobody
	if _, ok, _ := s.AssignDuty(ctx, -100, "2030-01-15"); ok {
		t.Error("a chat without members has no duty")
	}
	if _, ok, _ := s.NextDuty(ctx, -100, "2030-01-15"); ok {
		t.Error("nobody is next")
	}
	s.RotationJoin(ctx, -100, 1, "Anna")
	s.RotationJoin(ctx, -100, 2, "Ben")
	s.AssignDuty(ctx, -100, "2030-01-15") // Anna
	s.RotationLeave(ctx, -100, 1)
	// The day stays Anna's (name unknown now), the next day is Ben's.
	m, ok, _ := s.AssignDuty(ctx, -100, "2030-01-15")
	if !ok || m.UserID != 1 || m.Name != "" {
		t.Errorf("assigned day after leaving: %+v %v", m, ok)
	}
	if m, _, _ := s.AssignDuty(ctx, -100, "2030-01-18"); m.Name != "Ben" {
		t.Errorf("next day = %s", m.Name)
	}
}

func TestSkipPassesTheTurn(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	newGroupWith(t, s, "Anna", "Ben", "Carla")
	// Anna is next; skipping makes Ben next.
	if m, ok, err := s.RotationSkip(ctx, -100); err != nil || !ok || m.Name != "Ben" {
		t.Fatalf("skip: %+v %v %v", m, ok, err)
	}
	if m, _, _ := s.AssignDuty(ctx, -100, "2030-01-15"); m.Name != "Ben" {
		t.Errorf("duty after skip = %s", m.Name)
	}
	// Skip wraps around at the end.
	s.RotationSkip(ctx, -100) // Carla skipped -> Anna
	if m, _, _ := s.NextDuty(ctx, -100, "2030-01-18"); m.Name != "Anna" {
		t.Errorf("after wrapping = %s", m.Name)
	}
}

func TestPickNextWithGaps(t *testing.T) {
	ms := []Member{{UserID: 1, Position: 2}, {UserID: 2, Position: 5}, {UserID: 3, Position: 9}}
	for next, want := range map[int]int64{0: 1, 2: 1, 3: 2, 6: 3, 10: 1} {
		if m, _ := pickNext(ms, next); m.UserID != want {
			t.Errorf("pickNext(%d) = %d, want %d", next, m.UserID, want)
		}
	}
}
