package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/ctandi/telegram-muellbot/internal/config"
	"github.com/ctandi/telegram-muellbot/internal/store"
)

// seed fills a database with fake chats so the load and the status page can be tried out
// (PLAN.md §5.7). Usage: muellbot seed --chats 10000   |   muellbot seed --clean
// It never talks to Telegram, and the fake chat IDs can't belong to real people.
func seed(args []string, lookup config.Lookup, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("seed", flag.ContinueOnError)
	fs.SetOutput(stderr)
	n := fs.Int("chats", 1000, "how many fake chats to create")
	clean := fs.Bool("clean", false, "remove all fake chats instead")
	dbPath := fs.String("db", "", "database file (default: the DB_PATH setting)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	path := *dbPath
	if path == "" {
		cfg, err := config.Load(lookup, false)
		if err != nil {
			fmt.Fprintln(stderr, "muellbot:", err)
			return 2
		}
		path = cfg.DBPath
	}
	ctx := context.Background()
	st, err := store.Open(ctx, path)
	if err != nil {
		fmt.Fprintln(stderr, "muellbot: cannot open the database:", err)
		return 1
	}
	defer st.Close()
	if *clean {
		if err := st.Unseed(ctx); err != nil {
			fmt.Fprintln(stderr, "muellbot:", err)
			return 1
		}
		fmt.Fprintln(stdout, "fake chats removed")
		return 0
	}
	if *n < 1 || *n > 1_000_000 {
		fmt.Fprintln(stderr, "muellbot: --chats must be between 1 and 1000000")
		return 2
	}
	start := time.Now()
	if err := st.Seed(ctx, *n, time.Now()); err != nil {
		fmt.Fprintln(stderr, "muellbot:", err)
		return 1
	}
	fmt.Fprintf(stdout, "created %d fake chats in %v\n", *n, time.Since(start).Round(time.Millisecond))
	return 0
}
