// Package doh resolves names over DNS over HTTPS (RFC 8484), for the
// targets a client reaches directly and for the hosts it dials itself.
//
// The servers are addressed by IP, so nothing is resolved in the clear to
// reach them, and their certificates are checked. Queries are padded (RFC
// 8467) and race over the servers, the one that answered last going first:
// wherever the client is, the nearest reachable server ends up answering.
package doh

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/SUDOKU-ASCII/tsudoku/internal/race"
)

// Servers are the default servers: AliDNS and DNSPod, Cloudflare, Google.
var Servers = []string{
	"https://223.5.5.5/dns-query",
	"https://1.12.12.12/dns-query",
	"https://1.1.1.1/dns-query",
	"https://8.8.8.8/dns-query",
}

const (
	queryStagger = 400 * time.Millisecond // before asking the next server too
	queryTimeout = 5 * time.Second
	dialStagger  = 250 * time.Millisecond // before dialing the next address too
	minTTL       = time.Minute
	maxTTL       = time.Hour
	failTTL      = 5 * time.Second
	maxCache     = 4096
	padBlock     = 128
)

var errNoAddr = errors.New("doh: no address")

// Resolver is a caching DoH resolver. A nil *Resolver uses the system's.
type Resolver struct {
	servers []string
	hc      *http.Client
	best    atomic.Int32 // the server that answered last

	mu    sync.Mutex
	cache map[string]*entry
}

type entry struct {
	done    chan struct{}
	ips     []netip.Addr
	err     error
	expires time.Time
}

// New returns a resolver over servers, by default Servers.
func New(servers []string) *Resolver {
	if len(servers) == 0 {
		servers = Servers
	}
	t := &http.Transport{ForceAttemptHTTP2: true, MaxIdleConnsPerHost: 1, IdleConnTimeout: 2 * time.Minute,
		TLSHandshakeTimeout: queryTimeout}
	return &Resolver{servers: servers, hc: &http.Client{Transport: t, Timeout: queryTimeout},
		cache: make(map[string]*entry)}
}

// Lookup returns the IPv4 then the IPv6 addresses of host. Names without a
// dot and .local names are left to the system, and if no server answers,
// so is the name: a network that blocks DoH may still resolve.
func (r *Resolver) Lookup(ctx context.Context, host string) ([]netip.Addr, error) {
	if ip, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{ip.Unmap()}, nil
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if r == nil || !strings.Contains(host, ".") || strings.HasSuffix(host, ".local") {
		return system(ctx, host)
	}
	r.mu.Lock()
	e := r.cache[host]
	if e == nil || closed(e.done) && time.Now().After(e.expires) {
		e = &entry{done: make(chan struct{})}
		r.store(host, e)
		r.mu.Unlock()
		e.ips, e.err, e.expires = r.resolve(host)
		close(e.done)
	} else {
		r.mu.Unlock()
	}
	select {
	case <-e.done:
		return e.ips, e.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func closed(c chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// store adds e, first making room by dropping expired entries, or if none,
// half the cache.
func (r *Resolver) store(host string, e *entry) {
	if len(r.cache) >= maxCache {
		now := time.Now()
		for h, v := range r.cache {
			if closed(v.done) && now.After(v.expires) {
				delete(r.cache, h)
			}
		}
		for h := range r.cache {
			if len(r.cache) < maxCache/2 {
				break
			}
			delete(r.cache, h)
		}
	}
	r.cache[host] = e
}

func system(ctx context.Context, host string) ([]netip.Addr, error) {
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	for i, ip := range ips {
		ips[i] = ip.Unmap()
	}
	return ips, err
}

// resolve asks for A and AAAA at once, from one server after another.
func (r *Resolver) resolve(host string) ([]netip.Addr, error, time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*queryTimeout)
	defer cancel()
	type answer struct {
		ips []netip.Addr
		ttl time.Duration
	}
	best := int(r.best.Load())
	a, err := race.First(ctx, len(r.servers), queryStagger, func(ctx context.Context, i int) (answer, error) {
		s := (best + i) % len(r.servers)
		var v6 []netip.Addr
		var ttl6 time.Duration
		var err6 error
		done := make(chan struct{})
		go func() {
			v6, ttl6, err6 = r.query(ctx, s, host, dnsmessage.TypeAAAA)
			close(done)
		}()
		v4, ttl, err := r.query(ctx, s, host, dnsmessage.TypeA)
		<-done
		if err != nil && err6 != nil {
			return answer{}, err
		}
		r.best.Store(int32(s))
		if err6 == nil && (err != nil || ttl6 < ttl) {
			ttl = ttl6
		}
		return answer{append(v4, v6...), ttl}, nil
	}, nil)
	if err != nil {
		ips, err := system(ctx, host)
		return ips, err, time.Now().Add(failTTL)
	}
	if len(a.ips) == 0 {
		return nil, errNoAddr, time.Now().Add(failTTL)
	}
	return a.ips, nil, time.Now().Add(min(max(a.ttl, minTTL), maxTTL))
}

// query asks server s for the records of type t, with ID 0 and a GET, as
// RFC 8484 suggests so that answers can be cached on the way.
func (r *Resolver) query(ctx context.Context, s int, host string, t dnsmessage.Type) ([]netip.Addr, time.Duration, error) {
	name, err := dnsmessage.NewName(host + ".")
	if err != nil {
		return nil, 0, err
	}
	// Header, question, OPT record and padding option add up to a
	// multiple of padBlock.
	pad := (padBlock - (12+len(host)+2+4+11+4)%padBlock) % padBlock
	var opt dnsmessage.ResourceHeader
	opt.SetEDNS0(1232, dnsmessage.RCodeSuccess, false)
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{RecursionDesired: true})
	b.StartQuestions()
	b.Question(dnsmessage.Question{Name: name, Type: t, Class: dnsmessage.ClassINET})
	b.StartAdditionals()
	b.OPTResource(opt, dnsmessage.OPTResource{Options: []dnsmessage.Option{{Code: 12, Data: make([]byte, pad)}}})
	msg, err := b.Finish()
	if err != nil {
		return nil, 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		r.servers[s]+"?dns="+base64.RawURLEncoding.EncodeToString(msg), nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/dns-message")
	resp, err := r.hc.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return nil, 0, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, 0, errors.New("doh: " + resp.Status)
	}
	var p dnsmessage.Parser
	h, err := p.Start(body)
	if err != nil {
		return nil, 0, err
	}
	if h.RCode != dnsmessage.RCodeSuccess && h.RCode != dnsmessage.RCodeNameError {
		return nil, 0, errors.New("doh: " + h.RCode.String())
	}
	p.SkipAllQuestions()
	var ips []netip.Addr
	ttl := maxTTL
	for {
		rh, err := p.AnswerHeader()
		if err != nil {
			break // the end, or a malformed rest: keep what was read
		}
		switch rh.Type {
		case dnsmessage.TypeA:
			a, err := p.AResource()
			if err != nil {
				return ips, ttl, nil
			}
			ips = append(ips, netip.AddrFrom4(a.A))
		case dnsmessage.TypeAAAA:
			a, err := p.AAAAResource()
			if err != nil {
				return ips, ttl, nil
			}
			ips = append(ips, netip.AddrFrom16(a.AAAA).Unmap())
		default:
			p.SkipAnswer()
			continue
		}
		ttl = min(ttl, time.Duration(rh.TTL)*time.Second)
	}
	return ips, ttl, nil
}

// KeepAlive is the silence after which a TCP connection is probed, rather
// than Go's 15 s, which would keep a phone's radio awake: a probe only
// finds connections whose peer vanished, so it need not be soon.
const KeepAlive = 5 * time.Minute

// Dial connects to address, resolving its host with r and racing its
// addresses.
func (r *Resolver) Dial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	ips, err := r.Lookup(ctx, host)
	if err != nil {
		return nil, err
	}
	d := net.Dialer{KeepAlive: KeepAlive}
	return race.First(ctx, len(ips), dialStagger, func(ctx context.Context, i int) (net.Conn, error) {
		return d.DialContext(ctx, network, net.JoinHostPort(ips[i].String(), port))
	}, func(c net.Conn) { c.Close() })
}
