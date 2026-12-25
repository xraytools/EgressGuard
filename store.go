package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE IF NOT EXISTS domains (
 id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT UNIQUE NOT NULL, interval_seconds INTEGER NOT NULL,
 next_check INTEGER NOT NULL DEFAULT 0, last_check INTEGER NOT NULL DEFAULT 0, last_error TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS domain_ips (
 domain_id INTEGER NOT NULL REFERENCES domains(id) ON DELETE CASCADE, ip TEXT NOT NULL,
 PRIMARY KEY (domain_id, ip)
);
CREATE TABLE IF NOT EXISTS manual_ips (ip TEXT PRIMARY KEY NOT NULL);
CREATE TABLE IF NOT EXISTS exceptions (ip TEXT PRIMARY KEY NOT NULL);
CREATE TABLE IF NOT EXISTS nodes (
 id TEXT PRIMARY KEY NOT NULL, name TEXT UNIQUE NOT NULL, key_hash TEXT UNIQUE NOT NULL,
 active INTEGER NOT NULL DEFAULT 1, last_seen INTEGER NOT NULL DEFAULT 0,
 applied_at INTEGER NOT NULL DEFAULT 0, revision TEXT NOT NULL DEFAULT '', last_error TEXT NOT NULL DEFAULT ''
);
`

type domain struct {
	ID        int64
	Name      string
	Interval  int
	LastCheck int64
	Error     string
}
type address struct{ IP, Source string }
type node struct {
	ID, Name, Revision, Error string
	Active                    bool
	Seen, Applied             int64
}
type store struct{ db *sql.DB }

func openDB(path string, readOnly bool) (*sql.DB, error) {
	u := url.URL{Scheme: "file", Path: path}
	q := u.Query()
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "foreign_keys(1)")
	if readOnly {
		q.Set("mode", "ro")
	}
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err = db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func openStore(path string) (*store, error) {
	db, err := openDB(path, false)
	if err != nil {
		return nil, err
	}
	if _, err = db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	return &store{db}, nil
}

func parseIP(value string) (string, error) {
	ip, err := netip.ParseAddr(strings.TrimSpace(value))
	if err != nil || ip.Zone() != "" {
		return "", errors.New("enter an IPv4 or IPv6 destination address")
	}
	ip = ip.Unmap()
	if ip.IsUnspecified() || ip.IsLoopback() || ip.IsMulticast() || ip.IsLinkLocalUnicast() {
		return "", errors.New("enter a routable IPv4 or IPv6 destination address")
	}
	return ip.String(), nil
}

var labelPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func parseDomain(value string) (string, error) {
	name := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(value), "."))
	labels := strings.Split(name, ".")
	if len(name) > 253 || len(labels) < 2 {
		return "", errors.New("enter a fully qualified domain name")
	}
	if _, err := netip.ParseAddr(name); err == nil {
		return "", errors.New("add IP addresses in the manual IP section")
	}
	for _, label := range labels {
		if !labelPattern.MatchString(label) {
			return "", errors.New("invalid domain name; use ASCII or Punycode")
		}
	}
	return name, nil
}

func (s *store) domains(due bool) ([]domain, error) {
	query := "SELECT id,name,interval_seconds,last_check,last_error FROM domains"
	var args []any
	if due {
		query += " WHERE next_check<=?"
		args = append(args, time.Now().Unix())
	}
	rows, err := s.db.Query(query+" ORDER BY name", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []domain
	for rows.Next() {
		var d domain
		if err := rows.Scan(&d.ID, &d.Name, &d.Interval, &d.LastCheck, &d.Error); err != nil {
			return nil, err
		}
		result = append(result, d)
	}
	return result, rows.Err()
}

func (s *store) addresses(effective bool) ([]address, error) {
	query := `SELECT ip, '' AS source FROM manual_ips UNION ALL
 SELECT ip, name FROM domain_ips JOIN domains ON domains.id=domain_ips.domain_id`
	if effective {
		query = `SELECT DISTINCT ip,'' FROM (` + query + `) AS all_ips WHERE ip NOT IN (SELECT ip FROM exceptions)`
	}
	rows, err := s.db.Query(query + " ORDER BY 1,2")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []address
	for rows.Next() {
		var a address
		if err := rows.Scan(&a.IP, &a.Source); err != nil {
			return nil, err
		}
		result = append(result, a)
	}
	return result, rows.Err()
}

func (s *store) exclusions() ([]string, error) {
	rows, err := s.db.Query("SELECT ip FROM exceptions ORDER BY ip")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []string
	for rows.Next() {
		var ip string
		if err := rows.Scan(&ip); err != nil {
			return nil, err
		}
		result = append(result, ip)
	}
	return result, rows.Err()
}

func (s *store) nodes() ([]node, error) {
	rows, err := s.db.Query("SELECT id,name,active,last_seen,applied_at,revision,last_error FROM nodes ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []node
	for rows.Next() {
		var n node
		if err := rows.Scan(&n.ID, &n.Name, &n.Active, &n.Seen, &n.Applied, &n.Revision, &n.Error); err != nil {
			return nil, err
		}
		result = append(result, n)
	}
	return result, rows.Err()
}

func (s *store) tx(action func(*sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = action(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *store) refresh(ctx context.Context, d domain) error {
	lookup, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	resolved, resolveErr := lookupIPs(lookup, d.Name)
	now := time.Now().Unix()
	return s.tx(func(tx *sql.Tx) error {
		message := ""
		if resolveErr != nil {
			message = resolveErr.Error()
		}
		result, err := tx.Exec("UPDATE domains SET last_check=?,next_check=?,last_error=? WHERE id=? AND interval_seconds=?", now, now+int64(d.Interval), message, d.ID, d.Interval)
		if err != nil {
			return err
		}
		changed, err := result.RowsAffected()
		if err != nil || changed == 0 || resolveErr != nil {
			return err
		}
		if _, err = tx.Exec("DELETE FROM domain_ips WHERE domain_id=?", d.ID); err != nil {
			return err
		}
		for _, ip := range resolved {
			if _, err = tx.Exec("INSERT OR IGNORE INTO domain_ips(domain_id,ip) VALUES(?,?)", d.ID, ip); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *store) setIP(action, raw string) error {
	ip, err := parseIP(raw)
	if err != nil {
		return err
	}
	return s.tx(func(tx *sql.Tx) error {
		switch action {
		case "add-ip":
			if _, err := tx.Exec("DELETE FROM exceptions WHERE ip=?", ip); err != nil {
				return err
			}
			_, err = tx.Exec("INSERT OR IGNORE INTO manual_ips(ip) VALUES(?)", ip)
		case "remove-manual":
			_, err = tx.Exec("DELETE FROM manual_ips WHERE ip=?", ip)
		case "exclude":
			_, err = tx.Exec("INSERT OR IGNORE INTO exceptions(ip) VALUES(?)", ip)
		case "restore":
			_, err = tx.Exec("DELETE FROM exceptions WHERE ip=?", ip)
		default:
			err = fmt.Errorf("unknown address action")
		}
		return err
	})
}
