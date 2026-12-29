package hags_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hyperspike/hagane/internal/codeboard/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/hags"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/server/servertest"
)

// lockedBuffer is a buffer a command writes while the test reads it.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// TestDeviceLogin: hags auth login in a browser, then the kept token
// renewed. Not parallel: the token keeper (client.KeepTokens) is the
// process's, and the daemon tests set it too.
func TestDeviceLogin(t *testing.T) {
	s := servertest.New(t)
	mux := http.NewServeMux()
	mux.Handle("/", server.New(s.Server))
	mux.Handle(server.OAuthTokenPath, s.OAuthToken())
	mux.Handle(server.DeviceCodePath, s.DeviceCode())
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	var out, errb lockedBuffer
	set := map[string]string{}
	done := make(chan int, 1)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	go func() {
		done <- hags.Run(ctx, client.CommandCall{Dir: t.TempDir(), Args: []string{"auth", "login", "--url", ts.URL, "--no-browser"},
			Getenv: func(string) string { return "" }, Stdout: &out, Stderr: &errb,
			SetDefaults: func(m map[string]string) error {
				for k, v := range m {
					set[k] = v
				}
				return nil
			}}, "hags/test")
	}()

	// The code it shows, approved as alice in her browser.
	var code string
	for deadline := time.Now().Add(30 * time.Second); code == "" && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if m := regexp.MustCompile(`code: ([A-Z]{4}-[A-Z]{4})`).FindStringSubmatch(out.String()); m != nil {
			code = m[1]
		}
	}
	if code == "" || !strings.Contains(out.String(), servertest.BaseURL+"/device") {
		t.Fatalf("no code shown: %q %q", out.String(), errb.String())
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, ts.URL+"/api/ui/user/device-authorizations/"+code+"/approve", nil)
	req.AddCookie(&http.Cookie{Name: "__Host-session", Value: fixture.SessionAlice})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("approving: %d", resp.StatusCode)
	}
	if c := <-done; c != 0 || !strings.Contains(out.String(), "as alice") {
		t.Fatalf("login: exit %d: %q %q", c, out.String(), errb.String())
	}
	if set["HAGANE_URL"] != ts.URL || !strings.HasPrefix(set["HAGANE_TOKEN"], "hguser_") || set[client.DeviceIDVar] == "" ||
		!strings.HasPrefix(set[client.RefreshTokenVar], "hgrefresh_") || set[client.TokenExpiresVar] == "" {
		t.Fatalf("kept %v", set)
	}

	// Kept in the config file, expiring: Bearer renews it, once.
	path := filepath.Join(t.TempDir(), "client.json")
	old := set["HAGANE_TOKEN"]
	set[client.TokenExpiresVar] = time.Now().Add(time.Minute).UTC().Format(time.RFC3339)
	if err := client.SaveDaemonConfig(path, client.DaemonConfig{Env: set}); err != nil {
		t.Fatal(err)
	}
	client.KeepTokens(path, "hags/test")
	t.Cleanup(func() { client.KeepTokens("", "") })
	fresh := client.Bearer(ctx, old)
	if fresh == old || !strings.HasPrefix(fresh, "hguser_") {
		t.Fatalf("not renewed: %q", fresh)
	}
	cfg, err := client.LoadDaemonConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Env["HAGANE_TOKEN"] != fresh || cfg.Env[client.RefreshTokenVar] == set[client.RefreshTokenVar] {
		t.Fatalf("the file after: %v", cfg.Env)
	}
	if again := client.Bearer(ctx, old); again != fresh {
		t.Fatalf("the old token again gives %q", again)
	}
	if other := client.Bearer(ctx, fixture.TokenBob); other != fixture.TokenBob {
		t.Fatalf("another token became %q", other)
	}

	// Signing out signs the device out at Hagane too.
	r := &runner{t: t, dir: t.TempDir(), set: map[string]string{}, env: map[string]string{"HAGANE_URL": ts.URL, "HAGANE_TOKEN": fresh,
		client.DeviceIDVar: cfg.Env[client.DeviceIDVar], client.RefreshTokenVar: cfg.Env[client.RefreshTokenVar]}}
	r.ok("", "auth", "logout")
	if r.set["HAGANE_TOKEN"] != "" || r.set[client.RefreshTokenVar] != "" {
		t.Fatalf("logout kept %v", r.set)
	}
	if _, errs, c := r.run("", "auth", "status"); c == 0 {
		t.Fatalf("the device's token after logout still works: %s", errs)
	}
}
