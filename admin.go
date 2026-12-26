package main

import (
	"bufio"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	adminCodeLifetime    = 5 * time.Minute
	adminIdleTimeout     = 30 * time.Minute
	adminSessionLifetime = 8 * time.Hour
	adminMaxAttempts     = 5
	adminSocketName      = "admin.sock"
	adminCookieName      = "egressguard_session"
	adminSocketTimeout   = 3 * time.Second
)

type adminAccess struct {
	mu                           sync.Mutex
	codeHash                     string
	codeExpires                  time.Time
	attempts                     int
	sessionHash                  string
	sessionExpires, lastActivity time.Time
}

func (a *adminAccess) issue(now time.Time) (string, error) {
	code, err := token(16)
	if err != nil {
		return "", err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.codeHash, a.codeExpires, a.attempts = tokenHash(code), now.Add(adminCodeLifetime), 0
	return code, nil
}

func (a *adminAccess) exchange(code string, now time.Time) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.codeHash == "" || !now.Before(a.codeExpires) || a.attempts >= adminMaxAttempts {
		return "", nil
	}
	if subtle.ConstantTimeCompare([]byte(a.codeHash), []byte(tokenHash(code))) != 1 {
		a.attempts++
		return "", nil
	}
	session, err := token(32)
	if err != nil {
		return "", err
	}
	a.codeHash = ""
	a.sessionHash, a.sessionExpires, a.lastActivity = tokenHash(session), now.Add(adminSessionLifetime), now
	return session, nil
}

func (a *adminAccess) authenticate(session string, now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.matchesSession(session) || !now.Before(a.sessionExpires) || !now.Before(a.lastActivity.Add(adminIdleTimeout)) {
		return false
	}
	a.lastActivity = now
	return true
}

func (a *adminAccess) matchesSession(session string) bool {
	return validKey(session) && subtle.ConstantTimeCompare([]byte(a.sessionHash), []byte(tokenHash(session))) == 1
}

func (a *adminAccess) logout(session string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.matchesSession(session) {
		a.sessionHash = ""
	}
}

func (a *adminAccess) revoke() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.codeHash, a.sessionHash = "", ""
}

type adminReply struct {
	URL   string
	Code  string
	Error string
}

func startAdminSocket(state, dashboardURL string, access *adminAccess) (func(), error) {
	lock, err := os.OpenFile(filepath.Join(state, "admin.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	locked := false
	defer func() {
		if !locked {
			lock.Close()
		}
	}()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, fmt.Errorf("lock dashboard control: %w", err)
	}
	path := filepath.Join(state, adminSocketName)
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("dashboard control path is occupied")
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0600); err != nil {
		listener.Close()
		return nil, err
	}
	locked = true
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := listener.AcceptUnix()
			if err != nil {
				if !errors.Is(err, net.ErrClosed) {
					log.Printf("dashboard control: %v", err)
				}
				return
			}
			serveAdminCommand(conn, dashboardURL, access)
		}
	}()
	return func() {
		listener.Close()
		<-done
		lock.Close()
	}, nil
}

func serveAdminCommand(conn net.Conn, dashboardURL string, access *adminAccess) {
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(adminSocketTimeout)); err != nil {
		return
	}
	command, err := bufio.NewReaderSize(conn, 32).ReadSlice('\n')
	if err != nil {
		return
	}
	var reply adminReply
	switch string(command) {
	case "login\n":
		reply.URL = dashboardURL
		reply.Code, err = access.issue(time.Now())
		if err != nil {
			log.Printf("generate dashboard code: %v", err)
			reply.Error = "could not generate a dashboard code"
		}
	case "revoke\n":
		access.revoke()
	default:
		reply.Error = "unknown dashboard command"
	}
	if err := json.NewEncoder(conn).Encode(reply); err != nil {
		log.Printf("dashboard control reply: %v", err)
	}
}

func runAdminCommand(command string, args []string) error {
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	dir := flags.String("data-dir", defaultDataDir, "central state directory")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	conn, err := net.DialTimeout("unix", filepath.Join(*dir, adminSocketName), adminSocketTimeout)
	if err != nil {
		return fmt.Errorf("connect to dashboard control (run as the central service user, normally with sudo): %w", err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(adminSocketTimeout)); err != nil {
		return err
	}
	request := "login\n"
	if command == "logout" {
		request = "revoke\n"
	}
	if _, err := io.WriteString(conn, request); err != nil {
		return err
	}
	var reply adminReply
	if err := json.NewDecoder(io.LimitReader(conn, 4096)).Decode(&reply); err != nil {
		return err
	}
	if reply.Error != "" {
		return errors.New(reply.Error)
	}
	if command == "logout" {
		fmt.Println("Dashboard session and pending code revoked.")
		return nil
	}
	fmt.Printf("Dashboard: %s\nOne-time code: %s\nExpires in %s.\n", reply.URL, reply.Code, adminCodeLifetime)
	return nil
}

func renderLogin(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := webTemplates.ExecuteTemplate(w, "login.html", message); err != nil {
		log.Printf("render login: %v", err)
	}
}

func requestFromLoopback(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	return err == nil && loopback(host)
}

func (c *central) secureAdminCookie(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = strings.Trim(r.Host, "[]")
	}
	return !c.publicHTTP && requestFromLoopback(r) && !loopback(host)
}

func (c *central) login(w http.ResponseWriter, r *http.Request) {
	secure := c.secureAdminCookie(r)
	scheme := "http"
	if secure {
		scheme = "https"
	}
	origin := r.Header.Get("Origin")
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" || (origin != "" && !strings.EqualFold(origin, scheme+"://"+r.Host)) {
		http.Error(w, "Invalid form origin", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return
	}
	session, err := c.access.exchange(strings.TrimSpace(r.PostForm.Get("code")), time.Now())
	if err != nil {
		serverError(w, err)
		return
	}
	if session == "" {
		renderLogin(w, http.StatusUnauthorized, "Code invalid, expired or locked. Generate a new code on the central server.")
		return
	}
	http.SetCookie(w, adminCookie(session, secure, int(adminSessionLifetime.Seconds())))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func adminCookie(value string, secure bool, maxAge int) *http.Cookie {
	return &http.Cookie{Name: adminCookieName, Value: value, Path: "/", HttpOnly: true, Secure: secure, SameSite: http.SameSiteStrictMode, MaxAge: maxAge}
}

func (c *central) adminOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(adminCookieName)
		if err != nil || !c.access.authenticate(cookie.Value, time.Now()) {
			if r.Method == http.MethodGet {
				http.Redirect(w, r, "/login", http.StatusSeeOther)
			} else {
				http.Error(w, "Sign in again", http.StatusUnauthorized)
			}
			return
		}
		next(w, r)
	}
}

func (c *central) signOut(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	if err := r.ParseForm(); err != nil || subtle.ConstantTimeCompare([]byte(c.csrf), []byte(r.PostForm.Get("csrf"))) != 1 {
		http.Error(w, "Invalid form token", http.StatusForbidden)
		return
	}
	cookie, err := r.Cookie(adminCookieName)
	if err == nil {
		c.access.logout(cookie.Value)
	}
	http.SetCookie(w, adminCookie("", c.secureAdminCookie(r), -1))
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}
