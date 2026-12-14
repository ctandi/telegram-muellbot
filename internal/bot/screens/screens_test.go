package screens

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"
)

// Run "make golden" after changing a screen on purpose. It rewrites the files
// in testdata/ so you can review the change in git before committing it.
var update = flag.Bool("update", false, "rewrite the golden files")

func render(t *testing.T, s Screen) []byte {
	t.Helper()
	out, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(out, '\n')
}

func checkGolden(t *testing.T, name string, s Screen) {
	t.Helper()
	got := render(t, s)
	path := filepath.Join("testdata", name+".golden")
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("missing golden file %s (run make golden): %v", path, err)
	}
	if string(got) != string(want) {
		t.Errorf("screen %q changed.\n--- got ---\n%s\n--- want ---\n%s\nIf this was intended, run make golden.", name, got, want)
	}
}

func TestWelcomeGerman(t *testing.T)  { checkGolden(t, "welcome_de", Welcome("de", true)) }
func TestWelcomeEnglish(t *testing.T) { checkGolden(t, "welcome_en", Welcome("en", true)) }
func TestWelcomeInGroupHasNoButton(t *testing.T) {
	checkGolden(t, "welcome_de_group", Welcome("de", false))
}
func TestHelpGerman(t *testing.T)  { checkGolden(t, "help_de", Help("de", false)) }
func TestHelpEnglish(t *testing.T) { checkGolden(t, "help_en", Help("en", false)) }

// Telegram rejects callback data longer than 64 bytes.
func TestCallbackDataFitsTelegramLimit(t *testing.T) {
	for _, lang := range []string{"de", "en"} {
		for _, row := range Welcome(lang, true).Keyboard.InlineKeyboard {
			for _, b := range row {
				if len(b.CallbackData) > 64 || b.CallbackData == "" {
					t.Errorf("callback data %q is empty or longer than 64 bytes", b.CallbackData)
				}
			}
		}
	}
}

// The switch button must lead to the other language, never to the current one.
func TestSwitchButtonLeadsToTheOtherLanguage(t *testing.T) {
	if got := Welcome("de", true).Keyboard.InlineKeyboard[1][0].CallbackData; got != "set:lang:en" {
		t.Errorf("German welcome offers %q, want set:lang:en", got)
	}
	if got := Welcome("en", true).Keyboard.InlineKeyboard[1][0].CallbackData; got != "set:lang:de" {
		t.Errorf("English welcome offers %q, want set:lang:de", got)
	}
}
