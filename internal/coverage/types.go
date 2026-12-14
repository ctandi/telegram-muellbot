// Package coverage is the hand-maintained registry of the areas the bot supports:
// which postal codes belong to which area, and for each bin who empties it and
// which data source (provider) delivers the dates (PLAN.md §3.6).
package coverage

import "github.com/ctandi/telegram-muellbot/internal/waste"

// Option is one way a bin can be served in an area. A bin with exactly one option
// needs no question to the user.
type Option struct {
	Operator string // who empties the bin, e.g. "Remondis" (shown to the user)
	Source   string // provider ID that delivers the dates, e.g. "aha"
	Hint     string // how to recognise it (only for bins with several options)
}

// Bin is one waste type in an area.
type Bin struct {
	Type    waste.Type
	Options []Option
}

// Area is one municipality (or group of them) the bot can serve.
type Area struct {
	ID             string            // "region-hannover-garbsen"
	Name           string            // "Garbsen"
	RegionalKeys   []string          // official municipality keys (Amtlicher Gemeindeschlüssel)
	ZIPs           []string          // postal codes, from zips.gen.toml
	ProviderParams map[string]string // per-provider presets, e.g. aha: gemeinde
	Bins           []Bin
}
