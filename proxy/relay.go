package proxy

import (
	"io"
	"net"
	"sync"
)

var bufs = sync.Pool{New: func() any { return new([32 << 10]byte) }}

// relay copies both ways between a and b, passing the end of each
// direction on as a half-close, and closes both once both directions end.
func relay(a, b net.Conn) {
	done := make(chan struct{})
	go func() {
		pipe(a, b)
		close(done)
	}()
	pipe(b, a)
	<-done
	a.Close()
	b.Close()
}

func pipe(dst, src net.Conn) {
	buf := bufs.Get().(*[32 << 10]byte)
	// Hide ReadFrom/WriteTo so the pooled buffer is used rather than a
	// fresh one per copy.
	_, err := io.CopyBuffer(struct{ io.Writer }{dst}, struct{ io.Reader }{src}, buf[:])
	bufs.Put(buf)
	if c, ok := dst.(interface{ CloseWrite() error }); ok && err == nil {
		c.CloseWrite()
		return
	}
	dst.Close() // failed or cannot half-close: end both directions
	src.Close()
}
