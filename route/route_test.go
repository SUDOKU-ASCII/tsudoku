package route

import (
	"net/netip"
	"testing"
)

func TestRoute(t *testing.T) {
	rt, err := New("pac", []string{
		"DOMAIN-SUFFIX,cn.example",
		"!DOMAIN-KEYWORD,adserver",
		"_DOMAIN,proxy.cn.example",
		"IP-CIDR,198.51.100.0/24,no-resolve",
	})
	if err != nil {
		t.Fatal(err)
	}
	// A downloaded list, in the forms lists come in.
	r := &rule{act: Direct, url: "https://lists.example/cn.list"}
	r.list.Store(parse(`payload:
  - '+.suffix.example'
  - "exact.example"
  # comment
  - DOMAIN,Classical.Example.
  - GEOIP,CN
203.0.113.0/24
203.0.113.128/25
2001:db8::/32
192.0.2.7
`))
	rt.rules = append(rt.rules, r)
	for _, c := range []struct {
		target string
		want   Action
	}{
		{"cn.example", Direct},
		{"www.CN.example.", Direct},
		{"proxy.cn.example", Proxy},
		{"adserver.cn.example", Reject},
		{"notcn.example", Proxy},
		{"a.suffix.example", Direct},
		{"suffix.example", Direct},
		{"exact.example", Direct},
		{"a.exact.example", Proxy},
		{"classical.example", Direct},
		{"localhost", Direct},
		{"nas", Direct},
		{"printer.local", Direct},
		{"router.lan", Direct},
		{"a.home.arpa", Direct},
		{"x.localhost", Direct},
		{"100.100.1.1", Direct},
		{"192.168.1.1", Direct},
		{"fe80::1", Direct},
		{"lan.example", Proxy},
		{"198.51.100.9", Direct},
		{"203.0.113.200", Direct},
		{"203.0.114.1", Proxy},
		{"2001:db8::1", Direct},
		{"192.0.2.7", Direct},
		{"192.0.2.8", Proxy},
		{"10.1.2.3", Direct},
		{"::ffff:198.51.100.1", Direct},
	} {
		ip, _ := netip.ParseAddr(c.target)
		if got := rt.Match(c.target, ip); got != c.want {
			t.Errorf("%s: %d, want %d", c.target, got, c.want)
		}
	}

	// Other modes keep only ! rules.
	rt, _ = New("global", []string{"cn.example", "!DOMAIN,ad.example"})
	if rt.Match("cn.example", netip.Addr{}) != Proxy || rt.Match("ad.example", netip.Addr{}) != Reject {
		t.Error("global")
	}
	rt, _ = New("direct", []string{"_cn.example"})
	if rt.Match("cn.example", netip.Addr{}) != Direct {
		t.Error("direct")
	}

	// The mode changes at run time, and Route names the deciding rule.
	rt, _ = New("global", []string{"cn.example", "!DOMAIN,ad.example"})
	for _, c := range []struct {
		mode, target string
		act          Action
		rule         string
	}{
		{"global", "cn.example", Proxy, ""},
		{"global", "ad.example", Reject, "inline-reject"},
		{"pac", "cn.example", Direct, "inline-direct"},
		{"pac", "other.example", Proxy, ""},
		{"pac", "nas", Direct, "local"},
		{"direct", "other.example", Direct, ""},
	} {
		rt.SetMode(c.mode)
		if a, rule := rt.Route(c.target, netip.Addr{}); a != c.act || rule != c.rule {
			t.Errorf("%s %s: %v %q, want %v %q", c.mode, c.target, a, rule, c.act, c.rule)
		}
	}
	rt.SetMode("global")
	rt.SetGlobal(Direct)
	if rt.Match("other.example", netip.Addr{}) != Direct {
		t.Error("global, set to direct")
	}
}
