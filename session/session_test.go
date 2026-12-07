package session

import (
	"bytes"
	"crypto/rand"
	"io"
	mathrand "math/rand/v2"
	"net"
	"testing"

	"github.com/SUDOKU-ASCII/tsudoku/sudoku"
)

func pair(t *testing.T, rate float64, l sudoku.Layout) (client, server *Conn, uid UID) {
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
	cli.Layout = l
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
	for _, l := range []sudoku.Layout{sudoku.Dense, sudoku.LowEntropy} {
		c, s, _ := pair(t, 0.2, l)
		msg := bytes.Repeat([]byte("tsudoku"), 20000)
		go s.Write(msg)
		got := make([]byte, len(msg))
		if _, err := io.ReadFull(c, got); err != nil || !bytes.Equal(got, msg) {
			t.Fatal("downlink mismatch", l, err)
		}
		go c.Write(msg)
		if _, err := io.ReadFull(s, got); err != nil || !bytes.Equal(got, msg) {
			t.Fatal("uplink mismatch", l, err)
		}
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

// TestLowEntropy: every byte of a LowEntropy session, hellos included, is
// in Alphabet, and the server takes the layout from the first byte.
func TestLowEntropy(t *testing.T) {
	spriv, spub := GenerateKey()
	upriv, _ := GenerateKey()
	cred, _ := Credential(upriv)
	srv, _ := NewServer(spriv, []string{cred}, 0.3)
	cli, _ := NewClient(spub, upriv, 0.3)
	cli.Layout = sudoku.LowEntropy
	var up, down bytes.Buffer
	c, _ := cli.Handshake(fakeConn{w: &up})
	c.Write([]byte("up"))
	if !inAlphabet(up.Bytes()) {
		t.Fatal("client byte not in Alphabet")
	}
	s, _, err := srv.Handshake(fakeConn{r: bytes.NewReader(up.Bytes()), w: &down})
	if err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 2)
	if _, err := io.ReadFull(s, got); err != nil || string(got) != "up" {
		t.Fatalf("uplink %q %v", got, err)
	}
	s.Write([]byte("down"))
	if !inAlphabet(down.Bytes()) {
		t.Fatal("server byte not in Alphabet")
	}
}

func inAlphabet(p []byte) bool {
	for _, b := range p {
		if bytes.IndexByte(sudoku.Alphabet[:], b) < 0 {
			return false
		}
	}
	return true
}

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

func TestPackets(t *testing.T) {
	for _, l := range []sudoku.Layout{sudoku.Dense, sudoku.LowEntropy} {
		testPackets(t, l)
	}
}

func testPackets(t *testing.T, l sudoku.Layout) {
	spriv, spub := GenerateKey()
	upriv, _ := GenerateKey()
	cred, _ := Credential(upriv)
	srv, _ := NewServer(spriv, []string{cred}, 0.2)
	cli, _ := NewClient(spub, upriv, 0.2)
	cli.Layout = l
	hello, cp, finish, err := cli.PacketHello()
	if err != nil || len(hello) > MaxPacket {
		t.Fatal(err, len(hello))
	}
	reply, sp, _, err := srv.AcceptPacket(hello)
	if err != nil || len(reply) > MaxPacket {
		t.Fatal(err, len(reply))
	}
	if _, _, _, err := srv.AcceptPacket(hello); err == nil {
		t.Fatal("replayed hello accepted")
	}
	if l == sudoku.LowEntropy && !(inAlphabet(hello) && inAlphabet(reply)) {
		t.Fatal("hello byte not in Alphabet")
	}
	if finish([]byte("garbage")) == nil || finish(reply) != nil {
		t.Fatal("server hello not verified")
	}

	// Messages up to many fragments, delivered shuffled with one datagram
	// lost: every message but the one it belonged to arrives intact.
	var wire [][]byte
	want := map[string]bool{}
	for _, n := range []int{0, 1, 500, 1200, 3000, 8000} {
		msg := make([]byte, n)
		rand.Read(msg)
		want[string(msg)] = true
		cp.Encode(msg, func(b []byte) error {
			if len(b) > MaxPacket || l == sudoku.LowEntropy && !inAlphabet(b) {
				t.Fatalf("datagram of %d bytes, layout %d", len(b), l)
			}
			wire = append(wire, append([]byte(nil), b...))
			return nil
		})
	}
	mathrand.Shuffle(len(wire), func(i, j int) { wire[i], wire[j] = wire[j], wire[i] })
	lost := wire[0]
	for _, b := range wire[1:] {
		if msg, ok := sp.Decode(b); ok {
			if !want[string(msg)] {
				t.Fatal("corrupt message")
			}
			delete(want, string(msg))
		}
	}
	if len(want) != 1 {
		t.Fatalf("%d messages missing", len(want))
	}
	if _, ok := sp.Decode(lost); !ok {
		t.Fatal("late datagram not reassembled")
	}
	sp.Encode([]byte("down"), func(b []byte) error {
		if msg, ok := cp.Decode(b); !ok || string(msg) != "down" {
			t.Fatal("downlink mismatch")
		}
		return nil
	})
}
