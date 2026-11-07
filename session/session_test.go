package session

import (
	"bytes"
	"io"
	"net"
	"testing"
)

func pair(t *testing.T, rate float64) (client, server *Conn, uid UID) {
	t.Helper()
	spriv, spub := GenerateKey()
	upriv, _ := GenerateKey()
	cred, err := Credential(upriv)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(spriv, []string{cred}, rate)
	if err != nil {
		t.Fatal(err)
	}
	cli, err := NewClient(spub, upriv, rate)
	if err != nil {
		t.Fatal(err)
	}
	a, b := tcpPair(t)
	type result struct {
		c   *Conn
		uid UID
		err error
	}
	done := make(chan result, 1)
	go func() {
		c, u, err := srv.Handshake(b)
		done <- result{c, u, err}
	}()
	client, err = cli.Handshake(a)
	if err != nil {
		t.Fatal(err)
	}
	go client.Write([]byte("early")) // 0-RTT: data rides with the hello
	r := <-done
	if r.err != nil {
		t.Fatal(r.err)
	}
	if r.uid != cli.uid {
		t.Fatal("uid mismatch")
	}
	got := make([]byte, 5)
	if _, err := io.ReadFull(r.c, got); err != nil || string(got) != "early" {
		t.Fatalf("early data %q %v", got, err)
	}
	return client, r.c, r.uid
}

func TestSession(t *testing.T) {
	c, s, _ := pair(t, 0.2)
	msg := bytes.Repeat([]byte("tsudoku"), 20000)
	go s.Write(msg)
	got := make([]byte, len(msg))
	if _, err := io.ReadFull(c, got); err != nil || !bytes.Equal(got, msg) {
		t.Fatal("downlink mismatch", err)
	}
	go c.Write(msg)
	if _, err := io.ReadFull(s, got); err != nil || !bytes.Equal(got, msg) {
		t.Fatal("uplink mismatch", err)
	}
}

// tcpPair returns both ends of a loopback TCP connection; unlike net.Pipe
// it buffers, as the handshake expects of a real network.
func tcpPair(t *testing.T) (net.Conn, net.Conn) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	a, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	b, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close(); b.Close() })
	return a, b
}

// fakeConn reads from r and writes to w.
type fakeConn struct {
	net.Conn
	r io.Reader
	w io.Writer
}

func (c fakeConn) Read(p []byte) (int, error)  { return c.r.Read(p) }
func (c fakeConn) Write(p []byte) (int, error) { return c.w.Write(p) }

func TestHandshakeRejects(t *testing.T) {
	spriv, spub := GenerateKey()
	upriv, _ := GenerateKey()
	cred, _ := Credential(upriv)
	cli, _ := NewClient(spub, upriv, 0.1)
	var hello bytes.Buffer
	c, _ := cli.Handshake(fakeConn{w: &hello})
	c.Write(nil)

	try := func(srv *Server, wire []byte) error {
		_, _, err := srv.Handshake(fakeConn{r: bytes.NewReader(wire), w: io.Discard})
		return err
	}
	srv, _ := NewServer(spriv, []string{cred}, 0)
	if err := try(srv, hello.Bytes()); err != nil {
		t.Fatal("valid hello rejected:", err)
	}
	if try(srv, hello.Bytes()) == nil {
		t.Fatal("replayed hello accepted")
	}
	stranger, _ := NewServer(spriv, nil, 0)
	if try(stranger, hello.Bytes()) == nil {
		t.Fatal("unknown user accepted")
	}
	for i, b := range hello.Bytes() {
		if b < 0x40 && b != '\n' {
			continue // padding carries nothing to authenticate
		}
		w := bytes.Clone(hello.Bytes())
		w[i] ^= 0x01
		if fresh, _ := NewServer(spriv, []string{cred}, 0); try(fresh, w) == nil {
			t.Fatalf("tampered byte %d accepted", i)
		}
	}
}
