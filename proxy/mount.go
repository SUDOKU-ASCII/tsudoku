package proxy

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/SUDOKU-ASCII/tsudoku/internal/logs"
)

// A mount is an exposed name whose service is given as a URL, so that a
// service that knows nothing of the name's path still works under it:
// requests have the name's path replaced by the URL's, and responses get
// it back in their redirects and cookies. Bodies are left alone; the
// server routes by Referer the requests of a page under the name that
// leave its path out.
type mount struct {
	name   string
	prefix string   // the name's path; "" for a host or /
	base   string   // the URL's path, without a trailing slash
	url    *url.URL // the service: scheme and host
}

func newMount(name, target string) (*mount, error) {
	u, err := url.Parse(target)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("%q is not an http:// or https:// URL of a host and path", target)
	}
	_, prefix := namePath(name)
	if prefix == "/" {
		prefix = ""
	}
	return &mount{name: name, prefix: prefix, base: strings.TrimSuffix(u.EscapedPath(), "/"),
		url: &url.URL{Scheme: u.Scheme, Host: u.Host}}, nil
}

// namePath splits a name into its host and its path, "" for a bare host.
func namePath(name string) (host, path string) {
	if i := strings.IndexByte(name, '/'); i >= 0 {
		return name[:i], name[i:]
	}
	return name, ""
}

// under returns what follows dir in path, if path is dir or below it.
func under(path, dir string) (string, bool) {
	rest, ok := strings.CutPrefix(path, dir)
	if !ok || rest != "" && rest[0] != '/' {
		return "", false
	}
	return rest, true
}

// in maps the escaped path of a request to that of the service, if under
// the prefix: a request routed by Referer comes without it, and is left so.
func (m *mount) in(path string) (string, bool) {
	rest, ok := under(path, m.prefix)
	if !ok {
		return path, false
	}
	if rest = m.base + rest; rest == "" {
		rest = "/"
	}
	return rest, true
}

// out maps a path of the service back, if under the URL's path.
func (m *mount) out(path string) string {
	rest, ok := under(path, m.base)
	if !ok || !strings.HasPrefix(path, "/") {
		return path
	}
	if rest = m.prefix + rest; rest == "" {
		rest = "/"
	}
	return rest
}

type mountKey struct{}

// mounted is a stream of a request for a mount.
type mounted struct {
	net.Conn
	m *mount
}

// serveMounts proxies the requests of the streams sent to web to their
// mounts' services.
func serveMounts(web conns) {
	tr := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: dialTimeout}).DialContext,
		TLSClientConfig:     &tls.Config{InsecureSkipVerify: true}, // a service at home mostly has a certificate of its own making
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     time.Minute,
	}
	rp := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			m := r.In.Context().Value(mountKey{}).(*mount)
			r.Out.URL.Scheme, r.Out.URL.Host = m.url.Scheme, m.url.Host
			path, prefixed := m.in(r.In.URL.EscapedPath())
			r.Out.URL.Path, _ = url.PathUnescape(path)
			r.Out.URL.RawPath = path
			for _, h := range [...]string{"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto"} {
				if v := r.In.Header.Values(h); v != nil { // as the server set them
					r.Out.Header[h] = v
				}
			}
			if prefixed && m.prefix != "" {
				r.Out.Header.Set("X-Forwarded-Prefix", m.prefix)
			}
			if ref, err := url.Parse(r.In.Header.Get("Referer")); err == nil && ref.Host != "" && ref.Host == r.In.Host {
				if p, ok := m.in(ref.EscapedPath()); ok {
					ref.Path, _ = url.PathUnescape(p)
					ref.RawPath = p
					r.Out.Header.Set("Referer", ref.String())
				}
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			m := resp.Request.Context().Value(mountKey{}).(*mount)
			if loc := resp.Header.Get("Location"); loc != "" {
				resp.Header.Set("Location", m.location(loc, resp.Request.Host))
			}
			if cs := resp.Header.Values("Set-Cookie"); cs != nil {
				resp.Header["Set-Cookie"] = m.cookies(cs)
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			logs.Debug.Printf("%s › %v", r.Context().Value(mountKey{}).(*mount).name, err)
			w.WriteHeader(http.StatusBadGateway)
		},
		Transport: tr,
		ErrorLog:  quiet,
	}
	(&http.Server{
		Handler:           rp,
		ReadHeaderTimeout: sniffTimeout,
		ErrorLog:          quiet,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			return context.WithValue(ctx, mountKey{}, c.(*mounted).m)
		},
	}).Serve(web)
}

// location maps a redirect to the service, by path or by URL of the
// visitor's host or the service's, back under the prefix.
func (m *mount) location(loc, host string) string {
	u, err := url.Parse(loc)
	if err != nil || u.Opaque != "" {
		return loc
	}
	if u.Host != "" {
		if u.Host != host && u.Host != m.url.Host {
			return loc // elsewhere
		}
		if u.Scheme == "https" && m.url.Scheme == "http" {
			logs.Warn.Printf("%s › the service redirects to https: give it as https://%s in expose", m.name, m.url.Host)
			return loc
		}
	} else if !strings.HasPrefix(u.Path, "/") {
		return loc // relative to the request, which the browser made under the prefix
	}
	p := m.out(u.EscapedPath())
	u.Scheme, u.Host, u.User = "", "", nil
	u.Path, _ = url.PathUnescape(p)
	u.RawPath = p
	return u.String()
}

// cookies maps Set-Cookie lines: a cookie of the service's host is one of
// the visitor's, and one of a path under the URL's is set for the path as
// the visitor sees it too, to come with requests both under the prefix and
// routed by Referer without it.
func (m *mount) cookies(lines []string) []string {
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		attrs := strings.Split(line, ";")
		kept, path := attrs[:1], ""
		for _, a := range attrs[1:] {
			k, v, _ := strings.Cut(strings.TrimSpace(a), "=")
			switch strings.ToLower(k) {
			case "domain":
				continue
			case "path":
				path = v
			}
			kept = append(kept, a)
		}
		out = append(out, strings.Join(kept, ";"))
		if p := m.out(path); path != "" && path != "/" && p != path {
			out = append(out, strings.Join(kept, ";")+"; Path="+p) // the last Path wins
		}
	}
	return out
}
