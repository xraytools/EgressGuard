package main

import (
	"net"
	"net/netip"
	"testing"
)

func TestDashboardURLForListener(t *testing.T) {
	addresses := []net.Addr{}
	for _, raw := range []string{"127.0.0.1/8", "192.168.1.2/24", "1.1.1.4/24", "2606:4700::4/64", "198.18.0.1/16"} {
		ip, prefix, err := net.ParseCIDR(raw)
		if err != nil {
			t.Fatal(err)
		}
		prefix.IP = ip
		addresses = append(addresses, prefix)
	}
	for _, scenario := range []struct {
		listen, want string
		tls          bool
		addresses    []net.Addr
	}{
		{"127.0.0.1:8787", "http://127.0.0.1:8787/", false, addresses},
		{"[::]:8787", "http://192.168.1.2:8787/", false, []net.Addr{addresses[1], addresses[4]}},
		{"0.0.0.0:8787", "https://1.1.1.4:8787/", true, addresses},
		{"[::]:8787", "https://[2606:4700::4]:8787/", true, addresses[3:]},
		{"0.0.0.0:8787", "https://127.0.0.1:8787/", true, addresses[3:]},
	} {
		if got := dashboardURLForListener(netip.MustParseAddrPort(scenario.listen), scenario.addresses, scenario.tls); got != scenario.want {
			t.Errorf("dashboard for %q = %q, want %q", scenario.listen, got, scenario.want)
		}
	}
}
