// Package route decides whether a target is reached through the server,
// directly, or not at all, by a mode and rule lists, which it keeps in a
// disk cache and fresh from the network.
package route

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/SUDOKU-ASCII/tsudoku/internal/logs"
	"github.com/SUDOKU-ASCII/tsudoku/internal/race"
)

// Action is where a target goes; rules of a lower action win.
type Action uint8

const (
	Reject Action = iota
	Proxy
	Direct
)

func (a Action) String() string { return [...]string{"reject", "proxy", "direct"}[a] }

const cdn = "https://cdn.jsdelivr.net/gh/"

// Ads is always rejected: AWAvenue's ad and tracker list.
const Ads = cdn + "TG-Twilight/AWAvenue-Ads-Rule@main/Filters/AWAvenue-Ads-Rule-Clash-Classical.yaml"

// Default is what pac mode sends direct when given no rules: the sites and
// networks of mainland China, by Loyalsoldier's lists. The sites are v2fly's
// and the domains served by name servers in China (felixonmars'
// dnsmasq-china-list); the networks are Loyalsoldier/geoip's.
var Default = []string{
	cdn + "Loyalsoldier/clash-rules@release/direct.txt",
	cdn + "Loyalsoldier/clash-rules@release/cncidr.txt",
}

// mirrors serve what cdn.jsdelivr.net does, raced in this order, then
// raw.githubusercontent.com; the first ones also answer well from mainland
// China.
var mirrors = []string{"testingcf.jsdelivr.net", "gcore.jsdelivr.net", "cdn.jsdmirror.cn",
	"jsd.onmicrosoft.cn", "cdn.jsdelivr.net"}

const (
	mirrorStagger = 2 * time.Second
	fetchTimeout  = 2 * time.Minute
	refresh       = 24 * time.Hour
	retry         = 5 * time.Minute
	maxList       = 32 << 20
	maxCache      = 32 << 20 // on disk, least recently used first out
)

// Router routes by mode and rules. A nil *Router sends everything through
// the server.
type Router struct {
	other Action  // where targets no rule matches go
	rules []*rule // by action
}

type rule struct {
	act  Action
	url  string // "" for rules given inline
	list atomic.Pointer[list]
}

// New returns a router for mode pac (the default), global or direct.
// Rules are list URLs and single rules (see list), sending what they match
// direct, or with a prefix ! nowhere and _ through the server. In pac mode
// nil rules mean Default, and what no rule matches goes through the server;
// global and direct modes send everything one way and keep only ! rules.
// Ads go nowhere in every mode, and private addresses and localhost direct.
func New(mode string, rules []string) (*Router, error) {
	rt := &Router{other: Proxy}
	pac := mode == "" || mode == "pac"
	switch {
	case pac:
		if rules == nil {
			rules = Default
		}
	case mode == "direct":
		rt.other = Direct
	case mode != "global":
		return nil, fmt.Errorf("route: unknown mode %q", mode)
	}
	rt.rules = append(rt.rules, &rule{act: Reject, url: Ads})
	var inline [Direct + 1][]string
	for _, s := range rules {
		s = strings.TrimSpace(s)
		act := Direct
		switch {
		case strings.HasPrefix(s, "!"):
			act, s = Reject, s[1:]
		case strings.HasPrefix(s, "_"):
			act, s = Proxy, s[1:]
		}
		s = strings.TrimSpace(s)
		switch {
		case s == "" || !pac && act != Reject:
		case strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://"):
			rt.rules = append(rt.rules, &rule{act: act, url: s})
		default:
			inline[act] = append(inline[act], s)
		}
	}
	for act, lines := range inline {
		if len(lines) > 0 {
			r := &rule{act: Action(act)}
			r.list.Store(parse(strings.Join(lines, "\n")))
			rt.rules = append(rt.rules, r)
		}
	}
	slices.SortStableFunc(rt.rules, func(a, b *rule) int { return int(a.act) - int(b.act) })
	return rt, nil
}

// Match routes a target given by name or, if ip is valid, by address.
// Local targets are reached directly: loopback, private, link-local and
// shared (CGNAT, as Tailscale uses) addresses, and names of no dot or
// under a local suffix.
func (rt *Router) Match(host string, ip netip.Addr) Action {
	if rt == nil {
		return Proxy
	}
	var buf [8]uint64
	var hs []uint64
	if ip.IsValid() {
		ip = ip.Unmap()
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() || shared.Contains(ip) {
			return Direct
		}
	} else {
		host = strings.ToLower(strings.TrimSuffix(host, "."))
		if local(host) {
			return Direct
		}
		hs = names(host, buf[:0])
	}
	for _, r := range rt.rules {
		if l := r.list.Load(); l != nil && l.match(host, hs, ip) {
			return r.act
		}
	}
	return rt.other
}

var shared = netip.MustParsePrefix("100.64.0.0/10")

// local reports whether host is a name of no dot, or under a local
// suffix: mDNS's, RFC 6761's and 8375's, ICANN's for private use, or the
// one home routers commonly use.
func local(host string) bool {
	i := strings.LastIndexByte(host, '.')
	switch host[i+1:] {
	case "local", "localhost", "internal", "lan":
		return true
	case "arpa":
		return strings.HasSuffix(host, ".home.arpa")
	}
	return i < 0
}

// Start loads the lists from the cache, then downloads them in the
// background, over each of clients in turn until one succeeds, every day
// from then on. Until a list is loaded it matches nothing.
func (rt *Router) Start(clients ...*http.Client) {
	c := openCache()
	for _, r := range rt.rules {
		if r.url == "" {
			continue
		}
		if b, ok := c.get(r.url); ok {
			l := parse(string(b))
			r.list.Store(l)
			logs.Debug.Printf("route › %s · %d rules, cached", r.url, l.size())
		}
		go func() {
			for {
				wait := retry
				if b, err := fetch(r.url, clients); err != nil {
					logs.Warn.Printf("route › %s: %v", r.url, err)
				} else {
					l := parse(string(b))
					r.list.Store(l)
					logs.Info.Printf("route › %s · %d rules", r.url, l.size())
					c.put(r.url, b)
					wait = refresh
				}
				time.Sleep(wait + rand.N(wait/10))
			}
		}()
	}
}

// fetch downloads url, from the mirrors if it is on cdn.jsdelivr.net.
func fetch(url string, clients []*http.Client) ([]byte, error) {
	urls := []string{url}
	if path, ok := strings.CutPrefix(url, cdn); ok {
		urls = urls[:0]
		for _, m := range mirrors {
			urls = append(urls, "https://"+m+"/gh/"+path)
		}
		urls = append(urls, "https://raw.githubusercontent.com/"+strings.Replace(path, "@", "/", 1))
	}
	err := errors.New("route: no client")
	for _, hc := range clients {
		var b []byte
		if b, err = download(hc, urls); err == nil {
			return b, nil
		}
	}
	return nil, err
}

func download(hc *http.Client, urls []string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), fetchTimeout)
	defer cancel()
	resp, err := race.First(ctx, len(urls), mirrorStagger, func(ctx context.Context, i int) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, urls[i], nil)
		if err != nil {
			return nil, err
		}
		resp, err := hc.Do(req)
		if err == nil && (resp.StatusCode != http.StatusOK ||
			strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html")) { // a captive portal, say
			resp.Body.Close()
			err = errors.New(urls[i] + ": " + resp.Status)
		}
		return resp, err
	}, func(resp *http.Response) { resp.Body.Close() })
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(io.LimitReader(resp.Body, maxList))
}

// cache is a directory of lists by URL hash; "" when there is none. A list
// read is touched, and the least recently used go once the files exceed
// maxCache.
type cache string

func openCache() cache {
	d, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	d = filepath.Join(d, "tsudoku", "rules")
	if os.MkdirAll(d, 0o700) != nil {
		return ""
	}
	return cache(d)
}

func (c cache) path(url string) string {
	h := sha256.Sum256([]byte(url))
	return filepath.Join(string(c), hex.EncodeToString(h[:8]))
}

func (c cache) get(url string) ([]byte, bool) {
	if c == "" {
		return nil, false
	}
	p := c.path(url)
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, false
	}
	now := time.Now()
	os.Chtimes(p, now, now)
	return b, true
}

func (c cache) put(url string, b []byte) {
	if c == "" {
		return
	}
	f, err := os.CreateTemp(string(c), "tmp")
	if err != nil {
		return
	}
	_, err = f.Write(b)
	if err = errors.Join(err, f.Close()); err == nil {
		err = os.Rename(f.Name(), c.path(url))
	}
	if err != nil {
		os.Remove(f.Name())
		return
	}
	c.evict()
}

func (c cache) evict() {
	es, _ := os.ReadDir(string(c))
	var files []os.FileInfo
	var total int64
	for _, e := range es {
		if fi, err := e.Info(); err == nil && fi.Mode().IsRegular() {
			files = append(files, fi)
			total += fi.Size()
		}
	}
	slices.SortFunc(files, func(a, b os.FileInfo) int { return a.ModTime().Compare(b.ModTime()) })
	for _, fi := range files {
		if total <= maxCache {
			break
		}
		os.Remove(filepath.Join(string(c), fi.Name()))
		total -= fi.Size()
	}
}
