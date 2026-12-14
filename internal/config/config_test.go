package config

import (
	"log/slog"
	"strings"
	"testing"
)

// fakeEnv builds a Lookup from a map, so tests never touch the real environment.
func fakeEnv(m map[string]string) Lookup {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

const goodToken = "123456789:AAH-abcdefghijklmnopqrstuvwxyz_0123"

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(fakeEnv(map[string]string{"TELEGRAM_TOKEN": goodToken}), true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.DBPath != DefaultDBPath || cfg.WebAddr != DefaultWebAddr || cfg.DefaultTZ != DefaultTZ {
		t.Errorf("defaults not applied: %+v", cfg)
	}
	if cfg.LogLevel != slog.LevelInfo {
		t.Errorf("log level = %v, want info", cfg.LogLevel)
	}
	if len(cfg.AdminChatIDs) != 0 {
		t.Errorf("admin ids = %v, want none", cfg.AdminChatIDs)
	}
}

func TestLoadAllValues(t *testing.T) {
	cfg, err := Load(fakeEnv(map[string]string{
		"TELEGRAM_TOKEN": goodToken,
		"ADMIN_CHAT_IDS": "42, -100123 ,",
		"DB_PATH":        "/tmp/x.db",
		"LOG_LEVEL":      "DEBUG",
		"DEFAULT_TZ":     "Europe/London",
		"WEB_ADDR":       "0.0.0.0:9000",
	}), true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(cfg.AdminChatIDs) != 2 || cfg.AdminChatIDs[0] != 42 || cfg.AdminChatIDs[1] != -100123 {
		t.Errorf("admin ids = %v", cfg.AdminChatIDs)
	}
	if cfg.DBPath != "/tmp/x.db" || cfg.LogLevel != slog.LevelDebug || cfg.WebAddr != "0.0.0.0:9000" || cfg.DefaultTZ != "Europe/London" {
		t.Errorf("unexpected config: %+v", cfg)
	}
}

// An explicitly empty WEB_ADDR switches the web interface off,
// which is different from "not set" (= default).
func TestWebAddrEmptyMeansOff(t *testing.T) {
	cfg, err := Load(fakeEnv(map[string]string{"TELEGRAM_TOKEN": goodToken, "WEB_ADDR": ""}), true)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.WebAddr != "" {
		t.Errorf("WebAddr = %q, want empty (off)", cfg.WebAddr)
	}
}

func TestHealthcheckDoesNotNeedToken(t *testing.T) {
	if _, err := Load(fakeEnv(nil), false); err != nil {
		t.Fatalf("healthcheck config must not require a token: %v", err)
	}
}

func TestProblemsAreCollectedAndTokenIsNeverEchoed(t *testing.T) {
	// Too short after the colon to be a real token, so it must be rejected, and must not be printed.
	secret := "999:short-secret"
	_, err := Load(fakeEnv(map[string]string{
		"TELEGRAM_TOKEN": secret,
		"ADMIN_CHAT_IDS": "abc",
		"LOG_LEVEL":      "loud",
		"DEFAULT_TZ":     "Mars/Olympus",
	}), true)
	if err == nil {
		t.Fatal("expected an error")
	}
	msg := err.Error()
	for _, want := range []string{"TELEGRAM_TOKEN", "ADMIN_CHAT_IDS", "LOG_LEVEL", "DEFAULT_TZ"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error should mention %s, got:\n%s", want, msg)
		}
	}
	if strings.Contains(msg, secret) || strings.Contains(msg, "short-secret") {
		t.Errorf("error message leaks the token:\n%s", msg)
	}
}

func TestMissingToken(t *testing.T) {
	_, err := Load(fakeEnv(nil), true)
	if err == nil || !strings.Contains(err.Error(), "TELEGRAM_TOKEN is not set") {
		t.Errorf("want a 'not set' error, got %v", err)
	}
}
