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
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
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
	mode   atomic.Int32 // index in Modes
	global atomic.Int32 // the Action of global mode
	rules  []*rule      // by action

	mu      sync.Mutex // over Start and load
	clients []*http.Client
	cache   cache
}

// Modes are the modes, by index.
var Modes = [...]string{"pac", "global", "direct"}

type rule struct {
	act     Action
	name    string
	url     string // "" for rules given inline
	list    atomic.Pointer[list]
	updated atomic.Int64 // Unix nanoseconds of the list's download
	started atomic.Bool
	refresh chan chan error // a download asked for, and where its error goes
}

// New returns a router for mode pac (the default), global or direct.
// Rules are list URLs and single rules (see list), sending what they match
// direct, or with a prefix ! nowhere and _ through the server; nil rules
// mean Default. In pac mode, what no rule matches goes through the server;
// global mode sends everything through the server, direct mode everything
// direct, and both only heed ! rules. Ads go nowhere in every mode, and
// private addresses and localhost direct.
func New(mode string, rules []string) (*Router, error) {
	rt := &Router{}
	rt.global.Store(int32(Proxy))
	if err := rt.SetMode(mode); err != nil {
		return nil, err
	}
	if rules == nil {
		rules = Default
	}
	rt.rules = append(rt.rules, &rule{act: Reject, name: "ads", url: Ads})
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
		case s == "":
		case strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://"):
			rt.rules = append(rt.rules, &rule{act: act, name: rt.unique(path.Base(s)), url: s})
		default:
			inline[act] = append(inline[act], s)
		}
	}
	for act, lines := range inline {
		if len(lines) > 0 {
			r := &rule{act: Action(act), name: "inline-" + Action(act).String()}
			r.list.Store(parse(strings.Join(lines, "\n")))
			rt.rules = append(rt.rules, r)
		}
	}
	for _, r := range rt.rules {
		r.refresh = make(chan chan error, 1)
	}
	slices.SortStableFunc(rt.rules, func(a, b *rule) int { return int(a.act) - int(b.act) })
	return rt, nil
}

// unique returns name, or if a list has it, name-2, name-3, …
func (rt *Router) unique(name string) string {
	n := name
	for i := 2; slices.ContainsFunc(rt.rules, func(r *rule) bool { return r.name == n }); i++ {
		n = fmt.Sprintf("%s-%d", name, i)
	}
	return n
}

// Mode returns the mode: pac, global or direct.
func (rt *Router) Mode() string { return Modes[rt.mode.Load()] }

// SetMode sets the mode, "" being pac, and loads the lists it heeds.
func (rt *Router) SetMode(mode string) error {
	if mode == "" {
		mode = "pac"
	}
	i := slices.Index(Modes[:], mode)
	if i < 0 {
		return fmt.Errorf("route: unknown mode %q", mode)
	}
	rt.mode.Store(int32(i))
	rt.load()
	return nil
}

// Global returns where global mode sends targets: by default Proxy.
func (rt *Router) Global() Action { return Action(rt.global.Load()) }

// SetGlobal sets where global mode sends targets.
func (rt *Router) SetGlobal(a Action) { rt.global.Store(int32(a)) }

// Match routes a target given by name or, if ip is valid, by address.
func (rt *Router) Match(host string, ip netip.Addr) Action {
	a, _ := rt.Route(host, ip)
	return a
}

// Route is Match, and also returns the name of the rule that decided:
// that of a list, "local", or "" when the mode did. Local targets are
// reached directly: loopback, private, link-local and shared (CGNAT, as
// Tailscale uses) addresses, and names of no dot or under a local suffix.
func (rt *Router) Route(host string, ip netip.Addr) (Action, string) {
	if rt == nil {
		return Proxy, ""
	}
	var buf [8]uint64
	var hs []uint64
	if ip.IsValid() {
		ip = ip.Unmap()
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() || shared.Contains(ip) {
			return Direct, "local"
		}
	} else {
		host = strings.ToLower(strings.TrimSuffix(host, "."))
		if local(host) {
			return Direct, "local"
		}
		hs = names(host, buf[:0])
	}
	mode := rt.mode.Load()
	for _, r := range rt.rules {
		if mode != 0 && r.act != Reject {
			break
		}
		if l := r.list.Load(); l != nil && l.match(host, hs, ip) {
			return r.act, r.name
		}
	}
	switch mode {
	case 1:
		return rt.Global(), ""
	case 2:
		return Direct, ""
	}
	return Proxy, ""
}

// heeds reports whether the mode heeds r.
func (rt *Router) heeds(r *rule) bool { return rt.mode.Load() == 0 || r.act == Reject }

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

// A List describes a rule list, or the rules given inline for an action.
type List struct {
	Name    string
	URL     string // "" for rules given inline
	Action  Action
	Size    int       // rules, 0 until loaded
	Updated time.Time // of the download; zero until loaded, or inline
	Heeded  bool      // by the mode
}

// Lists describes the rules, in the order they are tried.
func (rt *Router) Lists() []List {
	if rt == nil {
		return nil
	}
	ls := make([]List, len(rt.rules))
	for i, r := range rt.rules {
		ls[i] = List{Name: r.name, URL: r.url, Action: r.act, Heeded: rt.heeds(r)}
		if l := r.list.Load(); l != nil {
			ls[i].Size = l.size()
		}
		if t := r.updated.Load(); t != 0 {
			ls[i].Updated = time.Unix(0, t)
		}
	}
	return ls
}

// Start loads the lists from the cache, then downloads them in the
// background, over each of clients in turn until one succeeds, every day
// from then on. Until a list is loaded it matches nothing. Lists the mode
// does not heed are loaded once it does.
func (rt *Router) Start(clients ...*http.Client) {
	rt.mu.Lock()
	rt.clients, rt.cache = clients, openCache()
	rt.mu.Unlock()
	rt.load()
}

// load starts the lists the mode heeds that have not started, once
// Start has been called.
func (rt *Router) load() {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.clients == nil {
		return
	}
	for _, r := range rt.rules {
		if r.url != "" && rt.heeds(r) && !r.started.Swap(true) {
			rt.run(r)
		}
	}
}

// run loads r from the cache, then downloads it now, every day from then
// on, and when asked by Refresh.
func (rt *Router) run(r *rule) {
	if b, t, ok := rt.cache.get(r.url); ok {
		l := parse(string(b))
		r.list.Store(l)
		r.updated.Store(t.UnixNano())
		logs.Debug.Printf("route › %s · %d rules, cached", r.url, l.size())
	}
	go func() {
		var done chan error
		for {
			select {
			case done = <-r.refresh: // asked for before the first download
			default:
			}
			wait := retry
			b, err := fetch(r.url, rt.clients)
			if err != nil {
				logs.Warn.Printf("route › %s: %v", r.url, err)
			} else {
				l := parse(string(b))
				r.list.Store(l)
				r.updated.Store(time.Now().UnixNano())
				logs.Info.Printf("route › %s · %d rules", r.url, l.size())
				rt.cache.put(r.url, b)
				wait = refresh
			}
			if done != nil {
				done <- err
				done = nil
			}
			t := time.NewTimer(wait + rand.N(wait/10))
			select {
			case <-t.C:
			case done = <-r.refresh:
				t.Stop()
			}
		}
	}()
}

// Refresh downloads the list of that name now, and waits for it.
func (rt *Router) Refresh(ctx context.Context, name string) error {
	i := slices.IndexFunc(rt.rules, func(r *rule) bool { return r.name == name && r.url != "" })
	if i < 0 {
		return fmt.Errorf("route: no list %q", name)
	}
	r := rt.rules[i]
	rt.mu.Lock()
	if rt.clients == nil {
		rt.mu.Unlock()
		return errors.New("route: not started")
	}
	if !r.started.Swap(true) {
		rt.run(r)
	}
	rt.mu.Unlock()
	done := make(chan error, 1)
	select {
	case r.refresh <- done:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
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

// get returns the list of url and when it was last written or read.
func (c cache) get(url string) ([]byte, time.Time, bool) {
	if c == "" {
		return nil, time.Time{}, false
	}
	p := c.path(url)
	fi, err := os.Stat(p)
	if err != nil {
		return nil, time.Time{}, false
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, time.Time{}, false
	}
	now := time.Now()
	os.Chtimes(p, now, now)
	return b, fi.ModTime(), true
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
