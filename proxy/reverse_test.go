package proxy

import (
	"bufio"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/SUDOKU-ASCII/tsudoku/session"
	"github.com/SUDOKU-ASCII/tsudoku/users"
)

// TestReverse exposes HTTP and TCP services through a client and reaches
// them on the server's reverse port by HTTP host and path, the SSH banner
// and the Minecraft handshake.
func TestReverse(t *testing.T) {
	svc := func(id string) string {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, id+" "+r.Host+r.URL.Path+" "+r.Header.Get("X-Forwarded-For"))
		}))
		t.Cleanup(s.Close)
		return s.Listener.Addr().String()
	}
	echo := listen(t)
	go func() {
		for {
			c, err := echo.Accept()
			if err != nil {
				return
			}
			go func() { io.Copy(c, c); c.Close() }()
		}
	}()

	spriv, spub := session.GenerateKey()
	cpriv, _ := session.GenerateKey()
	cred, _ := session.Credential(cpriv)
	hs, err := session.NewServer(spriv, []string{cred}, 0)
	if err != nil {
		t.Fatal(err)
	}
	us, err := users.New([]users.Config{{Alias: "home", Key: cred,
		Expose: []string{"music.example", "music.example/app", "/", "ssh", "minecraft"}}})
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(hs, nil, nil)
	srv.Users = us
	sln, rln := listen(t), listen(t)
	go srv.Serve(sln)
	go srv.ServeReverse(rln)
	hc, err := session.NewClient(spub, cpriv, 0)
	if err != nil {
		t.Fatal(err)
	}
	err = NewClient(sln.Addr().String(), hc, 1).Expose(map[string]string{
		"Music.example":      svc("music"),
		"music.example/app/": svc("app"),
		"/":                  svc("root"),
		"ssh":                echo.Addr().String(),
		"minecraft":          echo.Addr().String(),
		"other.example":      echo.Addr().String(), // refused
	})
	if err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(5 * time.Second); srv.exposed.get("minecraft") == nil; {
		if time.Now().After(end) {
			t.Fatal("names not exposed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if srv.exposed.get("other.example") != nil {
		t.Fatal("other.example exposed, not in the user's expose")
	}

	// One connection, requests for several names.
	c, err := net.Dial("tcp", rln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r := bufio.NewReader(c)
	for _, tc := range []struct{ host, path, want string }{
		{"music.example", "/song", "music music.example/song 127.0.0.1"},
		{"MUSIC.example:8080", "/app/x", "app MUSIC.example:8080/app/x 127.0.0.1"},
		{"music.example", "/application", "music music.example/application 127.0.0.1"},
		{"203.0.113.7", "/", "root 203.0.113.7/ 127.0.0.1"},
	} {
		req, _ := http.NewRequest("GET", "http://"+tc.host+tc.path, nil)
		if err := req.Write(c); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(r, req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		if string(b) != tc.want {
			t.Errorf("%s%s: %q, want %q", tc.host, tc.path, b, tc.want)
		}
	}

	hello := []byte("SSH-2.0-OpenSSH_9.9\r\n")
	mc := []byte{0, 0xff, 0x05} // packet id, protocol version 767
	host := "203.0.113.7"
	mc = append(append(append(mc, byte(len(host))), host...), 0x63, 0xdd, 1) // port 25565, status
	mc = append(binary.AppendUvarint(nil, uint64(len(mc))), mc...)
	mc = append(mc, 1, 0) // status request
	for _, p := range [][]byte{hello, mc} {
		c, err := net.Dial("tcp", rln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		c.SetDeadline(time.Now().Add(5 * time.Second))
		c.Write(p)
		b := make([]byte, len(p))
		if _, err := io.ReadFull(c, b); err != nil || string(b) != string(p) {
			t.Errorf("%q: echoed %q, %v", p, b, err)
		}
		c.Close()
	}

	// Nothing is exposed for a protocol that names nothing.
	c, err = net.Dial("tcp", rln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	c.SetDeadline(time.Now().Add(5 * time.Second))
	c.Write([]byte(strings.Repeat("\x16", 16)))
	if n, err := c.Read(make([]byte, 1)); err == nil {
		t.Errorf("unknown protocol: read %d bytes, want the connection closed", n)
	}
	c.Close()
}

// TestMount mounts services that know nothing of their names' paths, and
// checks requests under the name, redirects, cookies, requests claimed by
// Referer and cookie, a WebSocket-like upgrade, https, and the edges.
func TestMount(t *testing.T) {
	app := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login", "/app/login":
			http.SetCookie(w, &http.Cookie{Name: "sysauth", Value: "1", Path: "/cgi-bin", Domain: "192.168.1.1", HttpOnly: true})
			http.Redirect(w, r, "/cgi-bin/luci/", http.StatusFound)
		case "/abs":
			http.Redirect(w, r, "http://"+r.Host+"/cgi-bin/x?y=1", http.StatusFound)
		case "/away":
			http.Redirect(w, r, "https://example.com/x", http.StatusFound)
		case "/app/r":
			http.Redirect(w, r, "/app/q", http.StatusFound)
		case "/ws":
			c, rw, _ := http.NewResponseController(w).Hijack()
			rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: test\r\n\r\n")
			rw.Flush()
			io.Copy(c, rw)
			c.Close()
		default:
			io.WriteString(w, "app "+r.URL.EscapedPath()+" "+r.Header.Get("X-Forwarded-Prefix")+" "+r.Header.Get("Referer")+" "+r.Header.Get("X-Forwarded-For"))
		}
	})
	plain, tls := httptest.NewServer(app), httptest.NewTLSServer(app)
	defer plain.Close()
	defer tls.Close()
	root := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "root "+r.URL.Path) }))
	defer root.Close()
	down := listen(t)
	down.Close()

	spriv, spub := session.GenerateKey()
	cpriv, _ := session.GenerateKey()
	cred, _ := session.Credential(cpriv)
	hs, _ := session.NewServer(spriv, []string{cred}, 0)
	us, _ := users.New([]users.Config{{Alias: "home", Key: cred, Expose: []string{"*"}}})
	srv := NewServer(hs, nil, nil)
	srv.Users = us
	sln, rln := listen(t), listen(t)
	go srv.Serve(sln)
	go srv.ServeReverse(rln)
	hc, _ := session.NewClient(spub, cpriv, 0)
	cl := NewClient(sln.Addr().String(), hc, 1)
	for _, bad := range []string{"ftp://192.168.1.1/", "http:///x", "http://u:p@192.168.1.1/", "http://192.168.1.1/?a=b"} {
		if cl.Expose(map[string]string{"/x": bad}) == nil {
			t.Errorf("%q taken", bad)
		}
	}
	err := cl.Expose(map[string]string{
		"/":     root.Listener.Addr().String(),
		"/luci": plain.URL,
		"/tls":  tls.URL + "/",
		"/sub":  plain.URL + "/app/",
		"/down": "http://" + down.Addr().String(),
	})
	if err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(5 * time.Second); srv.exposed.get("/down") == nil; {
		if time.Now().After(end) {
			t.Fatal("names not exposed")
		}
		time.Sleep(10 * time.Millisecond)
	}

	base := "http://" + rln.Addr().String()
	hc0 := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	type req struct {
		path, referer, cookie string
		navigate              bool
	}
	do := func(q req) (*http.Response, string) {
		r, _ := http.NewRequest("GET", base+q.path, nil)
		if q.referer != "" {
			r.Header.Set("Referer", q.referer)
		}
		if q.cookie != "" {
			r.Header.Set("Cookie", mountCookie+"="+q.cookie)
		}
		if q.navigate {
			r.Header.Set("Sec-Fetch-Mode", "navigate")
		}
		resp, err := hc0.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, string(b)
	}
	page := base + "/luci/cgi-bin/luci/admin"
	for _, c := range []struct {
		q          req
		code       int
		body, loc  string
		setCookies []string
	}{
		{q: req{path: "/luci/cgi-bin/luci/"}, code: 200, body: "app /cgi-bin/luci/ /luci  127.0.0.1"},
		{q: req{path: "/luci"}, code: 200, body: "app / /luci  127.0.0.1"},
		{q: req{path: "/luci/a%2Fb", referer: page}, code: 200, body: "app /a%2Fb /luci " + strings.Replace(page, "/luci", "", 1) + " 127.0.0.1"},
		{q: req{path: "/luci/login"}, code: 302, loc: "/luci/cgi-bin/luci/",
			setCookies: []string{"sysauth=1; Path=/cgi-bin; HttpOnly", "sysauth=1; Path=/cgi-bin; HttpOnly; Path=/luci/cgi-bin"}},
		{q: req{path: "/luci/abs"}, code: 302, loc: "/luci/cgi-bin/x?y=1"},
		{q: req{path: "/luci/away"}, code: 302, loc: "https://example.com/x"},
		{q: req{path: "/luciX"}, code: 200, body: "root /luciX"},
		// Claimed: by Referer, a page's own, then by the cookie.
		{q: req{path: "/static/app.js", referer: page}, code: 200, body: "app /static/app.js  " + strings.Replace(page, "/luci", "", 1) + " 127.0.0.1"},
		{q: req{path: "/cgi-bin/luci/x?q=1", referer: page, navigate: true}, code: 307, loc: "/luci/cgi-bin/luci/x?q=1",
			setCookies: []string{mountCookie + "=/luci; Path=/; HttpOnly; SameSite=Lax"}},
		{q: req{path: "/static/x", cookie: "/luci"}, code: 200, body: "app /static/x   127.0.0.1"},
		{q: req{path: "/static/x", cookie: "/nothing"}, code: 200, body: "root /static/x"},
		{q: req{path: "/", cookie: "/luci", navigate: true}, code: 200, body: "root /"},        // typed or bookmarked
		{q: req{path: "/x", referer: base + "/", cookie: "/luci"}, code: 200, body: "root /x"}, // a page of the root's
		{q: req{path: "/x", referer: "http://elsewhere.example/luci/"}, code: 200, body: "root /x"},
		{q: req{path: "/luci/", navigate: true}, code: 200, body: "app / /luci  127.0.0.1",
			setCookies: []string{mountCookie + "=/luci; Path=/; HttpOnly; SameSite=Lax"}},
		{q: req{path: "/luci/", cookie: "/luci", navigate: true}, code: 200, body: "app / /luci  127.0.0.1"},
		// Other URLs.
		{q: req{path: "/tls/a"}, code: 200, body: "app /a /tls  127.0.0.1"},
		{q: req{path: "/sub/q"}, code: 200, body: "app /app/q /sub  127.0.0.1"},
		{q: req{path: "/sub/r"}, code: 302, loc: "/sub/q"},
		{q: req{path: "/sub/login"}, code: 302, loc: "/cgi-bin/luci/", // outside /app/, so left
			setCookies: []string{"sysauth=1; Path=/cgi-bin; HttpOnly"}},
		{q: req{path: "/down/x"}, code: 502},
	} {
		resp, body := do(c.q)
		if resp.StatusCode != c.code || c.body != "" && body != c.body || resp.Header.Get("Location") != c.loc ||
			strings.Join(resp.Header.Values("Set-Cookie"), "\n") != strings.Join(c.setCookies, "\n") {
			t.Errorf("%+v: %d %q, Location %q, Set-Cookie %q", c.q, resp.StatusCode, body, resp.Header.Get("Location"), resp.Header.Values("Set-Cookie"))
		}
	}

	// HTTP/1.0, without a Host.
	c, err := net.Dial("tcp", rln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(c, "GET /luci/x HTTP/1.0\r\n\r\n")
	if resp, err := http.ReadResponse(bufio.NewReader(c), nil); err != nil || resp.StatusCode != http.StatusOK {
		t.Errorf("HTTP/1.0: %v %v", resp, err)
	}
	c.Close()

	// An upgrade, claimed by the cookie as a WebSocket is.
	c, err = net.Dial("tcp", rln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	io.WriteString(c, "GET /ws HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: test\r\nCookie: "+mountCookie+"=/luci\r\n\r\n")
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade: %v %v", resp, err)
	}
	io.WriteString(c, "ping")
	b := make([]byte, 4)
	if _, err := io.ReadFull(br, b); err != nil || string(b) != "ping" {
		t.Errorf("upgraded: %q %v", b, err)
	}
}
