package main

import (
	"bytes"
	"context"
	"github.com/ctandi/telegram-muellbot/internal/coverage"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ctandi/telegram-muellbot/internal/store"
)

func env(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

// fakeStatusPage starts a server that answers /healthz with the given status
// and returns the address as "127.0.0.1:port".
func fakeStatusPage(t *testing.T, status int) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

func TestHealthcheckHealthy(t *testing.T) {
	addr := fakeStatusPage(t, 200)
	// Both spellings must work: ":port" (as in the compose file) and "0.0.0.0:port".
	_, port, _ := net.SplitHostPort(addr)
	for _, webAddr := range []string{":" + port, "0.0.0.0:" + port} {
		var stderr bytes.Buffer
		if code := run([]string{"healthcheck"}, env(map[string]string{"WEB_ADDR": webAddr}), nil, &stderr); code != 0 {
			t.Errorf("WEB_ADDR=%s: exit code %d, stderr: %s", webAddr, code, stderr.String())
		}
	}
}

func TestHealthcheckUnhealthy(t *testing.T) {
	addr := fakeStatusPage(t, 503)
	_, port, _ := net.SplitHostPort(addr)
	var stderr bytes.Buffer
	if code := run([]string{"healthcheck"}, env(map[string]string{"WEB_ADDR": ":" + port}), nil, &stderr); code != 1 {
		t.Errorf("exit code %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "503") {
		t.Errorf("stderr should say why: %q", stderr.String())
	}
}

func TestHealthcheckNothingListening(t *testing.T) {
	// Grab a free port, then close it again so that nothing listens there.
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	_, port, _ := net.SplitHostPort(l.Addr().String())
	l.Close()
	if code := run([]string{"healthcheck"}, env(map[string]string{"WEB_ADDR": ":" + port}), nil, &bytes.Buffer{}); code != 1 {
		t.Errorf("exit code %d, want 1", code)
	}
}

// With the web interface off, the check falls back to the database file.
func TestHealthcheckWithoutWebInterface(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	e := env(map[string]string{"WEB_ADDR": "", "DB_PATH": path})
	if code := run([]string{"healthcheck"}, e, nil, &bytes.Buffer{}); code != 1 {
		t.Errorf("missing database: exit code %d, want 1", code)
	}
	st, err := store.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if code := run([]string{"healthcheck"}, e, nil, &bytes.Buffer{}); code != 0 {
		t.Errorf("healthy database: exit code %d, want 0", code)
	}
}

func TestHealthcheckDoesNotNeedAToken(t *testing.T) {
	addr := fakeStatusPage(t, 200)
	_, port, _ := net.SplitHostPort(addr)
	// No TELEGRAM_TOKEN in this environment: the check must not complain about it.
	if code := run([]string{"healthcheck"}, env(map[string]string{"WEB_ADDR": ":" + port}), nil, &bytes.Buffer{}); code != 0 {
		t.Errorf("exit code %d, want 0", code)
	}
}

func TestStartingWithoutTokenFailsWithAClearMessage(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run(nil, env(nil), &stdout, &stderr); code != 2 {
		t.Errorf("exit code %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "TELEGRAM_TOKEN") {
		t.Errorf("message should mention TELEGRAM_TOKEN: %q", stderr.String())
	}
}

func TestVersionAndUnknownCommand(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"version"}, env(nil), &out, &errOut); code != 0 || strings.TrimSpace(out.String()) != version {
		t.Errorf("version: code %d, output %q", code, out.String())
	}
	if code := run([]string{"dance"}, env(nil), &out, &errOut); code != 2 || !strings.Contains(errOut.String(), "dance") {
		t.Errorf("unknown command: code %d, stderr %q", code, errOut.String())
	}
}

// Every data source named in coverage.toml must be a provider the program really has,
// otherwise a user in that area would fail halfway through the setup.
func TestEveryCoverageSourceIsAProvider(t *testing.T) {
	cov, err := coverage.Load()
	if err != nil {
		t.Fatal(err)
	}
	providers := newProviders(nil)
	for _, a := range cov.Areas() {
		for _, bin := range a.Bins {
			for _, o := range bin.Options {
				if _, ok := providers[o.Source]; !ok {
					t.Errorf("area %s: bin %s names the unknown source %q", a.ID, bin.Type.Key(), o.Source)
				}
			}
		}
	}
}

func TestSeedCommandCreatesAndRemovesFakeChats(t *testing.T) {
	db := filepath.Join(t.TempDir(), "seed.db")
	var out, errOut bytes.Buffer
	if code := run([]string{"seed", "--chats", "50", "--db", db}, env(nil), &out, &errOut); code != 0 {
		t.Fatalf("seed: code %d, stderr %q", code, errOut.String())
	}
	st, err := store.Open(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := st.CountChats(context.Background())
	st.Close()
	if c.Private != 50 {
		t.Fatalf("chats after seed = %+v", c)
	}
	if code := run([]string{"seed", "--clean", "--db", db}, env(nil), &out, &errOut); code != 0 {
		t.Fatalf("clean: code %d, stderr %q", code, errOut.String())
	}
	st, _ = store.Open(context.Background(), db)
	defer st.Close()
	if c, _ := st.CountChats(context.Background()); c.Total != 0 {
		t.Errorf("chats after clean = %+v", c)
	}
	if code := run([]string{"seed", "--chats", "0", "--db", db}, env(nil), &out, &errOut); code != 2 {
		t.Errorf("--chats 0: code %d, want 2", code)
	}
}
