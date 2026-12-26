package main

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPublicListenerAddress(t *testing.T) {
	addresses := []net.Addr{
		&net.IPNet{IP: net.ParseIP("10.0.0.4"), Mask: net.CIDRMask(24, 32)},
		&net.IPNet{IP: net.ParseIP("2606:4700::4"), Mask: net.CIDRMask(64, 128)},
		&net.IPNet{IP: net.ParseIP("1.1.1.4"), Mask: net.CIDRMask(24, 32)},
	}
	for _, scenario := range []struct {
		supplied, ip, bind string
	}{
		{"", "1.1.1.4", "1.1.1.4"},
		{"2606:4700::4", "2606:4700::4", "2606:4700::4"},
		{"8.8.8.4", "8.8.8.4", "0.0.0.0"},
		{"2606:4700::5", "2606:4700::5", "::"},
	} {
		ip, bindHost, err := publicListenerAddress(scenario.supplied, addresses)
		if err != nil || ip.String() != scenario.ip || bindHost != scenario.bind {
			t.Errorf("listener for %q = %s, %q, %v", scenario.supplied, ip, bindHost, err)
		}
	}
	for _, input := range []string{"127.0.0.1", "10.0.0.4", "100.64.0.4", "192.0.2.1", "2001:db8::1", "host.example"} {
		if _, _, err := publicListenerAddress(input, addresses); err == nil {
			t.Errorf("accepted non-public or invalid IP %q", input)
		}
	}
	if _, _, err := publicListenerAddress("", addresses[:1]); err == nil {
		t.Error("accepted a private-only interface set without a public IP override")
	}
}

func TestUpdateCentralTLS(t *testing.T) {
	original := []byte("# keep this comment\nEGRESSGUARD_LISTEN=127.0.0.1:8787\nEGRESSGUARD_TLS_CERT=\nEGRESSGUARD_TLS_KEY=\nCUSTOM_SETTING=on\n")
	updated := updateCentralTLS(original, "1.1.1.4:8787", "/etc/example/fullchain.pem", "/etc/example/privkey.pem")
	for key, expected := range map[string]string{
		"EGRESSGUARD_LISTEN":   "1.1.1.4:8787",
		"EGRESSGUARD_TLS_CERT": "/etc/example/fullchain.pem",
		"EGRESSGUARD_TLS_KEY":  "/etc/example/privkey.pem",
		"CUSTOM_SETTING":       "on",
	} {
		if got := centralSetting(updated, key); got != expected {
			t.Errorf("%s = %q, want %q", key, got, expected)
		}
		if strings.Count(string(updated), key+"=") != 1 {
			t.Errorf("%s should occur exactly once in %s", key, updated)
		}
	}
	if !strings.HasPrefix(string(updated), "# keep this comment\n") {
		t.Fatal("central settings lost their comment")
	}
}

func TestCertbotVersionRequirement(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "certbot")
	for version, supported := range map[string]bool{"5.3.2": false, "5.4.0": true, "5.12.1": true, "6.0.0": true, "unknown": false} {
		script := "#!/bin/sh\nprintf '%s\\n' 'certbot " + version + "'\n"
		if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		if got := certbotSupportsIP(context.Background(), binary); got != supported {
			t.Errorf("Certbot %s supported = %t, want %t", version, got, supported)
		}
	}
}
