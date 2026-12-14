// Package config reads the bot's settings from environment variables.
//
// Why environment variables: that is how Portainer and docker-compose pass
// settings to a container, and it keeps secrets (the bot token) out of the repo.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // embed the time zone database: the runtime image has no /usr/share/zoneinfo
)

// Defaults, also documented in .env.example.
const (
	DefaultDBPath  = "/data/muellbot.db"
	DefaultWebAddr = ":8080"
	DefaultTZ      = "Europe/Berlin"
)

// Config holds every setting the bot needs.
type Config struct {
	TelegramToken string
	AdminChatIDs  []int64
	DBPath        string
	LogLevel      slog.Level
	DefaultTZ     string // IANA name, e.g. "Europe/Berlin"
	// WebAddr is the listen address of the status page, e.g. ":8080".
	// Empty means the web interface is switched off.
	WebAddr string
}

// Lookup mirrors os.LookupEnv. Taking it as a parameter lets tests pass a
// fake environment instead of changing the real one.
type Lookup func(key string) (value string, ok bool)

// A Telegram bot token looks like "123456789:AAH-xyz_..." (digits, colon, secret).
var tokenPattern = regexp.MustCompile(`^\d+:[A-Za-z0-9_-]{20,}$`)

// Load reads and validates all settings. It collects every problem it finds, so
// the owner can fix them in one go instead of one restart per mistake.
//
// requireToken is false for the "healthcheck" subcommand, which needs only
// WEB_ADDR and DB_PATH and must not fail just because the token is missing.
func Load(lookup Lookup, requireToken bool) (Config, error) {
	var problems []string
	get := func(key string) string {
		v, _ := lookup(key)
		return strings.TrimSpace(v)
	}

	cfg := Config{
		TelegramToken: get("TELEGRAM_TOKEN"),
		DBPath:        get("DB_PATH"),
		DefaultTZ:     get("DEFAULT_TZ"),
	}

	if requireToken {
		switch {
		case cfg.TelegramToken == "":
			problems = append(problems, "TELEGRAM_TOKEN is not set (get it from @BotFather, see docs/01-botfather.md)")
		case !tokenPattern.MatchString(cfg.TelegramToken):
			// Never echo the token itself back, not even in an error message.
			problems = append(problems, "TELEGRAM_TOKEN does not look like a bot token (expected digits, a colon, then the secret)")
		}
	}

	if cfg.DBPath == "" {
		cfg.DBPath = DefaultDBPath
	}

	if cfg.DefaultTZ == "" {
		cfg.DefaultTZ = DefaultTZ
	}
	if _, err := time.LoadLocation(cfg.DefaultTZ); err != nil {
		problems = append(problems, fmt.Sprintf("DEFAULT_TZ %q is not a valid time zone name (example: Europe/Berlin)", cfg.DefaultTZ))
	}

	// WEB_ADDR: "not set" means the default, but an explicitly empty value switches the page off.
	if v, ok := lookup("WEB_ADDR"); ok {
		cfg.WebAddr = strings.TrimSpace(v)
	} else {
		cfg.WebAddr = DefaultWebAddr
	}

	level, err := parseLevel(get("LOG_LEVEL"))
	if err != nil {
		problems = append(problems, err.Error())
	}
	cfg.LogLevel = level

	ids, err := parseChatIDs(get("ADMIN_CHAT_IDS"))
	if err != nil {
		problems = append(problems, err.Error())
	}
	cfg.AdminChatIDs = ids

	if len(problems) > 0 {
		return Config{}, errors.New("invalid configuration:\n  - " + strings.Join(problems, "\n  - "))
	}
	return cfg, nil
}

func parseLevel(s string) (slog.Level, error) {
	switch strings.ToLower(s) {
	case "", "info":
		return slog.LevelInfo, nil
	case "debug":
		return slog.LevelDebug, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	}
	return slog.LevelInfo, fmt.Errorf("LOG_LEVEL %q is not valid (use debug, info, warn or error)", s)
}

// parseChatIDs reads a comma-separated list like "123456,-100987654".
// Group chat IDs are negative, so negative numbers are allowed.
func parseChatIDs(s string) ([]int64, error) {
	if s == "" {
		return nil, nil
	}
	var ids []int64
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		id, err := strconv.ParseInt(part, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("ADMIN_CHAT_IDS: %q is not a number (expected a comma-separated list like 123456,-100987654)", part)
		}
		ids = append(ids, id)
	}
	return ids, nil
}
