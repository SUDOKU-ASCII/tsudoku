package api

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SUDOKU-ASCII/tsudoku/doh"
	"github.com/SUDOKU-ASCII/tsudoku/internal/logs"
	"github.com/SUDOKU-ASCII/tsudoku/proxy"
	"github.com/SUDOKU-ASCII/tsudoku/route"
)

// The client's API follows mihomo's: the server is a proxy named after
// it, of type Tsudoku; DIRECT and REJECT are as in mihomo, and GLOBAL is
// the selector of global mode. Modes are mihomo's: rule is pac.

const (
	global = "GLOBAL"
	direct = "DIRECT"
	reject = "REJECT"
)

// Client is what the client's API reports on and controls.
type Client struct {
	Proxy  *proxy.Client // with a Router and a Tracker
	DNS    *doh.Resolver
	Name   string // of the server, as a proxy
	Listen string // the proxy's listen; "" for none

	mu      sync.Mutex
	history map[string][]delay
}

type delay struct {
	Time  time.Time `json:"time"`
	Delay uint16    `json:"delay"` // ms; 0 for a failed test
}

// Handler returns the API, and the dashboard in directory ui at /ui/
// unless ui is "".
func (c *Client) Handler(ui string) http.Handler {
	c.history = make(map[string][]delay)
	m := http.NewServeMux()
	m.HandleFunc("GET /{$}", hello)
	m.HandleFunc("GET /version", func(w http.ResponseWriter, _ *http.Request) {
		send(w, map[string]any{"version": "tsudoku " + Version(), "meta": true})
	})
	m.HandleFunc("GET /configs", c.configs)
	m.HandleFunc("PATCH /configs", c.patchConfigs)
	m.HandleFunc("GET /proxies", c.proxies)
	m.HandleFunc("GET /proxies/{name}", c.proxy)
	m.HandleFunc("PUT /proxies/{name}", c.selectProxy)
	m.HandleFunc("GET /proxies/{name}/delay", c.delay)
	m.HandleFunc("GET /group", func(w http.ResponseWriter, _ *http.Request) {
		send(w, map[string]any{"proxies": []any{c.proxyJSON(global)}})
	})
	m.HandleFunc("GET /group/{name}", c.proxy)
	m.HandleFunc("GET /group/{name}/delay", c.groupDelay)
	m.HandleFunc("GET /providers/proxies", func(w http.ResponseWriter, _ *http.Request) {
		send(w, map[string]any{"providers": map[string]any{}})
	})
	m.HandleFunc("GET /rules", c.rules)
	m.HandleFunc("GET /providers/rules", c.ruleProviders)
	m.HandleFunc("PUT /providers/rules/{name}", c.updateRules)
	m.HandleFunc("GET /connections", c.connections)
	m.HandleFunc("DELETE /connections", func(w http.ResponseWriter, _ *http.Request) {
		c.Proxy.Track.Close("")
		w.WriteHeader(http.StatusNoContent)
	})
	m.HandleFunc("DELETE /connections/{id}", func(w http.ResponseWriter, r *http.Request) {
		c.Proxy.Track.Close(r.PathValue("id"))
		w.WriteHeader(http.StatusNoContent)
	})
	m.HandleFunc("GET /traffic", func(w http.ResponseWriter, r *http.Request) {
		traffic(w, r, c.Proxy.Track.Totals)
	})
	m.HandleFunc("GET /memory", func(w http.ResponseWriter, r *http.Request) {
		stream(w, r, func(ctx context.Context, send func(any) error) {
			every(ctx, time.Second, send, func() any { return map[string]uint64{"inuse": memory(), "oslimit": 0} })
		})
	})
	m.HandleFunc("GET /logs", logStream)
	m.HandleFunc("POST /cache/dns/flush", func(w http.ResponseWriter, _ *http.Request) {
		c.DNS.Flush()
		w.WriteHeader(http.StatusNoContent)
	})
	if ui != "" {
		m.Handle("GET /ui/", http.StripPrefix("/ui/", http.FileServer(http.Dir(ui))))
		m.Handle("GET /ui", http.RedirectHandler("/ui/", http.StatusMovedPermanently))
	}
	return m
}

// Modes: mihomo's name of each of route.Modes.
var modes = [...]string{"rule", "global", "direct"}

// levels: mihomo's name of each logs.Level.
var levels = [...]string{"error", "warning", "info", "debug"}

func (c *Client) configs(w http.ResponseWriter, _ *http.Request) {
	host, port := "", 0
	if h, p, err := net.SplitHostPort(c.Listen); err == nil {
		host = h
		port, _ = strconv.Atoi(p)
	}
	ip, _ := netip.ParseAddr(host)
	if host == "" {
		host = "*"
	}
	send(w, map[string]any{
		"port": 0, "socks-port": 0, "redir-port": 0, "tproxy-port": 0, "mixed-port": port,
		"allow-lan": !ip.IsLoopback() && host != "localhost", "bind-address": host,
		"mode": mihomoMode(c.Proxy.Router.Mode()), "mode-list": modes,
		"log-level": levels[logs.Get()], "ipv6": false,
		"tun": map[string]any{"enable": false},
	})
}

func mihomoMode(mode string) string {
	for i, m := range route.Modes {
		if m == mode {
			return modes[i]
		}
	}
	return mode
}

// patchConfigs changes the mode and the log level. Other settings are
// fixed by the configuration file.
func (c *Client) patchConfigs(w http.ResponseWriter, r *http.Request) {
	var p map[string]any
	if !decode(w, r, &p) {
		return
	}
	mode, _ := p["mode"].(string)
	level, _ := p["log-level"].(string)
	delete(p, "mode")
	delete(p, "log-level")
	for k := range p {
		fail(w, http.StatusBadRequest, "tsudoku: "+k+" is set in the configuration file; only mode and log-level change here")
		return
	}
	if level != "" {
		switch level = strings.ToLower(level); level {
		case "warning":
			level = "warn"
		case "silent":
			level = "error"
		}
		if err := logs.Set(level); err != nil {
			fail(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if mode != "" {
		mode = strings.ToLower(mode)
		if mode == "rule" {
			mode = "pac"
		}
		if err := c.Proxy.Router.SetMode(mode); err != nil {
			fail(w, http.StatusBadRequest, err.Error())
			return
		}
		logs.Info.Printf("api › %s mode", mode)
	}
	w.WriteHeader(http.StatusNoContent)
}

// members are the proxies GLOBAL selects among.
func (c *Client) members() []string { return []string{c.Name, direct, reject} }

// action is where the proxy of that name sends targets.
func (c *Client) action(name string) (route.Action, bool) {
	switch name {
	case c.Name:
		return route.Proxy, true
	case direct:
		return route.Direct, true
	case reject:
		return route.Reject, true
	}
	return 0, false
}

func (c *Client) named(a route.Action) string { return c.members()[[...]int{2, 0, 1}[a]] }

func (c *Client) proxyJSON(name string) map[string]any {
	p := map[string]any{"name": name, "udp": true, "xudp": false, "tfo": false, "alive": true,
		"hidden": false, "icon": "", "extra": map[string]any{}}
	c.mu.Lock()
	h := append([]delay{}, c.history[name]...)
	c.mu.Unlock()
	p["history"] = h
	if len(h) > 0 {
		p["alive"] = h[len(h)-1].Delay > 0
	}
	switch name {
	case global:
		p["type"], p["all"], p["now"] = "Selector", c.members(), c.named(c.Proxy.Router.Global())
	case direct:
		p["type"] = "Direct"
	case reject:
		p["type"], p["udp"] = "Reject", false
	default:
		p["type"] = "Tsudoku"
	}
	return p
}

func (c *Client) proxies(w http.ResponseWriter, _ *http.Request) {
	m := map[string]any{}
	for _, n := range append(c.members(), global) {
		m[n] = c.proxyJSON(n)
	}
	send(w, map[string]any{"proxies": m})
}

func (c *Client) proxy(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if _, ok := c.action(name); !ok && name != global {
		fail(w, http.StatusNotFound, "Resource not found")
		return
	}
	if strings.HasPrefix(r.URL.Path, "/group/") && name != global {
		fail(w, http.StatusNotFound, "Resource not found")
		return
	}
	send(w, c.proxyJSON(name))
}

// selectProxy sets what GLOBAL selects, where global mode sends targets.
func (c *Client) selectProxy(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("name") != global {
		fail(w, http.StatusBadRequest, "Must be a Selector")
		return
	}
	var p struct {
		Name string `json:"name"`
	}
	if !decode(w, r, &p) {
		return
	}
	a, ok := c.action(p.Name)
	if !ok {
		fail(w, http.StatusBadRequest, "Proxy does not exist")
		return
	}
	c.Proxy.Router.SetGlobal(a)
	w.WriteHeader(http.StatusNoContent)
}

// test measures, in ms, a HEAD request for url by the proxy of that name,
// connection included, and keeps the result in its history.
func (c *Client) test(ctx context.Context, name, url string, expected string) (uint16, error) {
	if name == global {
		name = c.named(c.Proxy.Router.Global())
	}
	var dial func(context.Context, string, string) (net.Conn, error)
	switch name {
	case c.Name:
		dial = c.Proxy.DialProxy
	case direct:
		dial = c.DNS.Dial
	default:
		return 0, errors.New("reject")
	}
	start := time.Now()
	hc := &http.Client{Transport: &http.Transport{DialContext: dial, DisableKeepAlives: true, ForceAttemptHTTP2: true}}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, url, nil)
	var resp *http.Response
	if err == nil {
		if resp, err = hc.Do(req); err == nil {
			resp.Body.Close()
			if !expect(expected, resp.StatusCode) {
				err = errors.New(resp.Status)
			}
		}
	}
	var d uint16
	if err == nil {
		d = uint16(min(max(time.Since(start).Milliseconds(), 1), 65535))
	}
	c.mu.Lock()
	h := append(c.history[name], delay{time.Now(), d})
	c.history[name] = h[max(len(h)-10, 0):]
	c.mu.Unlock()
	return d, err
}

// expect reports whether status is among expected, as mihomo writes it:
// 204, 200/204, 200-299/302; "" takes any.
func expect(expected string, status int) bool {
	if expected == "" || expected == "*" {
		return true
	}
	for _, e := range strings.Split(expected, "/") {
		lo, hi, ok := strings.Cut(strings.TrimSpace(e), "-")
		if !ok {
			hi = lo
		}
		l, err1 := strconv.Atoi(lo)
		h, err2 := strconv.Atoi(hi)
		if err1 == nil && err2 == nil && l <= status && status <= h {
			return true
		}
	}
	return false
}

// testParams returns the url, timeout and expected status of a delay
// request, answering 400 if they are not right.
func testParams(w http.ResponseWriter, r *http.Request) (url string, timeout time.Duration, expected string, ok bool) {
	q := r.URL.Query()
	url = q.Get("url")
	ms, err := strconv.Atoi(q.Get("timeout"))
	if url == "" || err != nil || ms <= 0 {
		fail(w, http.StatusBadRequest, "Body invalid")
		return
	}
	return url, time.Duration(ms) * time.Millisecond, q.Get("expected"), true
}

func (c *Client) delay(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if _, ok := c.action(name); !ok && name != global {
		fail(w, http.StatusNotFound, "Resource not found")
		return
	}
	url, timeout, expected, ok := testParams(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	d, err := c.test(ctx, name, url, expected)
	switch {
	case ctx.Err() != nil:
		fail(w, http.StatusGatewayTimeout, "Timeout")
	case err != nil:
		fail(w, http.StatusServiceUnavailable, "An error occurred in the delay test")
	default:
		send(w, map[string]uint16{"delay": d})
	}
}

// groupDelay tests GLOBAL's members at once, and returns the delays of
// those that passed.
func (c *Client) groupDelay(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("name") != global {
		fail(w, http.StatusNotFound, "Resource not found")
		return
	}
	url, timeout, expected, ok := testParams(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	res := map[string]uint16{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, n := range c.members() {
		wg.Go(func() {
			if d, err := c.test(ctx, n, url, expected); err == nil {
				mu.Lock()
				res[n] = d
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	send(w, res)
}

// rules lists the rules in the order they are tried, as mihomo's rule
// sets, between the local targets first and the mode last. Rules the mode
// does not heed are disabled.
func (c *Client) rules(w http.ResponseWriter, _ *http.Request) {
	rt := c.Proxy.Router
	type ruleJSON struct {
		Index   int            `json:"index"`
		Type    string         `json:"type"`
		Payload string         `json:"payload"`
		Proxy   string         `json:"proxy"`
		Size    int            `json:"size"`
		Extra   map[string]any `json:"extra"`
	}
	rs := []ruleJSON{{Type: "Local", Payload: "local networks and names", Proxy: direct, Size: -1}}
	for _, l := range rt.Lists() {
		rs = append(rs, ruleJSON{Type: "RuleSet", Payload: l.Name, Proxy: c.named(l.Action), Size: l.Size,
			Extra: map[string]any{"disabled": !l.Heeded}})
	}
	final := map[string]string{"pac": c.Name, "global": global, "direct": direct}[rt.Mode()]
	rs = append(rs, ruleJSON{Type: "Match", Proxy: final, Size: -1})
	for i := range rs {
		rs[i].Index = i
		if rs[i].Extra == nil {
			rs[i].Extra = map[string]any{"disabled": false}
		}
	}
	send(w, map[string]any{"rules": rs})
}

func (c *Client) ruleProviders(w http.ResponseWriter, _ *http.Request) {
	m := map[string]any{}
	for _, l := range c.Proxy.Router.Lists() {
		if l.URL == "" {
			continue
		}
		m[l.Name] = map[string]any{"name": l.Name, "type": "Rule", "vehicleType": "HTTP", "behavior": "classical",
			"format": "text", "ruleCount": l.Size, "updatedAt": l.Updated, "url": l.URL}
	}
	send(w, map[string]any{"providers": m})
}

func (c *Client) updateRules(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	if err := c.Proxy.Router.Refresh(ctx, r.PathValue("name")); err != nil {
		fail(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type metadata struct {
	Network     string `json:"network"`
	Type        string `json:"type"`
	SourceIP    string `json:"sourceIP"`
	SourcePort  string `json:"sourcePort"`
	DestIP      string `json:"destinationIP"`
	DestPort    string `json:"destinationPort"`
	InboundIP   string `json:"inboundIP"`
	InboundPort string `json:"inboundPort"`
	InboundName string `json:"inboundName"`
	Host        string `json:"host"`
	DNSMode     string `json:"dnsMode"`
	Process     string `json:"process"`
	ProcessPath string `json:"processPath"`
	SpecialRule string `json:"specialRules"`
	SniffHost   string `json:"sniffHost"`
}

type connJSON struct {
	ID          string    `json:"id"`
	Metadata    metadata  `json:"metadata"`
	Upload      uint64    `json:"upload"`
	Download    uint64    `json:"download"`
	Start       time.Time `json:"start"`
	Chains      []string  `json:"chains"`
	Rule        string    `json:"rule"`
	RulePayload string    `json:"rulePayload"`
}

func port(ap netip.AddrPort) (string, string) {
	if !ap.IsValid() {
		return "", ""
	}
	return ap.Addr().String(), strconv.Itoa(int(ap.Port()))
}

func (c *Client) snapshot() any {
	t := c.Proxy.Track
	up, down := t.Totals()
	conns := t.Conns()
	cs := make([]connJSON, len(conns))
	for i, k := range conns {
		md := metadata{Network: k.Network, Type: k.Type, Host: k.Host, DestPort: strconv.Itoa(int(k.Port)),
			InboundName: "tsudoku", DNSMode: "normal"}
		md.SourceIP, md.SourcePort = port(k.Source)
		md.InboundIP, md.InboundPort = port(k.Inbound)
		if k.IP.IsValid() {
			md.DestIP = k.IP.String()
		} else if ip, err := netip.ParseAddr(k.Host); err == nil { // an address given as a name
			md.DestIP, md.Host = ip.String(), ""
		}
		rule, payload := "RuleSet", k.Rule
		switch k.Rule {
		case "":
			rule = "Match"
		case "local":
			rule, payload = "Local", ""
		}
		chains := []string{c.named(k.Action)}
		if k.Rule == "" && c.Proxy.Router.Mode() == "global" {
			chains = append(chains, global)
		}
		cs[i] = connJSON{ID: k.ID, Metadata: md, Upload: k.Up(), Download: k.Down(), Start: k.Start,
			Chains: chains, Rule: rule, RulePayload: payload}
	}
	return map[string]any{"uploadTotal": up, "downloadTotal": down, "connections": cs, "memory": memory()}
}

func (c *Client) connections(w http.ResponseWriter, r *http.Request) {
	if !isWebSocket(r) {
		send(w, c.snapshot())
		return
	}
	stream(w, r, func(ctx context.Context, send func(any) error) {
		every(ctx, interval(r), send, c.snapshot)
	})
}

// logStream streams the log from the ?level= on, by default info, as
// {"type", "payload"}, or with ?format=structured as {"time", "level",
// "message", "fields"}.
func logStream(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	name := q.Get("level")
	if name == "" {
		name = "info"
	}
	l := -1
	for i, n := range levels {
		if n == name || name == "warn" && i == int(logs.Warn) {
			l = i
		}
	}
	if l < 0 && name != "silent" {
		fail(w, http.StatusBadRequest, "Level error")
		return
	}
	structured := q.Get("format") == "structured"
	stream(w, r, func(ctx context.Context, send func(any) error) {
		if l < 0 { // silent
			<-ctx.Done()
			return
		}
		lines, cancel := logs.Subscribe(logs.Level(l))
		defer cancel()
		for {
			select {
			case e := <-lines:
				var v any = map[string]string{"type": levels[e.Level], "payload": e.Message}
				if structured {
					v = map[string]any{"time": e.Time.Format("15:04:05"), "level": levels[e.Level],
						"message": e.Message, "fields": []any{}}
				}
				if send(v) != nil {
					return
				}
			case <-ctx.Done():
				return
			}
		}
	})
}
