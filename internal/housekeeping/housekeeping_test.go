package housekeeping

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ctandi/telegram-muellbot/internal/store"
)

var berlin = func() *time.Location {
	l, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		return time.FixedZone("CET", 3600) // the minimal Docker image may lack tzdata
	}
	return l
}()

type rig struct {
	t    *testing.T
	st   *store.Store
	dir  string
	logs *bytes.Buffer
	r    *Runner
}

func newRig(t *testing.T) *rig {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	g := &rig{t: t, st: st, dir: filepath.Join(t.TempDir(), "backups"), logs: &bytes.Buffer{}}
	g.r = New(Deps{
		Store: st, Loc: berlin, BackupDir: g.dir, Keep: 7,
		Log: slog.New(slog.NewTextHandler(g.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	g.r.jitter = 0 // a fixed start at 03:30 for the tests
	return g
}

func at(day, hour, min int) time.Time {
	return time.Date(2031, 6, day, hour, min, 0, 0, berlin)
}

func (g *rig) backups() []string {
	entries, _ := os.ReadDir(g.dir)
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func (g *rig) count(q string, args ...any) int {
	g.t.Helper()
	var n int
	if err := g.st.R.QueryRow(q, args...).Scan(&n); err != nil {
		g.t.Fatal(err)
	}
	return n
}

func (g *rig) exec(q string, args ...any) {
	g.t.Helper()
	if _, err := g.st.W.Exec(q, args...); err != nil {
		g.t.Fatal(err)
	}
}

func TestHourlyRemovesExpiredEntriesOncePerHour(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	now := at(10, 1, 0) // before the nightly slot
	if _, err := g.st.UpsertChat(ctx, 1, "private", "de", "Europe/Berlin"); err != nil {
		t.Fatal(err)
	}
	g.exec("INSERT INTO wizard_sessions (chat_id, message_id, user_id, flow, step, state_json, expires_at) VALUES (1, 1, 1, 'setup', 'x', '{}', ?)", now.Unix()-5)
	g.exec("INSERT INTO copy_tokens (token, source_chat_id, expires_at) VALUES ('t', 1, ?)", now.Unix()-5)

	g.r.Step(ctx, now)
	if g.count("SELECT COUNT(*) FROM wizard_sessions")+g.count("SELECT COUNT(*) FROM copy_tokens") != 0 {
		t.Fatal("expired entries were not removed")
	}

	// A new expired entry 10 minutes later is NOT looked at yet; one hour later it is.
	g.exec("INSERT INTO wizard_sessions (chat_id, message_id, user_id, flow, step, state_json, expires_at) VALUES (1, 2, 2, 'setup', 'x', '{}', ?)", now.Unix()-5)
	g.r.Step(ctx, now.Add(10*time.Minute))
	if g.count("SELECT COUNT(*) FROM wizard_sessions") != 1 {
		t.Fatal("hourly job ran too early")
	}
	g.r.Step(ctx, now.Add(61*time.Minute))
	if g.count("SELECT COUNT(*) FROM wizard_sessions") != 0 {
		t.Fatal("hourly job did not run after an hour")
	}
	if len(g.backups()) != 0 {
		t.Fatal("the nightly job ran before its slot")
	}
}

func TestNightlyRunsOncePerDayAtItsSlot(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	if _, err := g.st.UpsertChat(ctx, 1, "private", "de", "Europe/Berlin"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.st.UpsertChat(ctx, 2, "private", "de", "Europe/Berlin"); err != nil {
		t.Fatal(err)
	}
	g.exec("UPDATE chats SET active = 0, deactivated_at = ? WHERE chat_id = 2", at(10, 0, 0).AddDate(-1, 0, 0).Unix())

	g.r.Step(ctx, at(10, 3, 29))
	if len(g.backups()) != 0 || g.count("SELECT COUNT(*) FROM chats") != 2 {
		t.Fatal("nightly job ran before 03:30")
	}

	night := at(10, 3, 30)
	g.r.Step(ctx, night)
	if got := g.backups(); len(got) != 1 || got[0] != "muellbot-2031-06-10.db" {
		t.Fatalf("backups = %v", got)
	}
	if g.count("SELECT COUNT(*) FROM chats") != 1 {
		t.Fatal("the old inactive chat was not removed")
	}
	v, ok, err := g.st.MetaGet(ctx, MetaLastBackup)
	if err != nil || !ok || v != strconv.FormatInt(night.Unix(), 10) {
		t.Fatalf("last_backup_at = %q %v %v", v, ok, err)
	}
	if out := g.logs.String(); !strings.Contains(out, "nightly cleanup done") || !strings.Contains(out, "chats=1") {
		t.Fatalf("expected an INFO line with counts, got:\n%s", out)
	}

	// Same day, later: nothing again (we delete the backup to see whether it is recreated).
	os.RemoveAll(g.dir)
	g.r.Step(ctx, at(10, 15, 0))
	if len(g.backups()) != 0 {
		t.Fatal("nightly job ran twice on one day")
	}
	// Next day: again.
	g.r.Step(ctx, at(11, 3, 40))
	if got := g.backups(); len(got) != 1 || got[0] != "muellbot-2031-06-11.db" {
		t.Fatalf("backups next day = %v", got)
	}
}

func TestRestartCatchUpAndNoRepeatAfterRestart(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	// The bot was down at night; started at 10:00: the job runs now.
	g.r.Step(ctx, at(10, 10, 0))
	if len(g.backups()) != 1 {
		t.Fatalf("catch-up missing: %v", g.backups())
	}
	// A restart on the same day (new runner, same database) must not repeat it.
	os.RemoveAll(g.dir)
	r2 := New(Deps{Store: g.st, Loc: berlin, BackupDir: g.dir, Keep: 7})
	r2.jitter = 0
	r2.Step(ctx, at(10, 18, 0))
	if len(g.backups()) != 0 {
		t.Fatal("job repeated after a restart on the same day")
	}
}

func TestFailureWarnsWithoutDetailsAndRetriesLater(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	// The "folder" is below a regular file, so it can never be created.
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	g.r.d.BackupDir = filepath.Join(blocker, "secret-folder-name")

	g.r.Step(ctx, at(10, 3, 30))
	out := g.logs.String()
	if !strings.Contains(out, "level=WARN") || !strings.Contains(out, "step=backup") || !strings.Contains(out, "class=") {
		t.Fatalf("expected a WARN line, got:\n%s", out)
	}
	if strings.Contains(out, "secret-folder-name") || strings.Contains(out, blocker) {
		t.Fatalf("the WARN line leaks a path:\n%s", out)
	}
	if _, ok, _ := g.st.MetaGet(ctx, MetaLastBackup); ok {
		t.Fatal("last_backup_at set although no backup was made")
	}

	// Within the hour nothing is retried; later it is, and then it works.
	g.logs.Reset()
	g.r.d.BackupDir = g.dir
	g.r.Step(ctx, at(10, 3, 50))
	if len(g.backups()) != 0 {
		t.Fatal("retried too early")
	}
	g.r.Step(ctx, at(10, 4, 31))
	if len(g.backups()) != 1 {
		t.Fatal("not retried after an hour")
	}
	if _, ok, _ := g.st.MetaGet(ctx, MetaLastBackup); !ok {
		t.Fatal("last_backup_at missing after the retry")
	}
}

func TestNoBackupDirMeansNoBackup(t *testing.T) {
	g := newRig(t)
	g.r.d.BackupDir = ""
	g.r.Step(context.Background(), at(10, 3, 30))
	if _, ok, _ := g.st.MetaGet(context.Background(), MetaLastBackup); ok {
		t.Fatal("a backup time was stored without a backup")
	}
	if _, err := os.Stat(g.dir); err == nil {
		t.Fatal("backup folder created")
	}
}

func TestRunStopsOnCancel(t *testing.T) {
	g := newRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		Run(ctx, Deps{Store: g.st, Loc: berlin, Now: func() time.Time { return at(10, 12, 0) }})
		close(done)
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not stop")
	}
}
