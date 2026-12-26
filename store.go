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
CREATE TABLE IF NOT EXISTS targets (
 id INTEGER PRIMARY KEY, destination TEXT NOT NULL UNIQUE, manual INTEGER NOT NULL DEFAULT 0,
 excluded INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS domain_targets (
 domain_id INTEGER NOT NULL REFERENCES domains(id) ON DELETE CASCADE,
 target_id INTEGER NOT NULL REFERENCES targets(id) ON DELETE CASCADE,
 PRIMARY KEY (domain_id, target_id)
);
CREATE INDEX IF NOT EXISTS domain_targets_lookup ON domain_targets(target_id);
CREATE TABLE IF NOT EXISTS nodes (
 id TEXT PRIMARY KEY NOT NULL, name TEXT UNIQUE NOT NULL, key_hash TEXT UNIQUE NOT NULL,
 active INTEGER NOT NULL DEFAULT 1, last_seen INTEGER NOT NULL DEFAULT 0,
 applied_at INTEGER NOT NULL DEFAULT 0, revision TEXT NOT NULL DEFAULT '', last_error TEXT NOT NULL DEFAULT ''
);
`

const migrateTargets = `
CREATE TABLE IF NOT EXISTS domain_ips (
 domain_id INTEGER NOT NULL REFERENCES domains(id) ON DELETE CASCADE, ip TEXT NOT NULL,
 PRIMARY KEY (domain_id, ip)
);
CREATE TABLE IF NOT EXISTS manual_ips (ip TEXT PRIMARY KEY NOT NULL);
CREATE TABLE IF NOT EXISTS exceptions (ip TEXT PRIMARY KEY NOT NULL);

INSERT INTO targets(destination, manual, excluded)
 SELECT ip, EXISTS(SELECT 1 FROM manual_ips WHERE manual_ips.ip=all_targets.ip),
  EXISTS(SELECT 1 FROM exceptions WHERE exceptions.ip=all_targets.ip)
 FROM (SELECT ip FROM manual_ips UNION SELECT ip FROM domain_ips UNION SELECT ip FROM exceptions) all_targets;
INSERT INTO domain_targets(domain_id,target_id)
 SELECT domain_id,targets.id FROM domain_ips JOIN targets ON destination=domain_ips.ip;
DROP TABLE domain_ips;
DROP TABLE manual_ips;
DROP TABLE exceptions;
PRAGMA user_version=1;
`

type domain struct {
	ID        int64
	Name      string
	Interval  int
	LastCheck int64
	Error     string
}
type address struct {
	IP, Source string
	Manual     bool
	Excluded   bool
	Blocking   bool
}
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
	s := &store{db}
	err = s.tx(func(tx *sql.Tx) error {
		var version int
		if err := tx.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
			return err
		}
		if version > 1 {
			return fmt.Errorf("unsupported central database schema version %d", version)
		}
		if _, err := tx.Exec(schema); err != nil {
			return err
		}
		if version == 0 {
			_, err := tx.Exec(migrateTargets)
			return err
		}
		return nil
	})
	if err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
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

func (s *store) addresses() ([]address, error) {
	rows, err := s.db.Query(`SELECT destination,manual,excluded,COALESCE(
   (SELECT group_concat(name, ', ') FROM (
    SELECT name FROM domain_targets JOIN domains ON domains.id=domain_id
     WHERE target_id=targets.id ORDER BY name)), '')
  FROM targets ORDER BY destination`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []address
	for rows.Next() {
		var item address
		if err := rows.Scan(&item.IP, &item.Manual, &item.Excluded, &item.Source); err != nil {
			return nil, err
		}
		item.Blocking = item.Manual || item.Source != ""
		result = append(result, item)
	}
	return result, rows.Err()
}

func (s *store) effectiveIPs() ([]string, error) {
	rows, err := s.db.Query(`SELECT destination,excluded,
  manual OR EXISTS(SELECT 1 FROM domain_targets WHERE target_id=targets.id)
  FROM targets`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var blocks, exceptions []string
	for rows.Next() {
		var destination string
		var excluded, blocked bool
		if err := rows.Scan(&destination, &excluded, &blocked); err != nil {
			return nil, err
		}
		if excluded {
			exceptions = append(exceptions, destination)
		}
		if blocked {
			blocks = append(blocks, destination)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return effectiveDestinations(blocks, exceptions)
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
		return saveResolvedTargets(tx, d.ID, resolved)
	})
}

func saveResolvedTargets(tx *sql.Tx, domainID int64, resolved []string) error {
	if _, err := tx.Exec("DELETE FROM domain_targets WHERE domain_id=?", domainID); err != nil {
		return err
	}
	for _, ip := range resolved {
		if _, err := tx.Exec("INSERT OR IGNORE INTO targets(destination) VALUES(?)", ip); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO domain_targets(domain_id,target_id)
    SELECT ?, id FROM targets WHERE destination=?`, domainID, ip); err != nil {
			return err
		}
	}
	return pruneTargets(tx)
}

func pruneTargets(tx *sql.Tx) error {
	_, err := tx.Exec(`DELETE FROM targets WHERE manual=0 AND excluded=0 AND
  NOT EXISTS(SELECT 1 FROM domain_targets WHERE target_id=targets.id)`)
	return err
}

func (s *store) removeDomain(name string) error {
	return s.tx(func(tx *sql.Tx) error {
		if _, err := tx.Exec("DELETE FROM domains WHERE name=?", name); err != nil {
			return err
		}
		return pruneTargets(tx)
	})
}

func (s *store) setIP(action, raw string) error {
	ip, err := parseDestination(raw)
	if err != nil {
		return err
	}
	return s.tx(func(tx *sql.Tx) error {
		switch action {
		case "add-ip":
			_, err = tx.Exec(`INSERT INTO targets(destination,manual) VALUES(?,1)
    ON CONFLICT(destination) DO UPDATE SET manual=1,excluded=0`, ip)
		case "remove-manual":
			_, err = tx.Exec("UPDATE targets SET manual=0 WHERE destination=?", ip)
		case "exclude":
			_, err = tx.Exec(`INSERT INTO targets(destination,excluded) VALUES(?,1)
    ON CONFLICT(destination) DO UPDATE SET excluded=1`, ip)
		case "restore":
			_, err = tx.Exec("UPDATE targets SET excluded=0 WHERE destination=?", ip)
		default:
			return fmt.Errorf("unknown address action")
		}
		if err != nil {
			return err
		}
		return pruneTargets(tx)
	})
}
