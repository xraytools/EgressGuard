package main

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testCentral(t *testing.T) *central {
	t.Helper()
	dir := t.TempDir()
	s, err := openStore(filepath.Join(dir, "central.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.db.Close() })
	return &central{store: s, dir: dir, csrf: "test-csrf"}
}

func TestEffectiveAddressesRetainIndependentSources(t *testing.T) {
	c := testCentral(t)
	for _, domain := range []string{"a.example", "b.example"} {
		result, err := c.db.Exec("INSERT INTO domains(name,interval_seconds) VALUES(?,3600)", domain)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := result.LastInsertId()
		if err := c.tx(func(tx *sql.Tx) error { return saveResolvedTargets(tx, id, []string{"192.0.2.1", "192.0.2.1"}) }); err != nil {
			t.Fatal(err)
		}
	}
	assertCount := func(n int) {
		t.Helper()
		ips, err := c.effectiveIPs()
		if err != nil || len(ips) != n {
			t.Fatalf("effective IPs = %v, %v; want %d", ips, err, n)
		}
	}
	assertCount(1)
	targets, err := c.addresses()
	if err != nil || len(targets) != 1 || targets[0].Source != "a.example, b.example" {
		t.Fatalf("shared address = %v, %v", targets, err)
	}
	if err := c.removeDomain("a.example"); err != nil {
		t.Fatal(err)
	}
	assertCount(1)
	if err := c.setIP("add-ip", "192.0.2.1"); err != nil {
		t.Fatal(err)
	}
	if err := c.removeDomain("b.example"); err != nil {
		t.Fatal(err)
	}
	assertCount(1)
	if err := c.setIP("exclude", "192.0.2.1"); err != nil {
		t.Fatal(err)
	}
	assertCount(0)
	if err := c.setIP("restore", "192.0.2.1"); err != nil {
		t.Fatal(err)
	}
	assertCount(1)
	if err := c.setIP("remove-manual", "192.0.2.1"); err != nil {
		t.Fatal(err)
	}
	assertCount(0)
}

func TestNodeSnapshotAndRevocation(t *testing.T) {
	c := testCentral(t)
	key := strings.Repeat("a", 64)
	if _, err := c.db.Exec("INSERT INTO nodes(id,name,key_hash) VALUES(?,?,?)", "node-id", "test-node", tokenHash(key)); err != nil {
		t.Fatal(err)
	}
	if err := c.setIP("add-ip", "2001:db8::1"); err != nil {
		t.Fatal(err)
	}
	if err := c.setIP("add-ip", "192.0.2.4"); err != nil {
		t.Fatal(err)
	}
	request := func(method, path, bearer, etag, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "https://guard.example"+path, strings.NewReader(body))
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		if etag != "" {
			r.Header.Set("If-None-Match", etag)
		}
		w := httptest.NewRecorder()
		c.handler().ServeHTTP(w, r)
		return w
	}
	if r := request("GET", "/v1/snapshot", "", "", ""); r.Code != 401 {
		t.Fatal(r.Code)
	}
	r := request("GET", "/v1/snapshot", key, "", "")
	if r.Code != 200 {
		t.Fatalf("snapshot: %d %s", r.Code, r.Body.String())
	}
	path, err := stageSnapshot(t.TempDir(), r.Body.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	ips, rev, err := readSnapshot(path)
	if err != nil || strings.Join(ips, ",") != "192.0.2.4,2001:db8::1" {
		t.Fatalf("unexpected snapshot: %v %v", ips, err)
	}
	if bytes := r.Body.String(); strings.Contains(bytes, "test-node") || strings.Contains(bytes, tokenHash(key)) {
		t.Fatal("snapshot includes private metadata")
	}
	if w := request("GET", "/v1/snapshot", key, r.Header().Get("ETag"), ""); w.Code != 304 {
		t.Fatal(w.Code)
	}
	if w := request("POST", "/v1/report", key, "", `{"revision":"`+rev+`"}`); w.Code != 204 {
		t.Fatal(w.Code)
	}
	nodes, err := c.nodes()
	if err != nil || len(nodes) != 1 || nodes[0].Seen == 0 || nodes[0].Applied == 0 || nodes[0].Revision != rev {
		t.Fatalf("%+v %v", nodes, err)
	}
	if _, err = c.db.Exec("UPDATE nodes SET active=0"); err != nil {
		t.Fatal(err)
	}
	if w := request("GET", "/v1/snapshot", key, "", ""); w.Code != 401 {
		t.Fatal(w.Code)
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (fn transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestFailedSnapshotKeepsPreviousFirewallPolicy(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "nft")
	var commands string
	fake := `#!/bin/sh
if [ "$1" = "-j" ]; then
 printf '%s\n' '{"nftables":[]}'
else
 cat >> "$0.log"
fi
`
	if err := os.WriteFile(binary, []byte(fake), 0700); err != nil {
		t.Fatal(err)
	}
	source, _ := url.Parse("https://central.example")
	a := &agent{dir: dir, central: source, firewall: &firewall{binary: binary}, client: &http.Client{}}
	ctx := context.Background()
	send := func(data []byte, tag string) {
		a.client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: http.Header{"Etag": {tag}}, Body: io.NopCloser(strings.NewReader(string(data)))}, nil
		})
	}
	ips := []string{"192.0.2.5", "2001:db8::1"}
	snapshot, err := createSnapshot(dir, ips)
	if err != nil {
		t.Fatal(err)
	}
	send(snapshot, `"`+revision(ips)+`"`)
	if err := a.sync(ctx); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(binary + ".log")
	if err != nil {
		t.Fatal(err)
	}
	commands = string(data)
	if !strings.Contains(commands, "add element inet egressguard blocked_v4 { 192.0.2.5 }") ||
		!strings.Contains(commands, "add element inet egressguard blocked_v6 { 2001:db8::1 }") {
		t.Fatal(commands)
	}
	send([]byte("invalid SQLite file"), `"wrong"`)
	if err := a.sync(ctx); err == nil {
		t.Fatal("invalid snapshot was accepted")
	}
	data, err = os.ReadFile(binary + ".log")
	if err != nil || string(data) != commands {
		t.Fatal("firewall changed after a failed sync")
	}
	previous, rev, err := readSnapshot(snapshotPath(dir))
	if err != nil || strings.Join(previous, ",") != strings.Join(ips, ",") || rev != revision(ips) {
		t.Fatalf("cached policy changed: %v %v", previous, err)
	}
}

func TestLocalPolicyStatus(t *testing.T) {
	c := testCentral(t)
	binary := filepath.Join(c.dir, "nft")
	fake := `#!/bin/sh
if [ "$1" = "-j" ]; then
	if [ -f "$0.table" ]; then
		printf '%s\n' '{"nftables":[{"table":{"family":"inet","name":"egressguard"}}]}'
	else
		printf '%s\n' '{"nftables":[]}'
	fi
else
	if [ -f "$0.fail" ]; then
		echo "firewall update failed" >&2
		exit 1
	fi
	cat >/dev/null
	touch "$0.table"
fi
`
	if err := os.WriteFile(binary, []byte(fake), 0700); err != nil {
		t.Fatal(err)
	}
	c.firewall = &firewall{binary: binary}
	ctx := context.Background()
	apply := func() {
		t.Helper()
		if err := c.applyLocalPolicy(ctx); err != nil {
			t.Fatal(err)
		}
	}
	assertRow := func(label string, status localPolicyStatus) {
		t.Helper()
		w := httptest.NewRecorder()
		c.show(w, httptest.NewRequest(http.MethodGet, "/", nil))
		html := w.Body.String()
		if w.Code != http.StatusOK {
			t.Fatalf("dashboard status = %d", w.Code)
		}
		_, row, found := strings.Cut(html, "Central (local)")
		row, _, _ = strings.Cut(row, "</tr>")
		if !found || !strings.Contains(row, ">"+label+"</span>") || !strings.Contains(row, status.Revision) {
			t.Fatalf("local row missing status %q or revision %q: %s", label, status.Revision, row)
		}
		if status.AppliedAt > 0 && !strings.Contains(row, time.Unix(status.AppliedAt, 0).UTC().Format("2006-01-02 15:04:05 UTC")) {
			t.Fatalf("local row missing last successful apply: %s", row)
		}
	}

	apply()
	first := c.localPolicyStatus()
	firstAppliedAt := c.firewall.appliedAt
	if first.AppliedAt == 0 || first.Revision != revision(nil) || first.Error != "" {
		t.Fatalf("initial local status = %+v", first)
	}
	assertRow("Applied", first)
	apply()
	if !c.firewall.appliedAt.Equal(firstAppliedAt) {
		t.Fatal("an unchanged policy advanced the apply timestamp")
	}
	if err := c.setIP("add-ip", "192.0.2.5"); err != nil {
		t.Fatal(err)
	}
	assertRow("Pending", first)
	if err := os.WriteFile(binary+".fail", nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := c.applyLocalPolicy(ctx); err == nil {
		t.Fatal("simulated firewall error was ignored")
	}
	failed := c.localPolicyStatus()
	if failed.AppliedAt != first.AppliedAt || failed.Revision != first.Revision || !strings.Contains(failed.Error, "firewall update failed") {
		t.Fatalf("failed apply changed the last successful state: %+v", failed)
	}
	assertRow("Error", failed)
	if err := os.Remove(binary + ".fail"); err != nil {
		t.Fatal(err)
	}
	apply()
	recovered := c.localPolicyStatus()
	if recovered.Error != "" || recovered.Revision != revision([]string{"192.0.2.5"}) || !c.firewall.appliedAt.After(firstAppliedAt) {
		t.Fatalf("recovered local status = %+v", recovered)
	}
	assertRow("Applied", recovered)
}
