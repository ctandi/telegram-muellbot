package coverage

import (
	"regexp"
	"strings"
	"testing"

	"github.com/ctandi/telegram-muellbot/internal/waste"
)

func mustLoad(t *testing.T) *Registry {
	t.Helper()
	r, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestLoadRealRegistry(t *testing.T) {
	r := mustLoad(t)
	areas := r.Areas()
	if len(areas) != 23 {
		t.Fatalf("%d areas, want Hannover + 20 municipalities + Hamburg + Braunschweig = 23", len(areas))
	}
	zipRe := regexp.MustCompile(`^[0-9]{5}$`)
	for _, a := range areas {
		if len(a.ZIPs) == 0 {
			t.Errorf("%s: no postal codes", a.ID)
		}
		for _, z := range a.ZIPs {
			if !zipRe.MatchString(z) {
				t.Errorf("%s: invalid postal code %q", a.ID, z)
			}
		}
		for _, typ := range []waste.Type{waste.Residual, waste.Paper, waste.Packaging} {
			found := false
			for _, b := range a.Bins {
				if b.Type == typ {
					found = len(b.Options) > 0
				}
			}
			if !found {
				t.Errorf("%s: no %s bin", a.ID, typ.Key())
			}
		}
		// Only the aha areas carry aha's municipality name; Hamburg and Braunschweig use other services.
		if a.ID != "hamburg" && a.ID != "braunschweig" && a.ProviderParams["gemeinde"] == "" {
			t.Errorf("%s: aha needs provider_params.gemeinde", a.ID)
		}
		if got, ok := r.ByID(a.ID); !ok || got.ID != a.ID {
			t.Errorf("ByID(%q) failed", a.ID)
		}
	}
	if _, ok := r.ByID("atlantis"); ok {
		t.Error("ByID found an area that does not exist")
	}
}

// Every postal code listed in zips.gen.toml must belong to an area of coverage.toml.
// Load already refuses a stray id; this test also proves the check works.
func TestZIPFileOnlyNamesExistingAreas(t *testing.T) {
	_, err := load(coverageTOML, "[zips]\nnowhere = [\"30159\"]\n")
	if err == nil || !strings.Contains(err.Error(), "nowhere") {
		t.Errorf("err = %v, want an error naming the unknown area", err)
	}
}

func TestByZIP(t *testing.T) {
	r := mustLoad(t)
	got := r.ByZIP("30159")
	if len(got) != 1 || got[0].ID != "hannover" {
		t.Fatalf("ByZIP(30159) = %+v, want Hannover", got)
	}
	// 30179 straddles the border of Hannover and Langenhagen.
	got = r.ByZIP("30179")
	ids := map[string]bool{}
	for _, a := range got {
		ids[a.ID] = true
	}
	if len(got) != 2 || !ids["hannover"] || !ids["region-hannover-langenhagen"] {
		t.Errorf("ByZIP(30179) = %v, want Hannover and Langenhagen", ids)
	}
	if got := r.ByZIP("20095"); len(got) != 1 || got[0].ID != "hamburg" {
		t.Errorf("ByZIP(20095) = %+v, want Hamburg", got)
	}
	if got := r.ByZIP("38100"); len(got) != 1 || got[0].ID != "braunschweig" {
		t.Errorf("ByZIP(38100) = %+v, want Braunschweig", got)
	}
	if got := r.ByZIP("80331"); got != nil {
		t.Errorf("Munich is not covered, got %+v", got)
	}
	if got := r.ByZIP(""); got != nil {
		t.Errorf("empty postal code gave %+v", got)
	}
}

func TestPackagingOperators(t *testing.T) {
	r := mustLoad(t)
	for _, a := range r.Areas() {
		if a.ID == "hamburg" || a.ID == "braunschweig" {
			continue // own tests below: other services, not aha
		}
		for _, b := range a.Bins {
			for _, o := range b.Options {
				want := "aha"
				if b.Type == waste.Packaging && a.ID != "hannover" {
					want = "Remondis" // PLAN.md §3.6/§3.8: Remondis empties them, aha still delivers the dates
				}
				if o.Operator != want || o.Source != "aha" {
					t.Errorf("%s/%s: operator %q source %q, want %q/aha", a.ID, b.Type.Key(), o.Operator, o.Source, want)
				}
			}
		}
	}
}

// Hamburg has one service for everything; Braunschweig has two services for
// the paper bin (ALBA and Cederbaum) and ALBA for the rest (PLAN.md §3.6/§3.7).
func TestHamburgAndBraunschweigServices(t *testing.T) {
	r := mustLoad(t)
	byID := map[string]Area{}
	for _, a := range r.Areas() {
		byID[a.ID] = a
	}
	hh, ok := byID["hamburg"]
	if !ok {
		t.Fatal("no Hamburg area")
	}
	for _, b := range hh.Bins {
		if len(b.Options) != 1 || b.Options[0].Source != "srh" {
			t.Errorf("hamburg/%s: options %+v, want exactly one with source srh", b.Type.Key(), b.Options)
		}
	}
	bs, ok := byID["braunschweig"]
	if !ok {
		t.Fatal("no Braunschweig area")
	}
	for _, b := range bs.Bins {
		var sources []string
		for _, o := range b.Options {
			sources = append(sources, o.Source)
		}
		want := "alba_bs"
		if b.Type == waste.Paper {
			want = "alba_bs+cederbaum_bs"
		}
		if got := strings.Join(sources, "+"); got != want {
			t.Errorf("braunschweig/%s: sources %q, want %q", b.Type.Key(), got, want)
		}
	}
}

func TestDefinitionsNeedNoZIPs(t *testing.T) {
	areas, err := Definitions()
	if err != nil {
		t.Fatal(err)
	}
	if len(areas) != 23 || len(areas[0].ZIPs) != 0 || len(areas[0].RegionalKeys) == 0 {
		t.Errorf("unexpected definitions: %d areas, first %+v", len(areas), areas[0])
	}
}

// valid is a minimal registry the validation tests break one rule at a time.
const valid = `
[[area]]
id = "a"
name = "A"
regional_keys = ["03241001"]
  [[area.bin]]
  type = "residual"
  options = [{ operator = "x", source = "x" }]
  [[area.bin]]
  type = "paper"
  options = [{ operator = "x", source = "x" }]
  [[area.bin]]
  type = "packaging"
  options = [{ operator = "x", source = "x" }]
`
const validZIPs = "[zips]\na = [\"30159\"]\n"

func TestValidation(t *testing.T) {
	if _, err := load(valid, validZIPs); err != nil {
		t.Fatalf("the base case must be valid: %v", err)
	}
	tests := []struct {
		name, coverage, zips, wantErr string
	}{
		{"bad postal code", valid, "[zips]\na = [\"3015\"]\n", "not a valid postal code"},
		{"letters in postal code", valid, "[zips]\na = [\"30A59\"]\n", "not a valid postal code"},
		{"no postal codes", valid, "[zips]\n", "no postal codes"},
		{"unknown waste type", strings.Replace(valid, `"paper"`, `"plastic"`, 1), validZIPs, `unknown waste type "plastic"`},
		{"missing paper", strings.Replace(valid, `"paper"`, `"bio"`, 1), validZIPs, `no "paper" bin`},
		{"missing residual", strings.Replace(valid, `"residual"`, `"bio"`, 1), validZIPs, `no "residual" bin`},
		{"missing packaging", strings.Replace(valid, `"packaging"`, `"glass"`, 1), validZIPs, `no "packaging" bin`},
		{"duplicate id", valid + strings.Replace(valid, "[[area]]", "[[area]]", 1), validZIPs, "duplicate area id"},
		{"bin without options", strings.Replace(valid, `options = [{ operator = "x", source = "x" }]`, `options = []`, 1), validZIPs, "no options"},
		{"option without source", strings.Replace(valid, `source = "x"`, `source = ""`, 1), validZIPs, "operator and source"},
		{"bad regional key", strings.Replace(valid, "03241001", "0324", 1), validZIPs, "8 digits"},
		{"no regional key", strings.Replace(valid, `regional_keys = ["03241001"]`, "", 1), validZIPs, "no regional_keys"},
		{"typo in key name", strings.Replace(valid, "regional_keys", "regional_key", 1), validZIPs, "unknown key"},
		{"unknown key in zips file", valid, "[zips]\na = [\"30159\"]\n[extra]\nb = 1\n", "unknown key"},
		{"duplicate bin", strings.Replace(valid, `"paper"`, `"residual"`, 1), validZIPs, "listed twice"},
		{"several options without hint", strings.Replace(valid, `options = [{ operator = "x", source = "x" }]`,
			`options = [{ operator = "x", source = "x" }, { operator = "y", source = "y" }]`, 1), validZIPs, "needs a hint"},
		{"not toml", "[[area", validZIPs, "coverage.toml"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := load(tc.coverage, tc.zips)
			if err == nil {
				t.Fatalf("expected an error containing %q", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error %q does not contain %q", err, tc.wantErr)
			}
		})
	}
}
