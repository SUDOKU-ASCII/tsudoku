// Command tsudoku runs a tsudoku client or server.
//
//	tsudoku keygen          print a new key pair and its credential
//	tsudoku -c FILE         run with the JSON configuration in FILE
//	tsudoku -link LINK      run the client of a sudoku:// or tsudoku:// link
//	tsudoku link -c FILE    print the link of a client configuration
//
// See docs/configuration.md for the configuration.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/SUDOKU-ASCII/tsudoku/api"
	"github.com/SUDOKU-ASCII/tsudoku/doh"
	"github.com/SUDOKU-ASCII/tsudoku/httpht"
	"github.com/SUDOKU-ASCII/tsudoku/internal/logs"
	"github.com/SUDOKU-ASCII/tsudoku/proxy"
	"github.com/SUDOKU-ASCII/tsudoku/route"
	"github.com/SUDOKU-ASCII/tsudoku/session"
	"github.com/SUDOKU-ASCII/tsudoku/sudoku"
	"github.com/SUDOKU-ASCII/tsudoku/users"
)

// config is the configuration of either end: a client has a server-key.
type config struct {
	Listen      string       `json:"listen,omitempty"`
	PrivateKey  string       `json:"private-key,omitempty"`
	PaddingRate float64      `json:"padding-rate,omitempty"`
	UDP         string       `json:"udp"`             // native UDP: off, on or force
	HTTPHT      httphtConfig `json:"httpht,omitzero"` // server: also accept httpht; client: connect over it
	Log         string       `json:"log,omitempty"`   // error, warn, info or debug; absent: info
	API         apiConfig    `json:"api,omitzero"`    // client: mihomo's API; server: the users, read only

	Users    []users.Config `json:"users,omitempty"`    // server
	Fallback string         `json:"fallback,omitempty"` // server: host:port or http(s) URL for probes
	Reverse  string         `json:"reverse,omitempty"`  // server: the reverse port, where exposed names are served
	Outbound string         `json:"outbound,omitempty"` // server: "direct", or socks5://[user:pass@]host:port that targets are reached through

	Server     string            `json:"server,omitempty"`      // client: server host:port, or where to reach httpht.host
	ServerKey  string            `json:"server-key,omitempty"`  // client: server public key
	LowEntropy bool              `json:"low-entropy,omitempty"` // client: the session's LowEntropy layout
	Conns      int               `json:"conns,omitempty"`       // client: sessions in the pool
	Mode       string            `json:"mode,omitempty"`        // client: pac, global or direct
	Rules      []string          `json:"rules,omitempty"`       // client: lists and rules; absent: route.Default
	DNS        []string          `json:"dns,omitempty"`         // client: DoH servers; absent: doh.Servers
	Expose     map[string]string `json:"expose,omitempty"`      // client: name: host:port, served on the server's reverse port
}

type httphtConfig struct {
	Enable bool   `json:"enable,omitempty"`
	Host   string `json:"host,omitempty"` // client: URL prefix; absent: http://server
}

type apiConfig struct {
	Listen string `json:"listen,omitempty"`
	Secret string `json:"secret,omitempty"`
	UI     string `json:"ui,omitempty"` // client: a dashboard's directory, served at /ui/
}

// serve serves the API h makes on a.Listen, if given, in the background.
func (a *apiConfig) serve(h func() http.Handler) error {
	if a.Listen == "" {
		return nil
	}
	ln, err := net.Listen("tcp", a.Listen)
	if err != nil {
		return err
	}
	logs.Info.Printf("api on %s", ln.Addr())
	if a.Secret == "" {
		logs.Warn.Printf("api › no secret: whatever reaches %s may use it, a web page in a browser too", ln.Addr())
	}
	go func() { fatal(api.Serve(ln, a.Secret, h())) }()
	return nil
}

func defaults() config { return config{UDP: "on", Conns: 2} }

const clientListen = "127.0.0.1:1080"

func main() {
	if len(os.Args) == 2 && os.Args[1] == "keygen" {
		priv, pub := session.GenerateKey()
		cred, _ := session.Credential(priv)
		fmt.Printf("private-key: %s\npublic-key:  %s\ncredential:  %s\n", priv, pub, cred)
		return
	}
	export := len(os.Args) > 1 && os.Args[1] == "link"
	if export {
		os.Args = os.Args[1:]
	}
	path := flag.String("c", "config.json", "configuration file")
	link := flag.String("link", "", "sudoku:// or tsudoku:// link of a client to run")
	flag.Parse()
	var cfg config
	var err error
	if *link != "" {
		cfg, err = parseLink(*link)
	} else {
		cfg, err = load(*path)
	}
	if err == nil && export {
		var s string
		if s, err = cfg.link(); err == nil {
			fmt.Println(s)
			return
		}
	}
	if err == nil {
		err = run(&cfg, *path)
	}
	fatal(err)
}

func fatal(err error) {
	logs.Error.Printf("%v", err)
	os.Exit(1)
}

func load(path string) (config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return config{}, err
	}
	return decode(b)
}

func decode(b []byte) (config, error) {
	cfg := defaults()
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	err := d.Decode(&cfg)
	if e, ok := err.(*json.UnmarshalTypeError); ok && e.Field == "udp" {
		err = fmt.Errorf(`udp: "off", "on" or "force", not a %s`, e.Value)
	}
	return cfg, err
}

// A link is a client configuration as a URL: the server key and private
// key as user and password, the server as host, every other field that
// differs from its default as a query parameter of the same name, a JSON
// value, or for strings also the bare string. The scheme is sudoku, or
// tsudoku, which reads the same:
//
//	sudoku://SERVER-KEY:PRIVATE-KEY@example.com:443?padding-rate=0.1&udp=off#name
func parseLink(s string) (config, error) {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "sudoku" && u.Scheme != "tsudoku" || u.User == nil {
		return config{}, errors.New("link: not sudoku://SERVER-KEY:PRIVATE-KEY@HOST:PORT")
	}
	priv, _ := u.User.Password()
	m := map[string]json.RawMessage{}
	for k, v := range u.Query() {
		raw := []byte(v[0])
		if !json.Valid(raw) {
			raw, _ = json.Marshal(v[0])
		}
		m[k] = raw
	}
	m["server"], _ = json.Marshal(u.Host)
	m["server-key"], _ = json.Marshal(u.User.Username())
	m["private-key"], _ = json.Marshal(priv)
	b, _ := json.Marshal(m)
	return decode(b)
}

func (cfg *config) link() (string, error) {
	if cfg.ServerKey == "" {
		return "", errors.New("link: not a client configuration")
	}
	var m, def map[string]json.RawMessage
	b, _ := json.Marshal(cfg)
	json.Unmarshal(b, &m)
	b, _ = json.Marshal(defaults())
	json.Unmarshal(b, &def)
	q := url.Values{}
	for k, v := range m {
		if k == "server" || k == "server-key" || k == "private-key" || k == "api" || bytes.Equal(v, def[k]) {
			continue
		}
		var s string
		if json.Unmarshal(v, &s) != nil || json.Valid([]byte(s)) {
			s = string(v)
		}
		q.Set(k, s)
	}
	u := url.URL{Scheme: "sudoku", User: url.UserPassword(cfg.ServerKey, cfg.PrivateKey), Host: cfg.Server, RawQuery: q.Encode()}
	return u.String(), nil
}

// run runs cfg, read from path for a server, which keeps its users' data
// usage next to it: server.json in server.usage.json.
func run(cfg *config, path string) error {
	if err := logs.Set(cfg.Log); err != nil {
		return err
	}
	if cfg.PaddingRate < 0 || cfg.PaddingRate > 1 {
		return fmt.Errorf("padding-rate %v is outside [0, 1]", cfg.PaddingRate)
	}
	if cfg.ServerKey != "" {
		return client(cfg)
	}
	if cfg.UDP != "off" && cfg.UDP != "on" && cfg.UDP != "force" {
		return fmt.Errorf(`udp: %q: "off", "on" or "force"`, cfg.UDP)
	}
	force := cfg.UDP == "force" // native UDP alone, no TCP
	switch {
	case force && cfg.HTTPHT.Enable:
		return errors.New(`httpht: it comes over tcp, which a server with udp "force" does not serve`)
	case force && cfg.Reverse != "":
		return errors.New(`reverse: exposes come over tcp, which a server with udp "force" does not serve`)
	case force && cfg.Fallback != "":
		logs.Warn.Printf(`fallback: unused: a server with udp "force" serves no tcp, and answers no invalid datagram`)
	case !force && cfg.Fallback == "":
		return errors.New("fallback: required: the service, host:port or http(s) URL, that probes are relayed to")
	}
	us, err := users.New(cfg.Users)
	if err != nil {
		return err
	}
	hs, err := session.NewServer(cfg.PrivateKey, us.Credentials(), cfg.PaddingRate)
	if err != nil {
		return err
	}
	var fb *proxy.Fallback
	if !force {
		if fb, err = proxy.ParseFallback(cfg.Fallback); err != nil {
			return err
		}
	}
	out, err := proxy.ParseOutbound(cfg.Outbound)
	if err != nil {
		return err
	}
	var ln net.Listener
	var pc *net.UDPConn
	if force {
		var a *net.UDPAddr
		if a, err = net.ResolveUDPAddr("udp", cfg.Listen); err == nil {
			pc, err = net.ListenUDP("udp", a)
		}
	} else {
		ln, err = (&net.ListenConfig{KeepAlive: doh.KeepAlive}).Listen(context.Background(), "tcp", cfg.Listen)
	}
	if err != nil {
		return err
	}
	var ht *httpht.Server
	var web http.Handler
	if cfg.HTTPHT.Enable { // on the same port
		pub, err := session.PublicKey(cfg.PrivateKey)
		if err != nil {
			return err
		}
		ht = httpht.NewServer(pub, fb.Handler())
		web = ht
	}
	save, err := us.Track(strings.TrimSuffix(path, filepath.Ext(path)) + ".usage.json")
	if err != nil {
		return err
	}
	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
		<-sig
		save()
		os.Exit(0)
	}()
	srv := proxy.NewServer(hs, fb, web)
	srv.Users = us
	srv.Outbound = out
	err = cfg.API.serve(func() http.Handler { return (&api.Server{Users: us, Exposed: srv.Exposed}).Handler() })
	if err != nil {
		return err
	}
	if cfg.Reverse != "" {
		rln, err := (&net.ListenConfig{KeepAlive: doh.KeepAlive}).Listen(context.Background(), "tcp", cfg.Reverse)
		if err != nil {
			return err
		}
		logs.Info.Printf("reverse port on %s", rln.Addr())
		go func() { fatal(srv.ServeReverse(rln)) }()
	}
	if ht != nil {
		go srv.Serve(ht)
	}
	if cfg.UDP == "on" { // on the same port
		pc, err := net.ListenUDP("udp", net.UDPAddrFromAddrPort(ln.Addr().(*net.TCPAddr).AddrPort()))
		if err != nil {
			return err
		}
		go func() { fatal(srv.ServeUDP(pc)) }()
	}
	over := map[string]string{"off": "tcp", "on": "tcp+udp", "force": "udp"}[cfg.UDP]
	if cfg.HTTPHT.Enable {
		over += "+httpht"
	}
	outbound := "direct"
	if out != nil {
		outbound = out.String()
	}
	if force {
		logs.Info.Printf("server listening on %s · %s · %d users · no fallback · outbound %s", pc.LocalAddr(), over, len(cfg.Users), outbound)
		return srv.ServeUDP(pc)
	}
	logs.Info.Printf("server listening on %s · %s · %d users · fallback %s · outbound %s", ln.Addr(), over, len(cfg.Users), cfg.Fallback, outbound)
	return srv.Serve(ln)
}

func client(cfg *config) error {
	ht := &cfg.HTTPHT
	if cfg.UDP != "off" && cfg.UDP != "on" && cfg.UDP != "force" {
		return fmt.Errorf(`udp: %q: "off", "on" or "force"`, cfg.UDP)
	}
	if ht.Enable && ht.Host == "" {
		ht.Host = "http://" + cfg.Server
	}
	h3 := ht.Enable && cfg.UDP == "force" // httpht over HTTP/3
	if h3 && !strings.HasPrefix(ht.Host, "https://") {
		return fmt.Errorf(`udp: "force" with httpht takes HTTP/3, which needs an https host, not %q`, ht.Host)
	}
	if ht.Enable && cfg.Server == "" {
		u, err := url.Parse(ht.Host)
		if err != nil {
			return err
		}
		port := u.Port()
		if port == "" {
			port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
		}
		cfg.Server = net.JoinHostPort(u.Hostname(), port)
	}
	// A client that exposes names serves no proxy unless it has a listen.
	serve := cfg.Listen != "" || len(cfg.Expose) == 0
	if cfg.Listen == "" {
		cfg.Listen = clientListen
	}
	hc, err := session.NewClient(cfg.ServerKey, cfg.PrivateKey, cfg.PaddingRate)
	if err != nil {
		return err
	}
	if cfg.LowEntropy {
		hc.Layout = sudoku.LowEntropy
	}
	rt, err := route.New(cfg.Mode, cfg.Rules)
	if err != nil {
		return err
	}
	var ln net.Listener
	if serve {
		if ln, err = net.Listen("tcp", cfg.Listen); err != nil {
			return err
		}
	}
	dns := doh.New(cfg.DNS)
	cl := proxy.NewClient(cfg.Server, hc, cfg.Conns)
	cl.Router, cl.DNS = rt, dns
	over := map[string]string{"off": "tcp", "on": "tcp+udp", "force": "udp"}[cfg.UDP]
	switch {
	case ht.Enable:
		// UDP goes over the session too, as UDP over TCP.
		dial := func(ctx context.Context, network, _ string) (net.Conn, error) {
			return dns.Dial(ctx, network, cfg.Server)
		}
		if h3 {
			cl.Dial, over = httpht.NewH3Dialer(ht.Host, cfg.ServerKey, dial).Dial, ht.Host+" (HTTP/3)"
		} else {
			cl.Dial, over = httpht.NewDialer(ht.Host, cfg.ServerKey, dial).Dial, ht.Host
		}
	case cfg.UDP == "on":
		cl.OpenUDP = cl.DialUDP
	case cfg.UDP == "force":
		cl.OpenTCP, cl.OpenUDP = cl.DialTCP, cl.DialUDP
	}
	if len(cfg.Expose) > 0 {
		if err := cl.Expose(cfg.Expose); err != nil {
			return err
		}
	}
	if cfg.API.Listen != "" {
		cl.Track = proxy.NewTracker()
		listen := ""
		if serve {
			listen = cfg.Listen
		}
		ac := &api.Client{Proxy: cl, DNS: dns, Name: cfg.Server, Listen: listen}
		if err := cfg.API.serve(func() http.Handler { return ac.Handler(cfg.API.UI) }); err != nil {
			return err
		}
	}
	if !serve {
		via := "tcp" // exposes take a session, whatever udp says
		if ht.Enable {
			via = ht.Host
		}
		logs.Info.Printf("client exposing to server %s over %s", cfg.Server, via)
		select {}
	}
	// Lists are fetched directly, and if that fails, through the server.
	transport := func(dial func(context.Context, string, string) (net.Conn, error)) *http.Client {
		return &http.Client{Transport: &http.Transport{DialContext: dial, ForceAttemptHTTP2: true,
			TLSHandshakeTimeout: 10 * time.Second, IdleConnTimeout: time.Minute}}
	}
	rt.Start(transport(dns.Dial), transport(cl.DialProxy))
	mode := cfg.Mode
	if mode == "" {
		mode = "pac"
	}
	logs.Info.Printf("client listening on %s · server %s over %s · %s mode", ln.Addr(), cfg.Server, over, mode)
	return cl.Serve(ln)
}
