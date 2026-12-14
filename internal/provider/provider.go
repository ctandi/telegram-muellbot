// Package provider defines what every city adapter (aha, SRH, ALBA, Cederbaum) offers
// to the rest of the bot (PLAN.md §3.1). The bot contains no city-specific logic: it
// only renders the steps a provider returns.
package provider

import (
	"context"
	"errors"

	"github.com/ctandi/telegram-muellbot/internal/coverage"
	"github.com/ctandi/telegram-muellbot/internal/waste"
)

// NormalizedAddress is what the bot hands to every provider: the street and
// house number the user confirmed against the street index (PLAN.md §3.9).
type NormalizedAddress struct {
	ZIP          string
	Municipality string // as in the street index, e.g. "Hannover"
	Street       string // spelled the way the street index spells it
	HouseNumber  string // digits only, e.g. "12"
	Suffix       string // e.g. "a" (may be empty)
}

// Address is a resolved address inside one provider. Neighbours who share a
// schedule share the same Key, so the database stores their dates only once.
type Address struct {
	Provider string
	Key      string            // address_key: "<provider>:<schedule id>", e.g. "aha:hannover:4711:ladeort42"
	Params   map[string]string // everything Fetch needs, stored as JSON in addresses.params_json
	Label    string            // "Trammplatz 2, Hannover": shown to the owner of this address only
	City     string            // municipality, for the statistics ("Garbsen")
}

// Pickup is one collection of one bin on one day.
type Pickup struct {
	Day      string     // local date "YYYY-MM-DD" (the same format as the database)
	Type     waste.Type // normalized; Other for labels we don't know
	RawLabel string     // original label from the website
	Shifted  bool       // moved because of a public holiday
}

// StepKind says how the bot should ask the user.
type StepKind int

const (
	StepDone   StepKind = iota // nothing left to ask
	StepChoice                 // pick one of Options (inline keyboard)
)

// Step is one follow-up question from a provider.
type Step struct {
	Kind    StepKind
	ID      string   // identifies the question, e.g. "ladeort"
	Options []Option // for StepChoice
}

// Option is one answer the user can pick. The bot stores the list in the wizard
// session and puts only the index into the button (callback data is limited to 64 bytes).
type Option struct {
	ID    string // value the provider wants back
	Label string // shown on the button
}

// Answer is the user's reply to one Step.
type Answer struct {
	StepID   string
	OptionID string
}

// Provider is one data source.
type Provider interface {
	ID() string
	DisplayName(lang string) string

	// Resolve matches the confirmed street + house number to this provider's address.
	// It returns 0 candidates (not found), 1 (resolved), or several (the user must pick,
	// e.g. several streets with similar names). Candidates may still need NextStep answers.
	Resolve(ctx context.Context, area coverage.Area, a NormalizedAddress) ([]Address, error)

	// NextStep asks what is still missing after Resolve (aha: the collection point "Ladeort").
	// answers holds everything the user already chose. It returns a Step with Kind StepDone
	// and the final Address once nothing is left to ask.
	NextStep(ctx context.Context, area coverage.Area, addr Address, answers []Answer) (Step, Address, error)

	// SearchStreets is the fallback for "Nicht dabei": the provider's own street list,
	// for streets missing from the public street index. Returns street names as the provider spells them.
	SearchStreets(ctx context.Context, area coverage.Area, query string) ([]string, error)

	// Fetch loads the pickups for one resolved address from the provider's website.
	// Only called by the refresh code, never while a reminder is sent (PLAN.md §3.5).
	Fetch(ctx context.Context, addr Address) ([]Pickup, error)
}

// BulkFetcher is implemented by providers whose ONE request returns the dates of every address
// (Cederbaum's page holds all streets). The refresh planner then fetches such a provider once a
// day as a unit instead of once per address (PLAN.md §3.5). Fetch still works for a single address
// (the wizard needs the dates at once when somebody sets up).
type BulkFetcher interface {
	// FetchAll returns the pickups of every address the provider knows, keyed by Address.Key.
	FetchAll(ctx context.Context) (map[string][]Pickup, error)
}

// ErrNotFound is returned when a provider has no such address at all.
var ErrNotFound = errors.New("address not found")

// StreetCache lets an adapter keep a provider's street lists between restarts
// (table street_cache). The store implements it. A nil cache means "no caching".
type StreetCache interface {
	// Get returns the cached JSON and the unix time it was stored; ok is false on a miss.
	GetStreetCache(ctx context.Context, provider, scope string) (data string, fetchedAt int64, ok bool, err error)
	PutStreetCache(ctx context.Context, provider, scope, data string, fetchedAt int64) error
}
