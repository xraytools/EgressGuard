package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestAdminCodeAndSessionLimits(t *testing.T) {
	var access adminAccess
	now := time.Now()
	issue := func() string {
		t.Helper()
		code, err := access.issue(now)
		if err != nil {
			t.Fatal(err)
		}
		return code
	}
	exchange := func(code string, at time.Time, accepted bool) string {
		t.Helper()
		session, err := access.exchange(code, at)
		if err != nil || (session != "") != accepted {
			t.Fatalf("exchange accepted=%t error=%v, want accepted=%t", session != "", err, accepted)
		}
		return session
	}

	exchange(issue(), now.Add(adminCodeLifetime), false)
	code := issue()
	for attempt := 0; attempt < adminMaxAttempts; attempt++ {
		exchange("wrong", now, false)
	}
	exchange(code, now, false)
	code = issue()
	first := exchange(code, now, true)
	exchange(code, now, false)
	second := exchange(issue(), now, true)
	if access.authenticate(first, now) || !access.authenticate(second, now) {
		t.Fatal("new sign-in did not replace the first session")
	}
	if access.authenticate(second, now.Add(adminIdleTimeout)) {
		t.Fatal("idle session remained valid")
	}
	active := exchange(issue(), now, true)
	for elapsed := time.Minute; elapsed < adminSessionLifetime; elapsed += time.Minute {
		if !access.authenticate(active, now.Add(elapsed)) {
			t.Fatal("active session expired early")
		}
	}
	if access.authenticate(active, now.Add(adminSessionLifetime)) {
		t.Fatal("absolute expiry failed")
	}
	active = exchange(issue(), now, true)
	pending := issue()
	access.revoke()
	if access.authenticate(active, now) {
		t.Fatal("revoked session remained valid")
	}
	exchange(pending, now, false)
}

func TestDashboardSignIn(t *testing.T) {
	c := testCentral(t)
	handler := c.handler()
	request := func(method, path string, fields url.Values, cookie *http.Cookie) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "https://guard.example"+path, strings.NewReader(fields.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", "https://guard.example")
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	if w := request("GET", "/", nil, nil); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" {
		t.Fatal("anonymous dashboard request did not redirect to login")
	}
	code, err := c.access.issue(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	login := request("POST", "/login", url.Values{"code": {code}}, nil)
	cookies := login.Result().Cookies()
	if login.Code != http.StatusSeeOther || len(cookies) != 1 || !cookies[0].Secure ||
		!cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatal("successful login did not set a protected session cookie")
	}
	if w := request("GET", "/", nil, cookies[0]); w.Code != http.StatusOK {
		t.Fatalf("dashboard status = %d", w.Code)
	}
	if w := request("POST", "/logout", nil, cookies[0]); w.Code != http.StatusForbidden {
		t.Fatal("logout did not require a form token")
	}
	if w := request("POST", "/logout", url.Values{"csrf": {c.csrf}}, cookies[0]); w.Code != http.StatusSeeOther {
		t.Fatal("logout failed")
	}
	if w := request("GET", "/", nil, cookies[0]); w.Code != http.StatusSeeOther {
		t.Fatal("logged-out cookie remained valid")
	}
}

func TestPublicHTTPDashboardSignIn(t *testing.T) {
	c := testCentral(t)
	c.publicHTTP = true
	handler := c.handler()
	const origin = "http://198.51.100.10:8787"
	code, err := c.access.issue(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, requestOrigin := range []string{"https://unrelated.example", origin} {
		form := url.Values{"code": {code}}
		request := httptest.NewRequest(http.MethodPost, origin+"/login", strings.NewReader(form.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.Header.Set("Origin", requestOrigin)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, request)
		if requestOrigin != origin {
			if w.Code != http.StatusForbidden {
				t.Fatalf("cross-origin sign-in returned %d", w.Code)
			}
			continue
		}
		cookies := w.Result().Cookies()
		if w.Code != http.StatusSeeOther || len(cookies) != 1 || cookies[0].Secure ||
			!cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
			t.Fatalf("public HTTP login did not issue a usable session cookie, status = %d", w.Code)
		}
		dashboard := httptest.NewRequest(http.MethodGet, origin+"/", nil)
		dashboard.AddCookie(cookies[0])
		dashboardResponse := httptest.NewRecorder()
		handler.ServeHTTP(dashboardResponse, dashboard)
		if dashboardResponse.Code != http.StatusOK {
			t.Fatalf("public HTTP dashboard returned %d", dashboardResponse.Code)
		}
	}
}

func TestNodeAPIAuthenticatesHTTPAndHTTPS(t *testing.T) {
	c := testCentral(t)
	key := strings.Repeat("a", 64)
	if _, err := c.db.Exec("INSERT INTO nodes(id, name, key_hash) VALUES(?, ?, ?)", "test", "test", tokenHash(key)); err != nil {
		t.Fatal(err)
	}
	handler := c.handler()
	unauthorized := httptest.NewRecorder()
	handler.ServeHTTP(unauthorized, httptest.NewRequest(http.MethodGet, "http://198.51.100.10:8787/v1/snapshot", nil))
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated HTTP request returned %d", unauthorized.Code)
	}
	for _, scenario := range []struct {
		url, remote string
		want        int
	}{
		{"http://198.51.100.10:8787/v1/snapshot", "192.0.2.1:1234", http.StatusOK},
		{"http://127.0.0.1:8787/v1/snapshot", "127.0.0.1:1234", http.StatusOK},
		{"https://guard.example/v1/snapshot", "192.0.2.1:1234", http.StatusOK},
	} {
		request := httptest.NewRequest(http.MethodGet, scenario.url, nil)
		request.RemoteAddr = scenario.remote
		request.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, request)
		if w.Code != scenario.want {
			t.Errorf("%s from %s returned %d, want %d", scenario.url, scenario.remote, w.Code, scenario.want)
		}
	}
}
