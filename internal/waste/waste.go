// Package waste defines the kinds of bins ("waste types") that every part of the bot
// agrees on: the providers translate their own labels into these types, the database
// stores them as bit flags (types_mask / type_bit), and the screens show the same
// emoji for each type everywhere (PLAN.md §4.1).
package waste

// Type is a normalized waste type. Its value is the bit position used in the database
// (type_bit = 1 << Type, types_mask = several bits OR-ed together).
type Type uint8

const (
	Residual      Type = iota // ⚫ Restmüll
	Bio                       // 🟤 Biotonne
	Paper                     // 🔵 Papier
	Packaging                 // 🟡 Gelbe Tonne / Gelber Sack (LVP)
	Glass                     // 🟢 Glas
	ChristmasTree             // 🎄 Weihnachtsbaum
	Leaves                    // 🍂 Laubsäcke
	Other                     // 🗑️ anything we don't know yet (keeps the provider's raw label)
	numTypes
)

// All lists every type in display order.
var All = []Type{Residual, Bio, Paper, Packaging, Glass, ChristmasTree, Leaves, Other}

// AllMask has every bit set. It is the default for "all bins" (chats.types_mask = 255).
const AllMask = 1<<uint(numTypes) - 1

// Bit returns the single-bit mask of the type.
func (t Type) Bit() int { return 1 << uint(t) }

// FromBit converts a single bit back into a Type. ok is false if the value is not
// exactly one known bit.
func FromBit(bit int) (Type, bool) {
	for _, t := range All {
		if t.Bit() == bit {
			return t, true
		}
	}
	return Other, false
}

// Mask combines types into one mask.
func Mask(types ...Type) int {
	m := 0
	for _, t := range types {
		m |= t.Bit()
	}
	return m
}

// Types returns the types contained in a mask, in display order.
func Types(mask int) []Type {
	var out []Type
	for _, t := range All {
		if mask&t.Bit() != 0 {
			out = append(out, t)
		}
	}
	return out
}

// Key is the stable machine name (used in callback data and i18n keys).
func (t Type) Key() string {
	switch t {
	case Residual:
		return "residual"
	case Bio:
		return "bio"
	case Paper:
		return "paper"
	case Packaging:
		return "packaging"
	case Glass:
		return "glass"
	case ChristmasTree:
		return "christmas_tree"
	case Leaves:
		return "leaves"
	}
	return "other"
}

// FromKey is the reverse of Key. Unknown keys give Other and ok=false.
func FromKey(key string) (Type, bool) {
	for _, t := range All {
		if t.Key() == key {
			return t, true
		}
	}
	return Other, false
}

// Emoji is the same for every screen (PLAN.md §4.1).
func (t Type) Emoji() string {
	switch t {
	case Residual:
		return "⚫"
	case Bio:
		return "🟤"
	case Paper:
		return "🔵"
	case Packaging:
		return "🟡"
	case Glass:
		return "🟢"
	case ChristmasTree:
		return "🎄"
	case Leaves:
		return "🍂"
	}
	return "🗑️"
}

// Name is the display name in "de" or "en" (anything else falls back to German).
// For Other the caller should show the provider's raw label instead.
func (t Type) Name(lang string) string {
	en := lang == "en"
	switch t {
	case Residual:
		if en {
			return "General waste"
		}
		return "Restmüll"
	case Bio:
		if en {
			return "Organic waste"
		}
		return "Biotonne"
	case Paper:
		if en {
			return "Paper"
		}
		return "Papier"
	case Packaging:
		if en {
			return "Packaging (yellow bin)"
		}
		return "Gelbe Tonne / Gelber Sack"
	case Glass:
		if en {
			return "Glass"
		}
		return "Glas"
	case ChristmasTree:
		if en {
			return "Christmas tree"
		}
		return "Weihnachtsbaum"
	case Leaves:
		if en {
			return "Leaf bags"
		}
		return "Laubsäcke"
	}
	if en {
		return "Other"
	}
	return "Sonstiges"
}
