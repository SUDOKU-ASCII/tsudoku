package httpht

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestPushOrder sends a conn's second push before anything else: it must
// still start the conn, and the bytes must come out in order.
func TestPushOrder(t *testing.T) {
	ht := NewServer("key", nil)
	srv := httptest.NewServer(ht)
	defer srv.Close()
	sid := [16]byte{1}
	post := func(kind byte, seq uint32, body string) int {
		tok := token{sid: sid, kind: kind, seq: seq}.encode(ht.key)
		resp, err := http.Post(srv.URL+"/p/"+tok, "", bytes.NewReader([]byte(body)))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if post(kindPush, 1, "world") != 200 || post(kindPush, 0, "hello ") != 200 {
		t.Fatal("pushes refused")
	}
	c, _ := ht.Accept()
	got := make([]byte, 11)
	if _, err := io.ReadFull(c, got); err != nil || string(got) != "hello world" {
		t.Fatalf("%q, %v", got, err)
	}
	if post(kindPush, 1, "again") != 400 {
		t.Fatal("repeated push accepted")
	}
	c.Close()
	if post(kindPull, 1, "") != 404 { // a late pull must not revive the conn
		t.Fatal("pull after close")
	}
}
