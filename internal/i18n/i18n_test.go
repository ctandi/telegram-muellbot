package i18n

import (
	"sort"
	"strings"
	"testing"
)

// Both languages must have exactly the same keys. A text that exists in only
// one language would show the German fallback (or the raw key) to some users.
func TestBothLanguagesHaveTheSameKeys(t *testing.T) {
	de, en := Keys("de"), Keys("en")
	sort.Strings(de)
	sort.Strings(en)
	inEn := map[string]bool{}
	for _, k := range en {
		inEn[k] = true
	}
	inDe := map[string]bool{}
	for _, k := range de {
		inDe[k] = true
		if !inEn[k] {
			t.Errorf("key %q exists in de.toml but not in en.toml", k)
		}
	}
	for _, k := range en {
		if !inDe[k] {
			t.Errorf("key %q exists in en.toml but not in de.toml", k)
		}
	}
	if len(de) == 0 {
		t.Error("no texts loaded")
	}
}

// A translator must not rename or drop a placeholder in one language only.
func TestPlaceholdersMatchBetweenLanguages(t *testing.T) {
	for _, key := range Keys("de") {
		de, en := Placeholders("de", key), Placeholders("en", key)
		sort.Strings(de)
		sort.Strings(en)
		if strings.Join(de, ",") != strings.Join(en, ",") {
			t.Errorf("key %q: placeholders differ: de=%v en=%v", key, de, en)
		}
	}
}

func TestNoEmptyTexts(t *testing.T) {
	for _, lang := range Languages {
		for _, key := range Keys(lang) {
			if strings.TrimSpace(T(lang, key)) == "" {
				t.Errorf("%s: key %q is empty", lang, key)
			}
		}
	}
}

func TestTReplacesPlaceholders(t *testing.T) {
	catalogs["de"]["_test"] = "Hallo {name}, du bist {name}!"
	catalogs["en"]["_test"] = "Hello {name}"
	defer delete(catalogs["de"], "_test")
	defer delete(catalogs["en"], "_test")

	if got := T("de", "_test", "name", "Anna"); got != "Hallo Anna, du bist Anna!" {
		t.Errorf("got %q", got)
	}
	if got := T("en", "_test", "name", "Ben"); got != "Hello Ben" {
		t.Errorf("got %q", got)
	}
	// An odd number of arguments is a bug in the caller: return the text unchanged instead of guessing.
	if got := T("en", "_test", "name"); got != "Hello {name}" {
		t.Errorf("odd args: got %q", got)
	}
}

func TestFallbackToGermanThenToKey(t *testing.T) {
	catalogs["de"]["_only_de"] = "nur deutsch"
	defer delete(catalogs["de"], "_only_de")

	if got := T("en", "_only_de"); got != "nur deutsch" {
		t.Errorf("fallback to German failed: %q", got)
	}
	if got := T("fr", "_only_de"); got != "nur deutsch" {
		t.Errorf("unknown language should fall back to German: %q", got)
	}
	if got := T("en", "_does_not_exist"); got != "_does_not_exist" {
		t.Errorf("missing key should return the key itself: %q", got)
	}
}

func TestValid(t *testing.T) {
	if !Valid("de") || !Valid("en") || Valid("fr") || Valid("") {
		t.Error("Valid() gives wrong answers")
	}
}
