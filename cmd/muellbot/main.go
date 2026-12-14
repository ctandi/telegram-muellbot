// Command muellbot is the Tonnen-Ticker Telegram bot.
//
// Usage:
//
//	muellbot               start the bot (this is what the Docker container runs)
//	muellbot healthcheck   exit 0 if the running bot is healthy, 1 if not (used by Docker)
//	muellbot version       print the version
//	muellbot seed          fill the database with fake chats for load tests (see seed.go)
package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	tg "github.com/go-telegram/bot"

	"github.com/ctandi/telegram-muellbot/internal/alert"
	"github.com/ctandi/telegram-muellbot/internal/bot"
	"github.com/ctandi/telegram-muellbot/internal/config"
	"github.com/ctandi/telegram-muellbot/internal/coverage"
	"github.com/ctandi/telegram-muellbot/internal/health"
	"github.com/ctandi/telegram-muellbot/internal/housekeeping"
	"github.com/ctandi/telegram-muellbot/internal/provider"
	"github.com/ctandi/telegram-muellbot/internal/provider/aha"
	"github.com/ctandi/telegram-muellbot/internal/provider/alba"
	"github.com/ctandi/telegram-muellbot/internal/provider/cederbaum"
	"github.com/ctandi/telegram-muellbot/internal/provider/srh"
	"github.com/ctandi/telegram-muellbot/internal/refresher"
	"github.com/ctandi/telegram-muellbot/internal/scheduler"
	"github.com/ctandi/telegram-muellbot/internal/sender"
	"github.com/ctandi/telegram-muellbot/internal/store"
	"github.com/ctandi/telegram-muellbot/internal/streets"
	"github.com/ctandi/telegram-muellbot/internal/web"
)

// version is filled in at build time: -ldflags "-X main.version=..." (see Makefile and Dockerfile).
var version = "dev"

func main() {
	os.Exit(run(os.Args[1:], os.LookupEnv, os.Stdout, os.Stderr))
}

// run is main without the os.Exit, so tests can call it.
func run(args []string, lookup config.Lookup, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "healthcheck":
			return healthcheck(lookup, stderr)
		case "version":
			fmt.Fprintln(stdout, version)
			return 0
		case "seed":
			return seed(args[1:], lookup, stdout, stderr)
		default:
			fmt.Fprintf(stderr, "unknown command %q (use: healthcheck, version, seed, or no argument to start the bot)\n", args[0])
			return 2
		}
	}
	return serve(lookup, stdout, stderr)
}

// serve runs the bot until it receives SIGTERM (docker stop) or Ctrl+C.
func serve(lookup config.Lookup, stdout, stderr io.Writer) int {
	cfg, err := config.Load(lookup, true)
	if err != nil {
		fmt.Fprintln(stderr, "muellbot:", err)
		return 2
	}

	// The logger masks the bot token, and keeps the last warnings for the status page.
	ring := health.NewRing(50)
	log := health.NewLogger(stdout, cfg.LogLevel, ring, cfg.TelegramToken)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	st, err := store.Open(ctx, cfg.DBPath)
	if err != nil {
		log.Error("cannot open the database", "path", cfg.DBPath, "err", err)
		return 1
	}
	// Closed last, after the bot and the web server have stopped using it.
	defer st.Close()

	loc, err := time.LoadLocation(cfg.DefaultTZ)
	if err != nil { // already checked by config.Load; this only guards against a future change
		log.Error("invalid time zone", "tz", cfg.DefaultTZ, "err", err)
		return 1
	}
	hl := health.New(time.Now)

	// The supported areas and the street index are embedded in the program; a broken file
	// is a build mistake, so fail right at the start.
	cov, err := coverage.Load()
	if err != nil {
		log.Error("cannot load the coverage registry", "err", err)
		return 1
	}
	idx, err := streets.Load()
	if err != nil {
		log.Error("cannot load the street index", "err", err)
		return 1
	}
	providers := newProviders(st)
	var ref *refresher.Refresher // created below; the bot only calls it later, when a user finishes setup

	b, err := bot.New(cfg.TelegramToken, st, hl, log, cfg.DefaultTZ, bot.Options{
		Coverage: cov, Streets: idx, Providers: providers,
		OnNewSchedule: func(ctx context.Context, key string) {
			if err := ref.Replan(ctx, key); err != nil {
				log.Warn("cannot plan the next refresh", "err", "database")
			}
		},
	})
	if err != nil {
		log.Error("cannot create the bot", "err", err)
		return 1
	}

	// The send queue: menus and wizard steps (people waiting) go before mass reminders, Telegram's
	// rate limits are respected, and a chat that blocked the bot is switched off (PLAN.md §4.5, §6).
	snd := sender.New(b.API(), sender.Options{
		Loc: loc,
		OnForbidden: func(chatID int64) {
			if err := st.DeactivateChat(ctx, chatID); err != nil {
				log.Warn("cannot deactivate a chat", "err", "database")
			}
			log.Debug("chat cannot be reached any more", "chat", chatID)
		},
		OnCount: func(key string) {
			if err := st.AddStat(context.Background(), time.Now().In(loc).Format("2006-01-02"), key, 1); err != nil {
				log.Warn("cannot count", "key", key, "err", "database")
			}
		},
	})
	b.UseSender(snd)
	// ChoiceBins tells the scheduler which bins have several services in an area, so reminders
	// name the service only where it helps (PLAN.md §3.6).
	sched := scheduler.New(scheduler.Deps{Store: st, Out: snd, Log: log, Loc: loc, Beat: hl.Tick, StripKeyboard: b.StripKeyboard, ChoiceBins: bot.ChoiceMask(cov)})
	// Keeps the stored pickup dates fresh, spread out over days so the city websites are never hammered.
	// Alerts to the owner's chat (ADMIN_CHAT_IDS, optional): a provider that is paused, an unknown
	// waste label, a panic. The same text is sent at most once an hour (PLAN.md §8.4).
	alerter := alert.New(cfg.AdminChatIDs, func(chatID int64, text string) {
		snd.Enqueue(sender.Message{Params: &tg.SendMessageParams{ChatID: chatID, Text: text}, Prio: sender.Interactive})
	}, nil)
	ref = refresher.New(refresher.Deps{Store: st, Providers: providers, Log: log, Loc: loc, Alert: alerter.Notify})
	housekeepingDeps := housekeeping.Deps{
		Store: st, Log: log, Loc: loc, Keep: 7,
		// Backups sit next to the database, so they live in the same dataset (and its ZFS snapshots).
		BackupDir: filepath.Join(filepath.Dir(cfg.DBPath), "backups"),
	}

	log.Info("starting", "version", version, "db", cfg.DBPath, "web", cfg.WebAddr)

	// Run everything. If one part fails for good, cancel the others and exit,
	// so Docker restarts the container instead of leaving a half-working bot.
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	exit := 0
	var wg sync.WaitGroup

	wg.Add(1)
	go func() { // the bot: ends when runCtx is cancelled
		defer wg.Done()
		b.Run(runCtx)
	}()

	wg.Add(1)
	go func() { // the send queue: ends when runCtx is cancelled, after the messages in flight
		defer wg.Done()
		snd.Run(runCtx)
	}()

	wg.Add(1)
	go func() { // the reminder scheduler; its steps are also the health check's heartbeat
		defer wg.Done()
		sched.Run(runCtx)
	}()

	wg.Add(1)
	go func() { // refreshes pickup dates in the background (night window, per-city limits)
		defer wg.Done()
		ref.Run(runCtx)
	}()

	wg.Add(1)
	go func() { // nightly cleanup and backup
		defer wg.Done()
		housekeeping.Run(runCtx, housekeepingDeps)
	}()

	if cfg.WebAddr != "" {
		var providerIDs []string
		for id := range providers {
			providerIDs = append(providerIDs, id)
		}
		srv, err := web.New(web.Deps{
			Health: hl, Store: st, Ring: ring, Version: version, Location: loc,
			// For the full dashboard (PLAN.md §8.1): town names, data sources, send queue, file sizes.
			Areas: cov.Areas(), ProviderIDs: providerIDs, Queue: snd.QueueDepth, DBPath: cfg.DBPath,
		})
		if err != nil {
			log.Error("cannot prepare the status page", "err", err)
			return 1
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := srv.Run(runCtx, cfg.WebAddr); err != nil {
				log.Error("status page stopped", "addr", cfg.WebAddr, "err", err)
				exit = 1
				cancel()
			}
		}()
	} else {
		log.Info("status page is switched off (WEB_ADDR is empty)")
	}

	<-runCtx.Done()
	log.Info("shutting down")
	wg.Wait()
	return exit
}

// healthcheck is what Docker runs every 30 seconds (see the HEALTHCHECK line in the
// Dockerfile). The final image has no shell and no curl, so the check is part of the program.
func healthcheck(lookup config.Lookup, stderr io.Writer) int {
	cfg, err := config.Load(lookup, false) // no token needed
	if err != nil {
		fmt.Fprintln(stderr, "healthcheck:", err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	if cfg.WebAddr == "" {
		// Web interface switched off: all we can check is that the database file is readable.
		if err := store.CheckFile(ctx, cfg.DBPath); err != nil {
			fmt.Fprintln(stderr, "healthcheck: database:", err)
			return 1
		}
		return 0
	}

	// WEB_ADDR may be ":8080" or "0.0.0.0:8080": only the port matters, we always ask ourselves.
	_, port, err := net.SplitHostPort(cfg.WebAddr)
	if err != nil {
		fmt.Fprintf(stderr, "healthcheck: WEB_ADDR %q is not host:port\n", cfg.WebAddr)
		return 1
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+port+"/healthz", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fmt.Fprintln(stderr, "healthcheck:", err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
		fmt.Fprintf(stderr, "healthcheck: status %d: %s\n", resp.StatusCode, body)
		return 1
	}
	return 0
}

// newProviders creates every city adapter, by provider ID. New providers (M5) are added here.
// A test checks that each data source named in the coverage registry exists in this list.
func newProviders(cache provider.StreetCache) map[string]provider.Provider {
	return map[string]provider.Provider{
		// The database keeps aha's street lists between restarts (table street_cache).
		aha.ProviderID: aha.New(aha.Options{Cache: cache}),
		// Hamburg (Stadtreinigung Hamburg) and Braunschweig (ALBA, plus Cederbaum for the blue bin).
		srh.ProviderID:       srh.New(srh.Options{Cache: cache}),
		alba.ProviderID:      alba.New(alba.Options{Cache: cache}),
		cederbaum.ProviderID: cederbaum.New(cederbaum.Options{Cache: cache}),
	}
}
