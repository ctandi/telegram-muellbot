// Package housekeeping runs the regular cleanup and backup jobs (PLAN.md §5.6):
//
//   - hourly: remove expired wizard sessions and copy tokens
//   - nightly at about 03:30: delete old data, make the backup, refresh SQLite's statistics
//
// The jobs are driven by Runner.Step, which looks at the clock and does whatever is due.
// Run calls Step once a minute; tests call Step themselves with a fake time.
//
// Logging rules (WARN and ERROR lines show up on the status page): failures are logged
// with the kind of error only, never with the error text, and successes with counts only.
package housekeeping

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"log/slog"
	"math/rand/v2"
	"strconv"
	"strings"
	"time"

	"github.com/ctandi/telegram-muellbot/internal/store"
)

// Meta keys written by this package.
const (
	MetaLastBackup = "last_backup_at"   // Unix seconds of the last successful backup (the status page shows it)
	metaLastNight  = "housekeeping_day" // the day (YYYY-MM-DD) the nightly job last finished
)

const (
	hourlyEvery  = time.Hour
	nightlyHour  = 3
	nightlyMin   = 30
	jitterMin    = 21 // the job starts somewhere in 03:30..03:50
	retryAfter   = time.Hour
	pollInterval = time.Minute
)

// Deps is everything the jobs need.
type Deps struct {
	Store     *store.Store
	Log       *slog.Logger
	Loc       *time.Location   // time zone for "03:30" (default time.Local)
	Now       func() time.Time // default time.Now
	BackupDir string           // empty = no backups
	Keep      int              // how many backups to keep (default 7)
}

// Runner holds the little bit of state between steps.
type Runner struct {
	d Deps

	jitter     time.Duration // random offset after 03:30, so many bots don't all start at the same second
	lastHourly time.Time
	doneDay    string // last day the nightly job finished (also kept in the meta table)
	loaded     bool
	retryAt    time.Time // after a failure, the nightly job waits until then
}

// New prepares a runner and fills in defaults.
func New(d Deps) *Runner {
	if d.Log == nil {
		d.Log = slog.New(slog.DiscardHandler)
	}
	if d.Loc == nil {
		d.Loc = time.Local
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Keep < 1 {
		d.Keep = 7
	}
	return &Runner{d: d, jitter: time.Duration(rand.IntN(jitterMin)) * time.Minute}
}

// Run blocks until ctx ends and runs the jobs on schedule.
func Run(ctx context.Context, d Deps) {
	r := New(d)
	t := time.NewTicker(pollInterval)
	defer t.Stop()
	for {
		r.Step(ctx, r.d.Now())
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Step does what is due at the given time. It is cheap when nothing is due.
func (r *Runner) Step(ctx context.Context, now time.Time) {
	if ctx.Err() != nil {
		return
	}
	if r.lastHourly.IsZero() || now.Sub(r.lastHourly) >= hourlyEvery {
		r.lastHourly = now
		r.hourly(ctx, now)
	}
	r.nightly(ctx, now)
}

func (r *Runner) hourly(ctx context.Context, now time.Time) {
	sessions, tokens, err := r.d.Store.CleanupEphemeral(ctx, now)
	if err != nil {
		r.warn("hourly cleanup", err)
		return
	}
	if sessions+tokens > 0 {
		r.d.Log.Debug("expired entries removed", "sessions", sessions, "copy_tokens", tokens)
	}
}

// nightly runs the big job once per calendar day, once the clock is past the slot
// (03:30 plus the random offset). If the bot was off at that time, the job runs at the
// next start instead: that way a bot that is restarted every morning still gets cleaned.
func (r *Runner) nightly(ctx context.Context, now time.Time) {
	local := now.In(r.d.Loc)
	slot := time.Date(local.Year(), local.Month(), local.Day(), nightlyHour, nightlyMin, 0, 0, r.d.Loc).Add(r.jitter)
	if local.Before(slot) || now.Before(r.retryAt) {
		return
	}
	day := local.Format("2006-01-02")
	if !r.loaded {
		r.loaded = true
		if v, ok, err := r.d.Store.MetaGet(ctx, metaLastNight); err == nil && ok {
			r.doneDay = v
		}
	}
	if r.doneDay == day {
		return
	}

	ok := true
	c, err := r.d.Store.Housekeep(ctx, now)
	if err != nil {
		r.warn("nightly cleanup", err)
		ok = false
	} else {
		r.d.Log.Info("nightly cleanup done",
			"pickups", c.Pickups, "reminder_log", c.ReminderLog, "pickup_notices", c.PickupNotices,
			"sessions", c.Sessions, "copy_tokens", c.CopyTokens, "addresses", c.Addresses, "chats", c.Chats)
	}

	if r.d.BackupDir != "" {
		path, err := r.d.Store.Backup(ctx, r.d.BackupDir, now, r.d.Keep)
		if path != "" {
			// The copy exists even if tidying up old files failed.
			if e := r.d.Store.MetaSet(ctx, MetaLastBackup, strconv.FormatInt(now.Unix(), 10)); e != nil {
				r.warn("save backup time", e)
			}
		}
		if err != nil {
			r.warn("backup", err)
			ok = false
		} else {
			r.d.Log.Info("backup done", "keep", r.d.Keep)
		}
	}

	// Housekeeping-related maintenance: independent of the above, failures only warn.
	if err := r.d.Store.WALCheckpoint(ctx); err != nil {
		r.warn("wal checkpoint", err)
	}
	if err := r.d.Store.Optimize(ctx); err != nil {
		r.warn("optimize", err)
	}

	if ctx.Err() != nil {
		return // shutting down: try again at the next start
	}
	if !ok {
		r.retryAt = now.Add(retryAfter)
		return
	}
	r.doneDay = day
	if err := r.d.Store.MetaSet(ctx, metaLastNight, day); err != nil {
		r.warn("save housekeeping day", err)
	}
}

// warn logs a failed step with its kind of error only. Error texts from the database or the
// file system can contain file names or SQL, and WARN lines are visible on the status page.
func (r *Runner) warn(step string, err error) {
	if errors.Is(err, context.Canceled) {
		return // shutting down: not a problem worth showing
	}
	r.d.Log.Warn("housekeeping step failed", "step", step, "class", errClass(err))
}

// errClass sorts an error into a few harmless words.
func errClass(err error) string {
	msg := strings.ToLower(err.Error())
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, fs.ErrPermission):
		return "permission"
	case strings.Contains(msg, "no space") || strings.Contains(msg, "disk is full") || strings.Contains(msg, "database or disk is full"):
		return "disk_full"
	case strings.Contains(msg, "locked") || strings.Contains(msg, "busy"):
		return "db_busy"
	case errors.Is(err, sql.ErrConnDone):
		return "db_closed"
	case errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrExist):
		return "file"
	case strings.Contains(msg, "i/o"):
		return "io"
	}
	return "other"
}
