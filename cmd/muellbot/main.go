// Command muellbot is the Tonnen-Ticker Telegram bot.
//
// Usage:
//
//	muellbot               start the bot (this is what the Docker container runs)
//	muellbot healthcheck   exit 0 if the running bot is healthy, 1 if not (used by Docker)
//	muellbot version       print the version
package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/ctandi/telegram-muellbot/internal/bot"
	"github.com/ctandi/telegram-muellbot/internal/config"
	"github.com/ctandi/telegram-muellbot/internal/health"
	"github.com/ctandi/telegram-muellbot/internal/store"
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
		default:
			fmt.Fprintf(stderr, "unknown command %q (use: healthcheck, version, or no argument to start the bot)\n", args[0])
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

	b, err := bot.New(cfg.TelegramToken, st, hl, log, cfg.DefaultTZ, bot.Options{})
	if err != nil {
		log.Error("cannot create the bot", "err", err)
		return 1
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
	go func() { // stand-in for the scheduler of milestone M2: a heartbeat for the health check
		defer wg.Done()
		heartbeat(runCtx, hl)
	}()

	if cfg.WebAddr != "" {
		srv, err := web.New(web.Deps{Health: hl, Store: st, Ring: ring, Version: version, Location: loc})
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

// heartbeat tells the health check that the scheduler loop is alive. In
// milestone M2 the real scheduler takes over this job.
func heartbeat(ctx context.Context, hl *health.Health) {
	hl.Tick()
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			hl.Tick()
		}
	}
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
