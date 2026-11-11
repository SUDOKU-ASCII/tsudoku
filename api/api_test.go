package api

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/SUDOKU-ASCII/tsudoku/internal/logs"
	"github.com/SUDOKU-ASCII/tsudoku/proxy"
	"github.com/SUDOKU-ASCII/tsudoku/route"
	"github.com/SUDOKU-ASCII/tsudoku/session"
	"github.com/SUDOKU-ASCII/tsudoku/users"
)

const secret = "s3cret"

func call(t *testing.T, method, url, body string, out any) int {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+secret)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatalf("%s %s: %v", method, url, err)
		}
	}
	return resp.StatusCode
}

// TestClient runs a client whose targets are local, so direct, and checks
// the API against it.
func TestClient(t *testing.T) {
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		for {
			c, err := echo.Accept()
			if err != nil {
				return
			}
			go func() { io.Copy(c, c); c.Close() }()
		}
	}()
	_, spub := session.GenerateKey()
	cpriv, _ := session.GenerateKey()
	hc, err := session.NewClient(spub, cpriv, 0)
	if err != nil {
		t.Fatal(err)
	}
	cl := proxy.NewClient("127.0.0.1:1", hc, 1)
	if cl.Router, err = route.New("pac", []string{}); err != nil {
		t.Fatal(err)
	}
	cl.Track = proxy.NewTracker()
	pln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pln.Close()
	go cl.Serve(pln)
	c := &Client{Proxy: cl, Name: "example.com:443", Listen: pln.Addr().String()}
	srv := httptest.NewServer(guard(secret, c.Handler("")))
	defer srv.Close()
	u := srv.URL

	if resp, err := http.Get(u + "/version"); err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatal("no secret: not 401")
	}
	var v struct{ Version string }
	if call(t, "GET", u+"/version", "", &v); !strings.HasPrefix(v.Version, "tsudoku ") {
		t.Errorf("version %q", v.Version)
	}

	var cfg struct {
		Mode  string `json:"mode"`
		Mixed int    `json:"mixed-port"`
	}
	if code := call(t, "PATCH", u+"/configs", `{"mode": "Global"}`, nil); code != http.StatusNoContent {
		t.Errorf("PATCH mode: %d", code)
	}
	call(t, "GET", u+"/configs", "", &cfg)
	if cfg.Mode != "global" || cfg.Mixed != pln.Addr().(*net.TCPAddr).Port || cl.Router.Mode() != "global" {
		t.Errorf("configs %+v", cfg)
	}
	if code := call(t, "PATCH", u+"/configs", `{"allow-lan": true}`, nil); code != http.StatusBadRequest {
		t.Errorf("PATCH allow-lan: %d", code)
	}
	call(t, "PATCH", u+"/configs", `{"mode": "rule"}`, nil)

	if code := call(t, "PUT", u+"/proxies/GLOBAL", `{"name": "DIRECT"}`, nil); code != http.StatusNoContent {
		t.Errorf("PUT GLOBAL: %d", code)
	}
	var ps struct {
		Proxies map[string]struct {
			Type string
			Now  string
			All  []string
		}
	}
	call(t, "GET", u+"/proxies", "", &ps)
	if g := ps.Proxies["GLOBAL"]; g.Now != "DIRECT" || len(g.All) != 3 || ps.Proxies["example.com:443"].Type != "Tsudoku" {
		t.Errorf("proxies %+v", ps)
	}

	// A connection through the SOCKS5 proxy, shown, counted and closed.
	conn, err := net.Dial("tcp", pln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ea := echo.Addr().(*net.TCPAddr)
	req := append([]byte{5, 1, 0, 5, 1, 0, 1}, ea.IP.To4()...)
	conn.Write(binary.BigEndian.AppendUint16(req, uint16(ea.Port)))
	reply := make([]byte, 2+10)
	if _, err := io.ReadFull(conn, reply); err != nil || reply[3] != 0 {
		t.Fatalf("socks: %v %v", reply, err)
	}
	conn.Write([]byte("hello"))
	io.ReadFull(conn, make([]byte, 5))
	var cs struct {
		UploadTotal uint64 `json:"uploadTotal"`
		Connections []connJSON
	}
	// The upload is counted when the write returns, which may be after
	// the echo is read.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		call(t, "GET", u+"/connections", "", &cs)
		if len(cs.Connections) != 1 {
			t.Fatalf("connections %+v", cs)
		}
		if cs.UploadTotal == 5 || time.Now().After(deadline) {
			break
		}
	}
	k := cs.Connections[0]
	if k.Upload != 5 || k.Download != 5 || k.Rule != "Local" || k.Chains[0] != "DIRECT" ||
		k.Metadata.DestPort != ea.AddrPort().String()[len("127.0.0.1:"):] || cs.UploadTotal != 5 {
		t.Errorf("connection %+v", k)
	}
	call(t, "DELETE", u+"/connections/"+k.ID, "", nil)
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Error("closed connection still open")
	}
	call(t, "GET", u+"/connections", "", &cs)
	if len(cs.Connections) != 0 {
		t.Errorf("%d connections after DELETE", len(cs.Connections))
	}

	// /traffic as JSON lines.
	req2, _ := http.NewRequest("GET", u+"/traffic", nil)
	req2.Header.Set("Authorization", "Bearer "+secret)
	resp, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	line, _ := bufio.NewReader(resp.Body).ReadBytes('\n')
	resp.Body.Close()
	var tr map[string]uint64
	if json.Unmarshal(line, &tr) != nil || tr["upTotal"] != 5 || tr["downTotal"] != 5 {
		t.Errorf("traffic %s", line)
	}

	// /logs over a WebSocket, with the token in the URL.
	ws, err := websocket.Dial("ws"+u[len("http"):]+"/logs?level=debug&token="+secret, "", u)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	time.Sleep(50 * time.Millisecond) // for the subscription
	logs.Debug.Printf("api test › a line")
	var e struct{ Type, Payload string }
	ws.SetReadDeadline(time.Now().Add(5 * time.Second))
	if err := websocket.JSON.Receive(ws, &e); err != nil || e.Type != "debug" || e.Payload != "api test › a line" {
		t.Errorf("log %+v %v", e, err)
	}
}

func TestServer(t *testing.T) {
	priv, _ := session.GenerateKey()
	cred, _ := session.Credential(priv)
	uid, _ := session.CredentialUID(cred)
	us, err := users.New([]users.Config{{Alias: "alice", Key: cred, Bandwidth: []float64{100, 20}, Data: 1}})
	if err != nil {
		t.Fatal(err)
	}
	u, _ := us.Admit(uid)
	u.Count(300, true)
	u.Count(200, false)
	end := u.Session()
	defer end()
	s := &Server{Users: us, Exposed: func() map[*users.User][]string { return map[*users.User][]string{u: {"/music"}} }}
	srv := httptest.NewServer(guard(secret, s.Handler()))
	defer srv.Close()
	var got userJSON
	if code := call(t, "GET", srv.URL+"/users/alice", "", &got); code != http.StatusOK {
		t.Fatalf("GET /users/alice: %d", code)
	}
	if got.Used != 500 || got.Down != 300 || got.Up != 200 || got.Quota != 1e9 || got.Sessions != 1 ||
		got.Bandwidth != [2]float64{100, 20} || len(got.Exposed) != 1 {
		t.Errorf("user %+v", got)
	}
	if code := call(t, "GET", srv.URL+"/users/bob", "", nil); code != http.StatusNotFound {
		t.Errorf("GET /users/bob: %d", code)
	}

	// Without a secret, nothing is refused.
	open := httptest.NewServer(guard("", s.Handler()))
	defer open.Close()
	if resp, err := http.Get(open.URL + "/users/alice"); err != nil || resp.StatusCode != http.StatusOK {
		t.Errorf("no secret: %v %v", resp.StatusCode, err)
	}
}
