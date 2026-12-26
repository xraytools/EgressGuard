package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

type central struct {
	*store
	dir, csrf      string
	access         adminAccess
	publicHTTP     bool
	firewall       *firewall
	notifyApply    chan struct{}
	notifyDNS      chan struct{}
	snapshotMu     sync.Mutex
	localPolicyMu  sync.RWMutex
	localPolicy    localPolicyStatus
	cachedRevision string
	cachedSnapshot []byte
}

func token(bytes int) (string, error) {
	b := make([]byte, bytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
func tokenHash(key string) string {
	digest := sha256.Sum256([]byte(key))
	return hex.EncodeToString(digest[:])
}
func wakeWorker(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (c *central) effectiveIPs() ([]string, error) {
	records, err := c.addresses(true)
	if err != nil {
		return nil, err
	}
	ips := make([]string, 0, len(records))
	for _, a := range records {
		ips = append(ips, a.IP)
	}
	return ips, nil
}

type localPolicyStatus struct {
	AppliedAt int64
	Revision  string
	Error     string
}

func (c *central) applyLocalPolicy(ctx context.Context) error {
	ips, err := c.effectiveIPs()
	if err == nil {
		err = c.firewall.apply(ctx, ips, revision(ips))
	}

	c.localPolicyMu.Lock()
	defer c.localPolicyMu.Unlock()
	if err != nil {
		c.localPolicy.Error = err.Error()
		return err
	}
	c.localPolicy = localPolicyStatus{
		AppliedAt: c.firewall.appliedAt.Unix(),
		Revision:  c.firewall.applied,
	}
	return nil
}

func (c *central) localPolicyStatus() localPolicyStatus {
	c.localPolicyMu.RLock()
	defer c.localPolicyMu.RUnlock()
	return c.localPolicy
}

func (c *central) runPolicy(ctx context.Context) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	last := ""
	for {
		err := c.applyLocalPolicy(ctx)
		if err != nil && err.Error() != last {
			last = err.Error()
			log.Printf("central firewall: %v", err)
		} else if err == nil && last != "" {
			log.Print("central firewall recovered")
			last = ""
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-c.notifyApply:
		}
	}
}

func (c *central) runDNS(ctx context.Context) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		due, err := c.domains(true)
		if err != nil {
			log.Printf("DNS schedule: %v", err)
		}
		jobs := make(chan domain)
		var workers sync.WaitGroup
		for i := 0; i < 4; i++ {
			workers.Add(1)
			go func() {
				defer workers.Done()
				for d := range jobs {
					if err := c.refresh(ctx, d); err != nil {
						log.Printf("DNS update for %s: %v", d.Name, err)
					} else {
						wakeWorker(c.notifyApply)
					}
				}
			}()
		}
		for _, d := range due {
			if ctx.Err() != nil {
				break
			}
			jobs <- d
		}
		close(jobs)
		workers.Wait()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-c.notifyDNS:
		}
	}
}

func (c *central) handler() http.Handler {
	mux := http.NewServeMux()
	registerWebAssets(mux)
	mux.HandleFunc("GET /{$}", c.adminOnly(c.show))
	mux.HandleFunc("POST /manage", c.adminOnly(c.manage))
	mux.HandleFunc("GET /login", func(w http.ResponseWriter, _ *http.Request) {
		renderLogin(w, http.StatusOK, "")
	})
	mux.HandleFunc("POST /login", c.login)
	mux.HandleFunc("POST /logout", c.adminOnly(c.signOut))
	mux.HandleFunc("GET /v1/snapshot", c.nodeOnly(c.snapshot))
	mux.HandleFunc("POST /v1/report", c.nodeOnly(c.report))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; script-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		mux.ServeHTTP(w, r)
	})
}

func (c *central) nodeOnly(next func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil && !requestFromLoopback(r) {
			http.Error(w, "Remote node API requires HTTPS", http.StatusForbidden)
			return
		}
		scheme, key, ok := strings.Cut(r.Header.Get("Authorization"), " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") || !validKey(key) {
			http.Error(w, "Authentication required", http.StatusUnauthorized)
			return
		}
		var id string
		err := c.db.QueryRowContext(r.Context(), `UPDATE nodes SET last_seen=? WHERE key_hash=? AND active=1 RETURNING id`, time.Now().Unix(), tokenHash(key)).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "Invalid node key", http.StatusUnauthorized)
			return
		}
		if err != nil {
			serverError(w, err)
			return
		}
		next(w, r, id)
	}
}

func validKey(key string) bool {
	if len(key) != 64 {
		return false
	}
	_, err := hex.DecodeString(key)
	return err == nil
}

func serverError(w http.ResponseWriter, err error) {
	log.Printf("request failed: %v", err)
	http.Error(w, "Operation failed. Check the service log.", http.StatusInternalServerError)
}

func (c *central) snapshot(w http.ResponseWriter, r *http.Request, _ string) {
	c.snapshotMu.Lock()
	defer c.snapshotMu.Unlock()
	ips, err := c.effectiveIPs()
	if err != nil {
		serverError(w, err)
		return
	}
	rev := revision(ips)
	etag := strconv.Quote(rev)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if c.cachedRevision != rev {
		contents, err := createSnapshot(c.dir, ips)
		if err != nil {
			serverError(w, err)
			return
		}
		if len(contents) > maxSnapshot {
			serverError(w, fmt.Errorf("blocklist snapshot exceeds %d bytes", maxSnapshot))
			return
		}
		c.cachedRevision = rev
		c.cachedSnapshot = contents
	}
	w.Header().Set("ETag", etag)
	w.Header().Set("Content-Type", "application/vnd.sqlite3")
	if _, err = w.Write(c.cachedSnapshot); err != nil {
		log.Printf("snapshot delivery: %v", err)
	}
}

type nodeReport struct {
	Revision string `json:"revision"`
	Error    string `json:"error,omitempty"`
}

func (c *central) report(w http.ResponseWriter, r *http.Request, id string) {
	var report nodeReport
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&report); err != nil || len(report.Error) > 512 || (report.Revision != "" && !validKey(report.Revision)) || (report.Error == "" && !validKey(report.Revision)) {
		http.Error(w, "Invalid report", http.StatusBadRequest)
		return
	}
	var err error
	if report.Error == "" {
		_, err = c.db.Exec("UPDATE nodes SET applied_at=?,revision=?,last_error='' WHERE id=?", time.Now().Unix(), report.Revision, id)
	} else {
		_, err = c.db.Exec("UPDATE nodes SET last_error=? WHERE id=?", report.Error, id)
	}
	if err != nil {
		serverError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type page struct {
	Domains                     []domain
	Addresses                   []address
	Exceptions                  []string
	Nodes                       []node
	BlockedCount                int
	Local                       localPolicyStatus
	CSRF, Revision, Key, Notice string
	View                        string
}

func (c *central) show(w http.ResponseWriter, r *http.Request) { c.render(w, "", "", "overview") }
func (c *central) render(w http.ResponseWriter, key, notice, view string) {
	data := page{CSRF: c.csrf, Key: key, Notice: notice, View: view}
	var err error
	if data.Domains, err = c.domains(false); err != nil {
		serverError(w, err)
		return
	}
	if data.Addresses, err = c.addresses(false); err != nil {
		serverError(w, err)
		return
	}
	if data.Exceptions, err = c.exclusions(); err != nil {
		serverError(w, err)
		return
	}
	if data.Nodes, err = c.nodes(); err != nil {
		serverError(w, err)
		return
	}
	ips, err := c.effectiveIPs()
	if err != nil {
		serverError(w, err)
		return
	}
	data.Revision = revision(ips)
	data.BlockedCount = len(ips)
	data.Local = c.localPolicyStatus()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := webTemplates.ExecuteTemplate(w, "dashboard.html", data); err != nil {
		log.Printf("render dashboard: %v", err)
	}
}

func (c *central) manage(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return
	}
	if subtle.ConstantTimeCompare([]byte(c.csrf), []byte(r.PostForm.Get("csrf"))) != 1 {
		http.Error(w, "Invalid form token", http.StatusForbidden)
		return
	}
	action := r.PostForm.Get("action")
	value := strings.TrimSpace(r.PostForm.Get("value"))
	view := managedDashboardView(action)
	var err error
	switch action {
	case "save-domain":
		name, parseErr := parseDomain(value)
		interval, intervalErr := strconv.Atoi(r.PostForm.Get("minutes"))
		if parseErr != nil || intervalErr != nil || interval < 1 || interval > 10080 {
			c.render(w, "", "Use a valid domain and an interval between 1 and 10,080 minutes.", view)
			return
		}
		_, err = c.db.Exec(`INSERT INTO domains(name,interval_seconds) VALUES(?,?)
   ON CONFLICT(name) DO UPDATE SET interval_seconds=excluded.interval_seconds,next_check=0`, name, interval*60)
		if err == nil {
			wakeWorker(c.notifyDNS)
		}
	case "remove-domain":
		_, err = c.db.Exec("DELETE FROM domains WHERE name=?", value)
	case "add-ip", "remove-manual", "exclude", "restore":
		if _, parseErr := parseIP(value); parseErr != nil {
			c.render(w, "", parseErr.Error(), view)
			return
		}
		err = c.setIP(action, value)
	case "create-node", "rotate-node":
		if value == "" || len(value) > 96 {
			c.render(w, "", "Enter a node name between 1 and 96 bytes.", view)
			return
		}
		key, keyErr := token(32)
		if keyErr != nil {
			serverError(w, keyErr)
			return
		}
		if action == "create-node" {
			id, idErr := token(12)
			if idErr != nil {
				serverError(w, idErr)
				return
			}
			result, insertErr := c.db.Exec("INSERT OR IGNORE INTO nodes(id,name,key_hash) VALUES(?,?,?)", id, value, tokenHash(key))
			if insertErr != nil {
				serverError(w, insertErr)
				return
			}
			if n, _ := result.RowsAffected(); n == 0 {
				c.render(w, "", "That node name already exists.", view)
				return
			}
		} else {
			result, rotateErr := c.db.Exec("UPDATE nodes SET key_hash=?,active=1,last_seen=0,applied_at=0,revision='',last_error='' WHERE name=?", tokenHash(key), value)
			if rotateErr != nil {
				serverError(w, rotateErr)
				return
			}
			if n, _ := result.RowsAffected(); n == 0 {
				http.NotFound(w, r)
				return
			}
		}
		c.render(w, key, "", view)
		return
	case "revoke-node":
		_, err = c.db.Exec("UPDATE nodes SET active=0 WHERE name=?", value)
	default:
		http.Error(w, "Unsupported action", http.StatusBadRequest)
		return
	}
	if err != nil {
		serverError(w, err)
		return
	}
	wakeWorker(c.notifyApply)
	http.Redirect(w, r, "/#"+view, http.StatusSeeOther)
}

func managedDashboardView(action string) string {
	switch action {
	case "save-domain", "remove-domain":
		return "domains"
	case "add-ip", "remove-manual", "exclude", "restore":
		return "addresses"
	default:
		return "nodes"
	}
}
