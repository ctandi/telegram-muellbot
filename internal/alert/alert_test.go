package alert

import (
	"testing"
	"time"
)

func TestSameAlertIsSentOncePerHour(t *testing.T) {
	now := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	var got []int64
	a := New([]int64{1, 2}, func(id int64, text string) { got = append(got, id) }, func() time.Time { return now })

	a.Notify("aha down")
	a.Notify("aha down") // same text: dropped
	if len(got) != 2 {
		t.Fatalf("sent to %v, want both admin chats exactly once", got)
	}
	a.Notify("another problem")
	if len(got) != 4 {
		t.Errorf("a different text must go out: %v", got)
	}
	now = now.Add(61 * time.Minute)
	a.Notify("aha down")
	if len(got) != 6 {
		t.Errorf("after an hour the alert may be repeated: %v", got)
	}
}

func TestNoAdminsOrNilAlerterDoesNothing(t *testing.T) {
	var nilAlerter *Alerter
	nilAlerter.Notify("x") // must not panic
	called := false
	New(nil, func(int64, string) { called = true }, nil).Notify("x")
	if called {
		t.Error("without admin chats nothing is sent")
	}
}
