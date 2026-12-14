package coverage

import (
	_ "embed"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/ctandi/telegram-muellbot/internal/waste"
)

// Two files, on purpose (PLAN.md §3.6): coverage.toml is edited by hand and keeps its
// comments; zips.gen.toml is rewritten by `make coverage-data` and is never edited.
//
//go:embed coverage.toml
var coverageTOML string

//go:embed zips.gen.toml
var zipsTOML string

var (
	zipRe = regexp.MustCompile(`^[0-9]{5}$`)
	// An official municipality key (Amtlicher Gemeindeschlüssel) has 8 digits.
	keyRe = regexp.MustCompile(`^[0-9]{8}$`)
)

// requiredBins must exist in every area: a household without one of these three could
// not be served at all (PLAN.md §3.6 tests).
var requiredBins = []waste.Type{waste.Residual, waste.Paper, waste.Packaging}

// Registry is the loaded and validated coverage. It is read-only after Load, so it can
// be shared between goroutines without locking.
type Registry struct {
	areas []Area
	byID  map[string]int
	byZIP map[string][]int
}

// rawFile mirrors the TOML structure of coverage.toml. It is separate from Area so the
// file format (strings) can differ from the program types (waste.Type).
type rawFile struct {
	Areas []rawArea `toml:"area"`
}

type rawArea struct {
	ID             string            `toml:"id"`
	Name           string            `toml:"name"`
	RegionalKeys   []string          `toml:"regional_keys"`
	ProviderParams map[string]string `toml:"provider_params"`
	Bins           []rawBin          `toml:"bin"`
}

type rawBin struct {
	Type    string      `toml:"type"`
	Options []rawOption `toml:"options"`
}

type rawOption struct {
	Operator string `toml:"operator"`
	Source   string `toml:"source"`
	Hint     string `toml:"hint"`
}

type rawZIPs struct {
	ZIPs map[string][]string `toml:"zips"`
}

// Definitions parses and validates only the hand-edited coverage.toml (no postal codes).
// `make coverage-data` needs exactly this: it reads the municipality keys from here to
// know what to cut out of the street data, and zips.gen.toml does not exist yet on
// the first run.
func Definitions() ([]Area, error) {
	return parseDefinitions(coverageTOML)
}

// Load reads both embedded files, checks them against each other and builds the lookups.
// Every mistake is reported with the area it belongs to, so it can be fixed without
// guessing; the bot refuses to start on a broken registry rather than serving wrong data.
func Load() (*Registry, error) {
	return load(coverageTOML, zipsTOML)
}

func load(coverageData, zipsData string) (*Registry, error) {
	areas, err := parseDefinitions(coverageData)
	if err != nil {
		return nil, err
	}
	var z rawZIPs
	md, err := toml.Decode(zipsData, &z)
	if err != nil {
		return nil, fmt.Errorf("coverage: zips.gen.toml: %w", err)
	}
	if u := md.Undecoded(); len(u) > 0 {
		return nil, fmt.Errorf("coverage: zips.gen.toml: unknown key %q", u[0].String())
	}

	r := &Registry{areas: areas, byID: map[string]int{}, byZIP: map[string][]int{}}
	for i := range areas {
		r.byID[areas[i].ID] = i
	}
	// Sorted so that error messages (and the loop order) are deterministic.
	ids := make([]string, 0, len(z.ZIPs))
	for id := range z.ZIPs {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		i, ok := r.byID[id]
		if !ok {
			return nil, fmt.Errorf("coverage: zips.gen.toml lists area %q, which is not in coverage.toml (run make coverage-data)", id)
		}
		zips := slices.Clone(z.ZIPs[id])
		slices.Sort(zips)
		zips = slices.Compact(zips)
		for _, zip := range zips {
			if !zipRe.MatchString(zip) {
				return nil, fmt.Errorf("coverage: area %q: %q is not a valid postal code (5 digits)", id, zip)
			}
		}
		areas[i].ZIPs = zips
	}
	for i := range areas {
		if len(areas[i].ZIPs) == 0 {
			return nil, fmt.Errorf("coverage: area %q has no postal codes in zips.gen.toml (run make coverage-data)", areas[i].ID)
		}
		// byZIP keeps the order of coverage.toml, so ByZIP results are stable.
		for _, zip := range areas[i].ZIPs {
			r.byZIP[zip] = append(r.byZIP[zip], i)
		}
	}
	return r, nil
}

func parseDefinitions(data string) ([]Area, error) {
	var f rawFile
	md, err := toml.Decode(data, &f)
	if err != nil {
		return nil, fmt.Errorf("coverage: coverage.toml: %w", err)
	}
	// A typo like "regional_key" would otherwise silently be ignored.
	if u := md.Undecoded(); len(u) > 0 {
		return nil, fmt.Errorf("coverage: coverage.toml: unknown key %q (typo?)", u[0].String())
	}
	if len(f.Areas) == 0 {
		return nil, fmt.Errorf("coverage: coverage.toml has no areas")
	}

	seen := map[string]bool{}
	areas := make([]Area, 0, len(f.Areas))
	for i, ra := range f.Areas {
		if ra.ID == "" {
			return nil, fmt.Errorf("coverage: area #%d has no id", i+1)
		}
		if seen[ra.ID] {
			return nil, fmt.Errorf("coverage: duplicate area id %q", ra.ID)
		}
		seen[ra.ID] = true
		if strings.TrimSpace(ra.Name) == "" {
			return nil, fmt.Errorf("coverage: area %q has no name", ra.ID)
		}
		if len(ra.RegionalKeys) == 0 {
			return nil, fmt.Errorf("coverage: area %q has no regional_keys", ra.ID)
		}
		for _, k := range ra.RegionalKeys {
			if !keyRe.MatchString(k) {
				return nil, fmt.Errorf("coverage: area %q: regional key %q must have 8 digits", ra.ID, k)
			}
		}
		a := Area{ID: ra.ID, Name: ra.Name, RegionalKeys: ra.RegionalKeys, ProviderParams: ra.ProviderParams}
		have := map[waste.Type]bool{}
		for _, rb := range ra.Bins {
			t, ok := waste.FromKey(rb.Type)
			if !ok {
				return nil, fmt.Errorf("coverage: area %q: unknown waste type %q", ra.ID, rb.Type)
			}
			if have[t] {
				return nil, fmt.Errorf("coverage: area %q: bin %q is listed twice", ra.ID, rb.Type)
			}
			have[t] = true
			if len(rb.Options) == 0 {
				return nil, fmt.Errorf("coverage: area %q: bin %q has no options", ra.ID, rb.Type)
			}
			b := Bin{Type: t}
			for _, ro := range rb.Options {
				if ro.Operator == "" || ro.Source == "" {
					return nil, fmt.Errorf("coverage: area %q: bin %q: every option needs operator and source", ra.ID, rb.Type)
				}
				b.Options = append(b.Options, Option{Operator: ro.Operator, Source: ro.Source, Hint: ro.Hint})
			}
			if len(b.Options) > 1 {
				// With several options the user has to tell them apart (PLAN.md §3.6).
				for _, o := range b.Options {
					if o.Hint == "" {
						return nil, fmt.Errorf("coverage: area %q: bin %q has several options, so each needs a hint", ra.ID, rb.Type)
					}
				}
			}
			a.Bins = append(a.Bins, b)
		}
		for _, t := range requiredBins {
			if !have[t] {
				return nil, fmt.Errorf("coverage: area %q has no %q bin (residual, paper and packaging are required)", ra.ID, t.Key())
			}
		}
		areas = append(areas, a)
	}
	return areas, nil
}

// Areas returns all areas in the order of coverage.toml. The slice is a copy, but the
// maps and slices inside each Area are shared: treat them as read-only.
func (r *Registry) Areas() []Area {
	return slices.Clone(r.areas)
}

// ByID finds an area by its stable id.
func (r *Registry) ByID(id string) (Area, bool) {
	i, ok := r.byID[id]
	if !ok {
		return Area{}, false
	}
	return r.areas[i], true
}

// ByZIP returns every area that contains the postal code. Usually that is one, but a
// postal code can span several municipalities (30179 is both Hannover and Langenhagen),
// and then the wizard asks the user with buttons. An empty result means "not covered"
// and leads to the city request flow (PLAN.md §4.8).
func (r *Registry) ByZIP(zip string) []Area {
	idx := r.byZIP[zip]
	if len(idx) == 0 {
		return nil
	}
	out := make([]Area, len(idx))
	for i, n := range idx {
		out[i] = r.areas[n]
	}
	return out
}
