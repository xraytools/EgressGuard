package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestWebAssetsAreAvailableBeforeSignIn(t *testing.T) {
	handler := testCentral(t).handler()
	for route, mediaType := range map[string]string{
		"/assets/app.css":      "text/css",
		"/assets/theme.js":     "text/javascript",
		"/assets/dashboard.js": "text/javascript",
	} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, route, nil))
		if recorder.Code != http.StatusOK || !strings.HasPrefix(recorder.Header().Get("Content-Type"), mediaType) || recorder.Body.Len() == 0 {
			t.Errorf("%s returned %d and %q", route, recorder.Code, recorder.Header().Get("Content-Type"))
		}
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/login", nil))
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "data-theme-picker") ||
		!strings.Contains(recorder.Header().Get("Content-Security-Policy"), "script-src 'self'") {
		t.Fatal("login does not expose the theme control under the same-origin script policy")
	}
}

func TestManageKeepsDashboardSection(t *testing.T) {
	c := testCentral(t)
	submit := func(action, value, minutes string) *httptest.ResponseRecorder {
		fields := url.Values{
			"csrf": {c.csrf}, "action": {action}, "value": {value}, "minutes": {minutes},
		}
		request := httptest.NewRequest(http.MethodPost, "/manage", strings.NewReader(fields.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		recorder := httptest.NewRecorder()
		c.manage(recorder, request)
		return recorder
	}

	if result := submit("save-domain", "blocked.example", "30"); result.Code != http.StatusSeeOther ||
		result.Header().Get("Location") != "/#domains" {
		t.Fatal("saving a domain did not return to Domains")
	}
	if result := submit("add-ip", "192.0.2.42", ""); result.Code != http.StatusSeeOther ||
		result.Header().Get("Location") != "/#addresses" {
		t.Fatal("adding an IP did not return to IP addresses")
	}
	if result := submit("save-domain", "blocked.example", "0"); result.Code != http.StatusOK ||
		!strings.Contains(result.Body.String(), `data-initial-view="domains"`) {
		t.Fatal("invalid domain settings did not preserve the Domains view")
	}
	if result := submit("create-node", "Frankfurt", ""); result.Code != http.StatusOK ||
		!strings.Contains(result.Body.String(), `data-initial-view="nodes"`) ||
		!strings.Contains(result.Body.String(), `id="generated-key"`) {
		t.Fatal("creating a node did not return its key in the Nodes view")
	}
}

func TestBrowserDashboard(t *testing.T) {
	if os.Getenv("EGRESSGUARD_BROWSER_TEST") != "1" {
		t.Skip("set EGRESSGUARD_BROWSER_TEST=1 to run the Chrome tests")
	}
	c := testCentral(t)
	if _, err := c.db.Exec("INSERT INTO domains(name, interval_seconds) VALUES(?, ?)", "blocked.example", 1800); err != nil {
		t.Fatal(err)
	}
	if err := c.setIP("add-ip", "192.0.2.42"); err != nil {
		t.Fatal(err)
	}
	ips, err := c.effectiveIPs()
	if err != nil {
		t.Fatal(err)
	}
	applied := revision(ips)
	stamp := time.Now().Unix()
	c.localPolicy = localPolicyStatus{AppliedAt: stamp, Revision: applied}
	if _, err := c.db.Exec(
		"INSERT INTO nodes(id, name, key_hash, last_seen, applied_at, revision) VALUES(?, ?, ?, ?, ?, ?)",
		"fixture-node", "Frankfurt", tokenHash(strings.Repeat("a", 64)), stamp, stamp, applied,
	); err != nil {
		t.Fatal(err)
	}
	code, err := c.access.issue(time.Now())
	if err != nil {
		t.Fatal(err)
	}

	c.dashboardURL = "http://192.0.2.42:8787/"
	server := httptest.NewServer(c.handler())
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "node", "tests/browser.mjs")
	command.Env = append(os.Environ(),
		"EGRESSGUARD_TEST_URL="+server.URL,
		"EGRESSGUARD_TEST_CODE="+code,
	)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("browser test failed: %v\n%s", err, output)
	} else {
		t.Logf("%s", output)
	}
}
