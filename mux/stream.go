package mux

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"time"
)

// Stream is one multiplexed stream; it implements net.Conn. A datagram
// stream carries whole datagrams via ReadDatagram and WriteDatagram
// instead.
type Stream struct {
	sess *Session
	id   uint32
	kind byte
	addr []byte

	mu      sync.Mutex
	buf     []byte // received bytes; buf[off:] are unread
	off     int
	unacked int       // bytes read since the last window update
	window  int       // receive window
	epoch   time.Time // start of the current window-tuning epoch
	credit  int       // bytes the peer allows us to send
	rerr    error     // why reading ended: io.EOF, a reset, a close
	werr    error     // why writing ended
	finSent bool
	finRecv bool
	closed  bool
	dgrams  [][]byte

	readable, writable chan struct{} // capacity 1: "something changed"
	rdl, wdl           deadline
}

var errWriteClosed = errors.New("mux: write after CloseWrite")

func newStream(s *Session, id uint32, kind byte, addr []byte) *Stream {
	return &Stream{
		sess: s, id: id, kind: kind, addr: addr,
		window: initialWindow, credit: initialWindow, epoch: time.Now(),
		readable: make(chan struct{}, 1), writable: make(chan struct{}, 1),
	}
}

// Kind and Addr are what the client passed to Open.
func (st *Stream) Kind() byte   { return st.kind }
func (st *Stream) Addr() []byte { return st.addr }

func notify(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

func (st *Stream) wait(c chan struct{}, d *deadline) error {
	select {
	case <-c:
		return nil
	case <-d.wait():
		return os.ErrDeadlineExceeded
	case <-st.sess.done:
		return st.sess.loadErr()
	}
}

func (st *Stream) Read(p []byte) (int, error) {
	for {
		st.mu.Lock()
		if st.off < len(st.buf) {
			n := copy(p, st.buf[st.off:])
			st.off += n
			if st.off == len(st.buf) {
				st.off = 0
				st.buf = st.buf[:0]
				if cap(st.buf) > initialWindow {
					st.buf = nil // a drained, oversized buffer is not kept
				}
			}
			inc := st.consumed(n)
			st.mu.Unlock()
			if inc > 0 {
				st.sess.send(frameWindow, st.id, binary.BigEndian.AppendUint32(nil, uint32(inc)))
			}
			return n, nil
		}
		err := st.rerr
		st.mu.Unlock()
		if err != nil {
			return 0, err
		}
		if err := st.wait(st.readable, &st.rdl); err != nil {
			return 0, err
		}
	}
}

// consumed records n bytes read and returns the window increment due, if
// any. The window doubles when the reader drains it faster than one window
// per two round trips, the sign that the window, not the reader, limits
// throughput. Slow readers never grow it, so a stalled stream holds at
// most its current window and cannot hurt the others.
func (st *Stream) consumed(n int) int {
	if st.unacked += n; st.unacked < st.window/4 {
		return 0
	}
	inc := st.unacked
	st.unacked = 0
	now := time.Now()
	rtt := st.sess.rtt.Load()
	if st.window < maxWindow && int64(now.Sub(st.epoch))*int64(st.window) < int64(inc)*2*rtt {
		inc += st.window
		st.window *= 2
	}
	st.epoch = now
	return inc
}

func (st *Stream) Write(p []byte) (int, error) {
	n := 0
	for n < len(p) {
		st.mu.Lock()
		if st.werr != nil {
			st.mu.Unlock()
			return n, st.werr
		}
		if st.credit == 0 {
			st.mu.Unlock()
			if err := st.wait(st.writable, &st.wdl); err != nil {
				return n, err
			}
			continue
		}
		k := min(len(p)-n, st.credit, maxPayload)
		st.credit -= k
		st.mu.Unlock()
		if err := st.sess.send(frameData, st.id, p[n:n+k]); err != nil {
			return n, err
		}
		n += k
	}
	return n, nil
}

// CloseWrite sends end-of-stream; the stream stays readable.
func (st *Stream) CloseWrite() error {
	st.mu.Lock()
	if st.werr != nil {
		st.mu.Unlock()
		return nil
	}
	st.werr, st.finSent = errWriteClosed, true
	done := st.finRecv
	st.mu.Unlock()
	if done {
		st.sess.remove(st.id)
	}
	return st.sess.send(frameFin, st.id, nil)
}

// Close ends the stream. If the peer had finished writing, the close is
// graceful; otherwise the stream is reset so the peer stops sending.
func (st *Stream) Close() error {
	st.mu.Lock()
	if st.closed {
		st.mu.Unlock()
		return nil
	}
	st.closed = true
	graceful, finSent := st.finRecv, st.finSent
	st.end(net.ErrClosed)
	st.buf, st.dgrams = nil, nil
	st.mu.Unlock()
	st.sess.remove(st.id)
	switch {
	case !graceful:
		return st.sess.send(frameReset, st.id, nil)
	case !finSent:
		return st.sess.send(frameFin, st.id, nil)
	}
	return nil
}

// end records why the stream ended, keeping earlier reasons; mu is held.
func (st *Stream) end(err error) {
	if st.rerr == nil {
		st.rerr = err
	}
	if st.werr == nil {
		st.werr = err
	}
	notify(st.readable)
	notify(st.writable)
}

// receive appends data from the peer, which must stay within the window.
func (st *Stream) receive(p []byte) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.closed {
		return nil // racing our reset
	}
	if st.finRecv || len(st.buf)-st.off+len(p) > st.window {
		return errProtocol
	}
	if st.off > 0 && len(st.buf)+len(p) > cap(st.buf) {
		st.buf = st.buf[:copy(st.buf, st.buf[st.off:])]
		st.off = 0
	}
	st.buf = append(st.buf, p...)
	notify(st.readable)
	return nil
}

func (st *Stream) receiveFin() {
	st.mu.Lock()
	st.finRecv = true
	if st.rerr == nil {
		st.rerr = io.EOF
	}
	done := st.finSent
	st.mu.Unlock()
	notify(st.readable)
	if done {
		st.sess.remove(st.id)
	}
}

func (st *Stream) addCredit(n int) {
	st.mu.Lock()
	st.credit += n
	st.mu.Unlock()
	notify(st.writable)
}

// abort ends the stream on a reset from the peer.
func (st *Stream) abort() {
	st.mu.Lock()
	st.end(ErrReset)
	st.mu.Unlock()
	st.sess.remove(st.id)
}

// refuse resets a stream the session cannot take; called by the read loop.
func (st *Stream) refuse() {
	st.abort()
	st.sess.control(frameReset, st.id, nil)
}

func (st *Stream) receiveDgram(p []byte) {
	st.mu.Lock()
	if !st.closed && len(st.dgrams) < dgramBacklog { // else drop, as UDP would
		st.dgrams = append(st.dgrams, append([]byte(nil), p...))
		notify(st.readable)
	}
	st.mu.Unlock()
}

// ReadDatagram returns the next datagram of a datagram stream.
func (st *Stream) ReadDatagram() ([]byte, error) {
	for {
		st.mu.Lock()
		if len(st.dgrams) > 0 {
			d := st.dgrams[0]
			st.dgrams[0] = nil
			st.dgrams = st.dgrams[1:]
			st.mu.Unlock()
			return d, nil
		}
		err := st.rerr
		st.mu.Unlock()
		if err != nil {
			return nil, err
		}
		if err := st.wait(st.readable, &st.rdl); err != nil {
			return nil, err
		}
	}
}

// WriteDatagram sends p as one datagram. Like UDP it may drop p, here when
// the session is congested, rather than delay it.
func (st *Stream) WriteDatagram(p []byte) error {
	if len(p) > maxPayload {
		return errors.New("mux: datagram too large")
	}
	st.mu.Lock()
	err := st.werr
	st.mu.Unlock()
	if err != nil {
		return err
	}
	return st.sess.send(frameDgram, st.id, p)
}

func (st *Stream) LocalAddr() net.Addr  { return st.sess.addr(false) }
func (st *Stream) RemoteAddr() net.Addr { return st.sess.addr(true) }

func (st *Stream) SetDeadline(t time.Time) error {
	st.rdl.set(t)
	st.wdl.set(t)
	return nil
}
func (st *Stream) SetReadDeadline(t time.Time) error  { st.rdl.set(t); return nil }
func (st *Stream) SetWriteDeadline(t time.Time) error { st.wdl.set(t); return nil }
