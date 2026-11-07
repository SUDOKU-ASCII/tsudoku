package route

import (
	"encoding/binary"
	"hash/maphash"
	"math/bits"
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
//
// Names are kept as 64-bit hashes rather than strings, a fifth of the
// memory, and networks as merged ranges of integers. The hashes are keyed
// per process, so no name can be made to collide with one on a list; only
// the list text, cached as downloaded, outlives the process.
type list struct {
	domains  domains
	keywords []string
	lo4, hi4 []uint32 // IPv4 ranges, sorted and disjoint
	v6       []span   // IPv6 ranges, sorted and disjoint
}

func parse(text string) *list {
	l := &list{}
	var v4, v6 []span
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
			if d := strings.ToLower(strings.TrimSuffix(value, ".")); d != "" {
				k := hash(d) &^ 1
				if typ == "DOMAIN-SUFFIX" {
					k |= 1
				}
				l.domains.keys = append(l.domains.keys, k)
			}
		case "DOMAIN-KEYWORD":
			if value != "" {
				l.keywords = append(l.keywords, strings.ToLower(value))
			}
		case "IP-CIDR", "IP-CIDR6":
			if p, err := netip.ParsePrefix(value); err == nil {
				if p.Addr().Is4() {
					v4 = append(v4, spanOf(p))
				} else {
					v6 = append(v6, spanOf(p))
				}
			}
		}
	}
	l.domains.index()
	v4 = merge(v4)
	l.lo4, l.hi4 = make([]uint32, len(v4)), make([]uint32, len(v4))
	for i, s := range v4 {
		l.lo4[i], l.hi4[i] = uint32(s.lo.lo), uint32(s.hi.lo)
	}
	l.v6 = merge(v6)
	return l
}

// size is the number of rules, networks counted once merged.
func (l *list) size() int {
	return len(l.domains.keys) + len(l.keywords) + len(l.lo4) + len(l.v6)
}

// match reports whether a target, by address if ip is valid, or else by
// name, whose hashes are names(host), is on the list.
func (l *list) match(host string, names []uint64, ip netip.Addr) bool {
	if ip.IsValid() {
		if ip.Is4() {
			a := ip.As4()
			x := binary.BigEndian.Uint32(a[:])
			i, ok := slices.BinarySearch(l.lo4, x)
			return ok || i > 0 && x <= l.hi4[i-1]
		}
		x := u128Of(ip)
		i, ok := slices.BinarySearchFunc(l.v6, x, func(s span, x u128) int { return s.lo.cmp(x) })
		return ok || i > 0 && x.cmp(l.v6[i-1].hi) <= 0
	}
	if len(l.domains.keys) > 0 {
		for i, h := range names {
			if l.domains.has(h, i > 0) {
				return true
			}
		}
	}
	for _, k := range l.keywords {
		if strings.Contains(host, k) {
			return true
		}
	}
	return false
}

var seed = maphash.MakeSeed()

func hash(name string) uint64 { return maphash.String(seed, name) }

// names appends to buf the hashes of host and of each domain above it.
func names(host string, buf []uint64) []uint64 {
	buf = append(buf, hash(host))
	for i := range len(host) {
		if host[i] == '.' {
			buf = append(buf, hash(host[i+1:]))
		}
	}
	return buf
}

// domains is a set of name hashes, the low bit set for a name that covers
// its subdomains too, sorted and indexed by their top bits.
type domains struct {
	keys  []uint64
	start []uint32 // of each bucket in keys, and the end
	shift uint
}

func (d *domains) index() {
	slices.Sort(d.keys)
	d.keys = slices.Clone(slices.Compact(d.keys)) // without the slack
	b := max(bits.Len(uint(len(d.keys)))-1, 0)    // some 1.5 keys a bucket
	d.shift = 64 - uint(b)
	d.start = make([]uint32, 1<<b+1)
	for _, k := range d.keys {
		d.start[k>>d.shift+1]++
	}
	for i := 1; i < len(d.start); i++ {
		d.start[i] += d.start[i-1]
	}
}

// has reports whether the set holds the name of hash h, as a name that
// covers subdomains if sub.
func (d *domains) has(h uint64, sub bool) bool {
	b := h >> d.shift
	for _, k := range d.keys[d.start[b]:d.start[b+1]] {
		if k|1 == h|1 && (!sub || k&1 == 1) {
			return true
		}
	}
	return false
}

// u128 is an address as an integer, IPv4 in the low 32 bits.
type u128 struct{ hi, lo uint64 }

func (a u128) cmp(b u128) int {
	switch {
	case a == b:
		return 0
	case a.hi < b.hi || a.hi == b.hi && a.lo < b.lo:
		return -1
	}
	return 1
}

func u128Of(ip netip.Addr) u128 {
	if ip.Is4() {
		a := ip.As4()
		return u128{0, uint64(binary.BigEndian.Uint32(a[:]))}
	}
	a := ip.As16()
	return u128{binary.BigEndian.Uint64(a[:8]), binary.BigEndian.Uint64(a[8:])}
}

// span is the addresses from lo to hi.
type span struct{ lo, hi u128 }

func spanOf(p netip.Prefix) span {
	lo := u128Of(p.Masked().Addr())
	n := p.Addr().BitLen() - p.Bits() // host bits
	hi := lo
	if n > 64 {
		hi.hi |= ^uint64(0) >> (128 - n)
		hi.lo = ^uint64(0)
	} else {
		hi.lo |= ^uint64(0) >> (64 - n)
	}
	return span{lo, hi}
}

// merge sorts spans and joins those that overlap or touch.
func merge(spans []span) []span {
	slices.SortFunc(spans, func(a, b span) int { return a.lo.cmp(b.lo) })
	out := spans[:0]
	for _, s := range spans {
		if n := len(out); n > 0 {
			last := &out[n-1]
			next := last.hi
			if next.lo++; next.lo == 0 {
				next.hi++
			}
			if s.lo.cmp(last.hi) <= 0 || s.lo == next {
				if s.hi.cmp(last.hi) > 0 {
					last.hi = s.hi
				}
				continue
			}
		}
		out = append(out, s)
	}
	return slices.Clone(out)
}
