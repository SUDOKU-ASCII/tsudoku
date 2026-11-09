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
