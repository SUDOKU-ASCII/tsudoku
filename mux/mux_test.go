package mux

import (
	"bytes"
	"crypto/rand"
	"io"
	"net"
	"testing"
	"time"
)

func sessions(t *testing.T) (*Session, *Session) {
	a, b := net.Pipe()
	c, s := Client(a), Server(b)
	t.Cleanup(func() { c.Close(); s.Close() })
	return c, s
}

func TestStream(t *testing.T) {
	c, s := sessions(t)
	msg := make([]byte, 3<<20)
	rand.Read(msg)
	go func() { // echo server
		st, err := s.Accept()
		if err != nil || string(st.Addr()) != "example.com:443" {
			t.Error("accept", err)
			return
		}
		io.Copy(st, st)
		st.CloseWrite()
	}()
	st, err := c.Open(KindStream, []byte("example.com:443"))
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		st.Write(msg)
		st.CloseWrite()
	}()
	got, err := io.ReadAll(st)
	if err != nil || !bytes.Equal(got, msg) {
		t.Fatal("echo mismatch", err)
	}
	st.Close()
	time.Sleep(10 * time.Millisecond)
	if c.NumStreams() != 0 || s.NumStreams() != 0 {
		t.Fatal("streams not released", c.NumStreams(), s.NumStreams())
	}
}

// TestNoCollateralStall: a stream whose reader never reads must not slow
// any other stream of the session.
func TestNoCollateralStall(t *testing.T) {
	c, s := sessions(t)
	stalled, _ := c.Open(KindStream, nil)
	go stalled.Write(make([]byte, 8<<20)) // blocks once its window is full
	busy, _ := c.Open(KindStream, nil)
	go func() {
		busy.Write(make([]byte, 8<<20))
		busy.CloseWrite()
	}()
	s.Accept() // the stalled stream, never read
	st, _ := s.Accept()
	done := make(chan int64)
	go func() {
		n, _ := io.Copy(io.Discard, st)
		done <- n
	}()
	select {
	case n := <-done:
		if n != 8<<20 {
			t.Fatal("short read", n)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stream stalled behind an unread one")
	}
}

func TestDatagram(t *testing.T) {
	c, s := sessions(t)
	st, _ := c.Open(KindDatagram, nil)
	for _, d := range []string{"a", "bb", "ccc"} {
		st.WriteDatagram([]byte(d))
	}
	peer, _ := s.Accept()
	for _, want := range []string{"a", "bb", "ccc"} {
		if d, err := peer.ReadDatagram(); err != nil || string(d) != want {
			t.Fatalf("datagram %q %v", d, err)
		}
	}
}

// BenchmarkStream measures one-way throughput of 4 concurrent streams over
// loopback TCP, as a proxy session carries them.
func BenchmarkStream(b *testing.B) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		b.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		s := Server(conn)
		for {
			st, err := s.Accept()
			if err != nil {
				return
			}
			go io.Copy(io.Discard, st)
		}
	}()
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		b.Fatal(err)
	}
	c := Client(conn)
	defer c.Close()
	const streams = 4
	buf := make([]byte, 32<<10)
	b.SetBytes(int64(len(buf)) * streams)
	b.ResetTimer()
	done := make(chan struct{})
	for range streams {
		st, _ := c.Open(KindStream, nil)
		go func() {
			for range b.N {
				st.Write(buf)
			}
			done <- struct{}{}
		}()
	}
	for range streams {
		<-done
	}
}
