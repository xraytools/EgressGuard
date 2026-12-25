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
