package waste

import "testing"

func TestBitsAreUniqueAndFitTheDefaultMask(t *testing.T) {
	seen := 0
	for _, ty := range All {
		if seen&ty.Bit() != 0 {
			t.Fatalf("bit of %s used twice", ty.Key())
		}
		seen |= ty.Bit()
	}
	if seen != AllMask || AllMask != 255 {
		t.Fatalf("AllMask = %d, bits seen = %d; the database default is 255", AllMask, seen)
	}
}

func TestRoundTrips(t *testing.T) {
	for _, ty := range All {
		if got, ok := FromBit(ty.Bit()); !ok || got != ty {
			t.Errorf("FromBit(%d) = %v,%v", ty.Bit(), got, ok)
		}
		if got, ok := FromKey(ty.Key()); !ok || got != ty {
			t.Errorf("FromKey(%q) = %v,%v", ty.Key(), got, ok)
		}
	}
	if _, ok := FromBit(3); ok {
		t.Error("FromBit(3) must fail: two bits")
	}
	if got := Types(Mask(Paper, Residual)); len(got) != 2 || got[0] != Residual || got[1] != Paper {
		t.Errorf("Types = %v, want display order [Residual Paper]", got)
	}
}
