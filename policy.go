package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const maxSnapshot = 32 << 20
const tableName = "egressguard"

func lookupIPs(ctx context.Context, name string) ([]string, error) {
	resolver := &net.Resolver{PreferGo: true, StrictErrors: true}
	resolved, err := resolver.LookupNetIP(ctx, "ip", name+".")
	if err != nil {
		return nil, err
	}
	unique := map[string]bool{}
	var ips []string
	for _, candidate := range resolved {
		ip, err := parseIP(candidate.Unmap().String())
		if err == nil && !unique[ip] {
			unique[ip] = true
			ips = append(ips, ip)
		}
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("no usable IPv4 or IPv6 addresses returned")
	}
	return ips, nil
}

func revision(ips []string) string {
	h := sha256.Sum256([]byte(strings.Join(ips, "\n")))
	return hex.EncodeToString(h[:])
}

func createSnapshot(dir string, ips []string) ([]byte, error) {
	f, err := os.CreateTemp(dir, "snapshot-*.sqlite")
	if err != nil {
		return nil, err
	}
	path := f.Name()
	defer os.Remove(path)
	if err = f.Close(); err != nil {
		return nil, err
	}
	db, err := openDB(path, false)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE addresses (ip TEXT PRIMARY KEY NOT NULL);
 CREATE TABLE metadata (revision TEXT NOT NULL);
 PRAGMA user_version=1;`)
	if err != nil {
		return nil, err
	}
	s := store{db}
	err = s.tx(func(tx *sql.Tx) error {
		if _, err := tx.Exec("INSERT INTO metadata(revision) VALUES(?)", revision(ips)); err != nil {
			return err
		}
		stmt, err := tx.Prepare("INSERT INTO addresses(ip) VALUES(?)")
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, ip := range ips {
			if _, err = stmt.Exec(ip); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err = db.Close(); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
}

func readSnapshot(path string) ([]string, string, error) {
	db, err := openDB(path, true)
	if err != nil {
		return nil, "", err
	}
	defer db.Close()
	var version int
	if err = db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 1 {
		return nil, "", fmt.Errorf("unsupported snapshot format")
	}
	var saved string
	if err = db.QueryRow("SELECT revision FROM metadata").Scan(&saved); err != nil {
		return nil, "", err
	}
	rows, err := db.Query("SELECT ip FROM addresses ORDER BY ip")
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	var ips []string
	for rows.Next() {
		var ip string
		if err = rows.Scan(&ip); err != nil {
			return nil, "", err
		}
		if normalized, err := parseDestination(ip); err != nil || normalized != ip {
			return nil, "", fmt.Errorf("invalid IP in snapshot")
		}
		ips = append(ips, ip)
	}
	if err = rows.Err(); err != nil {
		return nil, "", err
	}
	if revision(ips) != saved {
		return nil, "", fmt.Errorf("snapshot revision does not match contents")
	}
	return ips, saved, nil
}

type firewall struct {
	binary    string
	applied   string
	appliedAt time.Time
}

func (f *firewall) run(ctx context.Context, input string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, f.binary, args...)
	if input != "" {
		cmd.Stdin = strings.NewReader(input)
	}
	output, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("nft %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(output)))
	}
	return output, nil
}

func nftBatch(ips []string, exists, replace bool) (string, error) {
	var commands bytes.Buffer
	if exists && replace {
		fmt.Fprintf(&commands, "delete table inet %s\n", tableName)
		exists = false
	}
	if exists {
		fmt.Fprintf(&commands, "flush set inet %[1]s blocked_v4\nflush set inet %[1]s blocked_v6\n", tableName)
	} else {
		fmt.Fprintf(&commands, `add table inet %[1]s
add set inet %[1]s blocked_v4 { type ipv4_addr; flags interval; auto-merge; }
add set inet %[1]s blocked_v6 { type ipv6_addr; flags interval; auto-merge; }
add chain inet %[1]s output { type filter hook output priority -10; policy accept; }
add chain inet %[1]s forward { type filter hook forward priority -10; policy accept; }
add rule inet %[1]s output ip daddr @blocked_v4 counter drop
add rule inet %[1]s output ip6 daddr @blocked_v6 counter drop
add rule inet %[1]s forward ip daddr @blocked_v4 counter drop
add rule inet %[1]s forward ip6 daddr @blocked_v6 counter drop
`, tableName)
	}
	var v4, v6 []string
	for _, ip := range ips {
		if normalized, err := parseDestination(ip); err != nil || normalized != ip {
			return "", fmt.Errorf("invalid firewall destination")
		}
		prefix, err := destinationPrefix(ip)
		if err != nil {
			return "", fmt.Errorf("invalid firewall destination: %w", err)
		}
		if prefix.Addr().Is4() {
			v4 = append(v4, ip)
		} else {
			v6 = append(v6, ip)
		}
	}
	if len(v4) > 0 {
		fmt.Fprintf(&commands, "add element inet %s blocked_v4 { %s }\n", tableName, strings.Join(v4, ", "))
	}
	if len(v6) > 0 {
		fmt.Fprintf(&commands, "add element inet %s blocked_v6 { %s }\n", tableName, strings.Join(v6, ", "))
	}
	return commands.String(), nil
}

func (f *firewall) apply(ctx context.Context, ips []string, rev string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	output, err := f.run(ctx, "", "-j", "list", "tables")
	if err != nil {
		return err
	}
	var state struct {
		NFT []struct {
			Table *struct{ Family, Name string }
		} `json:"nftables"`
	}
	if err = json.Unmarshal(output, &state); err != nil {
		return fmt.Errorf("decode nft table list: %w", err)
	}
	exists := false
	for _, item := range state.NFT {
		if item.Table != nil && item.Table.Family == "inet" && item.Table.Name == tableName {
			exists = true
		}
	}
	if exists && f.applied == rev {
		return nil
	}
	batch, err := nftBatch(ips, exists, f.applied == "")
	if err != nil {
		return err
	}
	if _, err = f.run(ctx, batch, "-f", "-"); err != nil {
		return err
	}
	f.applied = rev
	f.appliedAt = time.Now()
	return nil
}

func stageSnapshot(dir string, payload []byte) (string, error) {
	f, err := os.CreateTemp(dir, "incoming-*.sqlite")
	if err != nil {
		return "", err
	}
	path := f.Name()
	if _, err = f.Write(payload); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(path)
		return "", err
	}
	return path, nil
}

func snapshotPath(dir string) string { return filepath.Join(dir, "policy.sqlite") }
