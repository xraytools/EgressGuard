package main

import (
	"errors"
	"net/netip"
	"slices"
	"strings"
)

func parseDestination(value string) (string, error) {
	value = strings.TrimSpace(value)
	if !strings.Contains(value, "/") {
		return parseIP(value)
	}
	prefix, err := netip.ParsePrefix(value)
	if err != nil || prefix.Addr().Is4In6() {
		return "", errors.New("enter an IPv4 or IPv6 address or CIDR range")
	}
	prefix = prefix.Masked()
	if prefix.IsSingleIP() {
		return parseIP(prefix.Addr().String())
	}
	return prefix.String(), nil
}

func destinationPrefix(destination string) (netip.Prefix, error) {
	if strings.Contains(destination, "/") {
		return netip.ParsePrefix(destination)
	}
	address, err := netip.ParseAddr(destination)
	if err != nil {
		return netip.Prefix{}, err
	}
	return netip.PrefixFrom(address, address.BitLen()), nil
}

type destinationRange struct{ first, last netip.Addr }

func prefixEnd(prefix netip.Prefix) netip.Addr {
	address := prefix.Masked().Addr()
	bytes := address.AsSlice()
	for bit := prefix.Bits(); bit < address.BitLen(); bit++ {
		bytes[bit/8] |= 1 << (7 - bit%8)
	}
	last, _ := netip.AddrFromSlice(bytes)
	return last
}

func unionRanges(destinations []string) ([]destinationRange, error) {
	ranges := make([]destinationRange, 0, len(destinations))
	for _, destination := range destinations {
		prefix, err := destinationPrefix(destination)
		if err != nil {
			return nil, err
		}
		ranges = append(ranges, destinationRange{prefix.Addr(), prefixEnd(prefix)})
	}
	slices.SortFunc(ranges, func(a, b destinationRange) int { return a.first.Compare(b.first) })
	merged := ranges[:0]
	for _, current := range ranges {
		if len(merged) > 0 {
			last := &merged[len(merged)-1]
			if last.last.BitLen() == current.first.BitLen() &&
				(current.first.Compare(last.last) <= 0 || current.first == last.last.Next()) {
				if current.last.Compare(last.last) > 0 {
					last.last = current.last
				}
				continue
			}
		}
		merged = append(merged, current)
	}
	return merged, nil
}

func effectiveDestinations(blocks, exceptions []string) ([]string, error) {
	hasRanges := func(destinations []string) bool {
		return slices.ContainsFunc(destinations, func(destination string) bool { return strings.Contains(destination, "/") })
	}
	if !hasRanges(blocks) && !hasRanges(exceptions) {
		excluded := make(map[string]bool, len(exceptions))
		for _, address := range exceptions {
			excluded[address] = true
		}
		filtered := slices.DeleteFunc(slices.Clone(blocks), func(address string) bool { return excluded[address] })
		slices.Sort(filtered)
		return slices.Compact(filtered), nil
	}

	blocked, err := unionRanges(blocks)
	if err != nil {
		return nil, err
	}
	allowed, err := unionRanges(exceptions)
	if err != nil {
		return nil, err
	}
	var result []string
	nextException := 0
	for _, block := range blocked {
		first := block.first
		for nextException < len(allowed) {
			exception := allowed[nextException]
			if exception.last.Compare(first) < 0 {
				nextException++
				continue
			}
			if exception.first.Compare(block.last) > 0 {
				break
			}
			if first.Compare(exception.first) < 0 {
				result = appendPrefixes(result, first, exception.first.Prev())
			}
			if exception.last.Compare(block.last) >= 0 {
				first = netip.Addr{}
				break
			}
			first = exception.last.Next()
			nextException++
		}
		if first.IsValid() {
			result = appendPrefixes(result, first, block.last)
		}
	}
	slices.Sort(result)
	return result, nil
}

func appendPrefixes(result []string, first, last netip.Addr) []string {
	for first.IsValid() && first.Compare(last) <= 0 {
		prefix := netip.PrefixFrom(first, first.BitLen())
		for bits := prefix.Bits() - 1; bits > 0; bits-- {
			larger := netip.PrefixFrom(first, bits)
			if larger.Masked().Addr() != first || prefixEnd(larger).Compare(last) > 0 {
				break
			}
			prefix = larger
		}
		if prefix.IsSingleIP() {
			result = append(result, first.String())
		} else {
			result = append(result, prefix.String())
		}
		first = prefixEnd(prefix).Next()
	}
	return result
}
