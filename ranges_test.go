package main

import (
	"net/netip"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestCIDRExceptionsAndSnapshot(t *testing.T) {
	c := testCentral(t)
	for _, rule := range []struct{ action, destination string }{
		{"add-ip", "192.0.2.48/24"},
		{"add-ip", "192.0.2.200"},
		{"add-ip", "2001:db8::17/124"},
		{"exclude", "192.0.2.0/25"},
		{"exclude", "192.0.2.200"},
		{"exclude", "2001:db8::11"},
	} {
		if err := c.setIP(rule.action, rule.destination); err != nil {
			t.Fatal(err)
		}
	}
	got, err := c.effectiveIPs()
	if err != nil {
		t.Fatal(err)
	}
	for address, blocked := range map[string]bool{
		"192.0.2.5": false, "192.0.2.127": false, "192.0.2.128": true,
		"192.0.2.199": true, "192.0.2.200": false, "192.0.2.201": true,
		"192.0.2.255": true, "192.0.3.0": false,
		"2001:db8::10": true, "2001:db8::11": false, "2001:db8::1f": true, "2001:db8::20": false,
	} {
		ip := netip.MustParseAddr(address)
		var matches int
		for _, destination := range got {
			prefix, err := destinationPrefix(destination)
			if err != nil {
				t.Fatal(err)
			}
			if prefix.Contains(ip) {
				matches++
			}
		}
		if matches > 1 || (matches == 1) != blocked {
			t.Errorf("%s matched %d intervals; want blocked=%t", ip, matches, blocked)
		}
	}
	data, err := createSnapshot(c.dir, got)
	if err != nil {
		t.Fatal(err)
	}
	path, err := stageSnapshot(c.dir, data)
	if err != nil {
		t.Fatal(err)
	}
	fromNode, hash, err := readSnapshot(path)
	if err != nil || hash != revision(got) || !reflect.DeepEqual(got, fromNode) {
		t.Fatalf("snapshot round trip failed: %v %v", fromNode, err)
	}
	batch, err := nftBatch(fromNode, true, true)
	if err != nil || !strings.Contains(batch, "delete table inet egressguard") ||
		!strings.Contains(batch, "flags interval") || !strings.Contains(batch, "blocked_v6 {") {
		t.Fatalf("range firewall batch: %s (%v)", batch, err)
	}
}

func TestMigrateSharedTargets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "central.sqlite")
	db, err := openDB(path, false)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE domains (
 id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT UNIQUE NOT NULL, interval_seconds INTEGER NOT NULL,
 next_check INTEGER NOT NULL DEFAULT 0, last_check INTEGER NOT NULL DEFAULT 0, last_error TEXT NOT NULL DEFAULT ''
);
CREATE TABLE domain_ips (
 domain_id INTEGER NOT NULL REFERENCES domains(id) ON DELETE CASCADE, ip TEXT NOT NULL, PRIMARY KEY(domain_id, ip)
);
CREATE TABLE manual_ips(ip TEXT PRIMARY KEY);
CREATE TABLE exceptions(ip TEXT PRIMARY KEY);
INSERT INTO domains(name,interval_seconds) VALUES('a.example',60),('b.example',60);
INSERT INTO domain_ips VALUES(1,'192.0.2.1'),(2,'192.0.2.1');
INSERT INTO manual_ips VALUES('192.0.2.1');
INSERT INTO exceptions VALUES('192.0.2.1');`)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	for _, pass := range []string{"migration", "reopen"} {
		s, err := openStore(path)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := s.addresses()
		s.db.Close()
		if err != nil || len(rows) != 1 || rows[0].Source != "a.example, b.example" || !rows[0].Manual || !rows[0].Excluded {
			t.Fatalf("%s read %v (%v)", pass, rows, err)
		}
	}
}

func TestNodeInstallLine(t *testing.T) {
	key := strings.Repeat("a", 64)
	for uri, expected := range map[string]string{
		"http://198.51.100.10:8787/":  "--ip=198.51.100.10 --port=8787 --key=" + key,
		"https://[2001:db8::1]:9443/": "--ip=2001:db8::1 --port=9443 --key=" + key + " --https",
		"https://guard.example/":      "--ip=guard.example --port=443 --key=" + key + " --https",
	} {
		endpoint, err := url.Parse(uri)
		if err != nil {
			t.Fatal(err)
		}
		command := nodeInstallLine(endpoint, key)
		if !strings.HasSuffix(command, expected) || !strings.Contains(command, "@ install --node") {
			t.Error("install command omitted the separate node arguments")
		}
	}
}
