package route

import (
	"net/netip"
	"slices"
	"strings"
)

// A list is rule text in any of the common forms, told apart line by line:
//
//	DOMAIN,example.com           Clash classical (also as a YAML payload);
//	DOMAIN-SUFFIX,example.com    other types, and options such as
//	DOMAIN-KEYWORD,example       no-resolve, are ignored
//	IP-CIDR,192.0.2.0/24
//	IP-CIDR6,2001:db8::/32
//	+.example.com                a domain and its subdomains (also .example.com)
//	example.com                  that domain only
//	192.0.2.0/24, 192.0.2.1      networks and addresses
//
// Rules never resolve a name: domain rules match targets given by name,
// IP rules targets given by address.
type list struct {
	domains  map[string]bool // true: subdomains too
	keywords []string
	nets     []netip.Prefix // sorted, none inside another
}

func parse(text string) *list {
	l := &list{domains: make(map[string]bool)}
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		line = strings.TrimSpace(strings.TrimPrefix(line, "- "))
		line = strings.Trim(line, `'"`)
		if line == "" || line[0] == '#' || strings.HasPrefix(line, "//") || line == "payload:" {
			continue
		}
		typ, value, classical := strings.Cut(line, ",")
		if !classical {
			value = typ
			switch {
			case strings.HasPrefix(value, "+."), strings.HasPrefix(value, "*."):
				typ, value = "DOMAIN-SUFFIX", value[2:]
			case value[0] == '.':
				typ, value = "DOMAIN-SUFFIX", value[1:]
			case strings.Contains(value, "/"):
				typ = "IP-CIDR"
			default:
				typ = "DOMAIN"
				if ip, err := netip.ParseAddr(value); err == nil {
					typ, value = "IP-CIDR", netip.PrefixFrom(ip, ip.BitLen()).String()
				}
			}
		}
		value, _, _ = strings.Cut(value, ",")
		value = strings.TrimSpace(value)
		switch typ {
		case "DOMAIN", "DOMAIN-SUFFIX":
			d := strings.ToLower(strings.TrimSuffix(value, "."))
			if d != "" && !l.domains[d] {
				l.domains[d] = typ == "DOMAIN-SUFFIX"
			}
		case "DOMAIN-KEYWORD":
			if value != "" {
				l.keywords = append(l.keywords, strings.ToLower(value))
			}
		case "IP-CIDR", "IP-CIDR6":
			if p, err := netip.ParsePrefix(value); err == nil {
				l.nets = append(l.nets, p.Masked())
			}
		}
	}
	slices.SortFunc(l.nets, func(a, b netip.Prefix) int {
		if c := a.Addr().Compare(b.Addr()); c != 0 {
			return c
		}
		return a.Bits() - b.Bits()
	})
	// Networks either nest or are disjoint: keep the outermost.
	n := 0
	for _, p := range l.nets {
		if n == 0 || !l.nets[n-1].Contains(p.Addr()) {
			l.nets[n] = p
			n++
		}
	}
	l.nets = l.nets[:n]
	return l
}

// match reports whether a target, a name or an address, is on the list.
func (l *list) match(host string, ip netip.Addr) bool {
	if ip.IsValid() {
		i, _ := slices.BinarySearchFunc(l.nets, ip, func(p netip.Prefix, ip netip.Addr) int {
			if p.Addr().Compare(ip) > 0 {
				return 1
			}
			return -1
		})
		return i > 0 && l.nets[i-1].Contains(ip)
	}
	if _, ok := l.domains[host]; ok {
		return true
	}
	for i := 0; i < len(host); i++ {
		if host[i] == '.' && l.domains[host[i+1:]] {
			return true
		}
	}
	for _, k := range l.keywords {
		if strings.Contains(host, k) {
			return true
		}
	}
	return false
}
