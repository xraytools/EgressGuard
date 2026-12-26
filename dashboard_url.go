package main

import (
	"net"
	"net/netip"
	"net/url"
)

func detectDashboardURL(listener netip.AddrPort, tlsEnabled bool) string {
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		addresses = nil
	}
	return dashboardURLForListener(listener, addresses, tlsEnabled)
}

func dashboardURLForListener(listener netip.AddrPort, addresses []net.Addr, tlsEnabled bool) string {
	ip := listener.Addr().Unmap()
	if ip.IsUnspecified() {
		ip = selectDashboardIP(ip.Is4(), addresses)
	}
	scheme := "http"
	if tlsEnabled {
		scheme = "https"
	}
	return (&url.URL{Scheme: scheme, Host: netip.AddrPortFrom(ip, listener.Port()).String(), Path: "/"}).String()
}

func selectDashboardIP(ipv4Only bool, addresses []net.Addr) netip.Addr {
	var best netip.Addr
	bestRank := -1
	for _, address := range addresses {
		prefix, err := netip.ParsePrefix(address.String())
		if err != nil {
			continue
		}
		ip := prefix.Addr().Unmap()
		if !ip.IsGlobalUnicast() || reservedDashboardIP(ip) || (ipv4Only && !ip.Is4()) {
			continue
		}
		rank := 0
		if !ip.IsPrivate() && !sharedIPv4Range.Contains(ip) {
			rank += 2
		}
		if ip.Is4() {
			rank++
		}
		if rank > bestRank || (rank == bestRank && ip.Less(best)) {
			best, bestRank = ip, rank
		}
	}
	if best.IsValid() {
		return best
	}
	if ipv4Only {
		return netip.AddrFrom4([4]byte{127, 0, 0, 1})
	}
	return netip.IPv6Loopback()
}

var sharedIPv4Range = netip.MustParsePrefix("100.64.0.0/10")
