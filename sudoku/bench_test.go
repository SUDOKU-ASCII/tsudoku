package sudoku

import (
	"fmt"
	"math/rand/v2"
	"testing"
)

// The codecs on 16 KiB chunks for streams and 1100-byte datagrams, about
// what a QUIC packet takes, at padding rates 0 and 0.25, in both layouts.

var names = [...]string{Dense: "dense", LowEntropy: "lowentropy"}

func BenchmarkPacked(b *testing.B) {
	k := Keys{[]byte("up"), []byte("down")}
	p := make([]byte, 16<<10)
	for i := range p {
		p[i] = byte(rand.Uint32())
	}
	for _, l := range []Layout{Dense, LowEntropy} {
		for _, rate := range []float64{0, 0.25} {
			e, d := NewPackedEncoder(k, Down, l, rate), NewPackedDecoder(k, Down, l)
			enc := e.Append(nil, p)
			b.Run(fmt.Sprintf("%s/encode/rate=%g", names[l], rate), func(b *testing.B) {
				b.SetBytes(int64(len(p)))
				for b.Loop() {
					enc = e.Append(enc[:0], p)
				}
			})
			b.Run(fmt.Sprintf("%s/decode/rate=%g", names[l], rate), func(b *testing.B) {
				src := e.Append(nil, p)
				dst := make([]byte, len(src)) // room for any decoder state
				src = src[:len(src)/5*5]
				b.SetBytes(int64(len(p)))
				for b.Loop() {
					d.Decode(dst, src)
				}
			})
		}
	}
}

func BenchmarkDatagram(b *testing.B) {
	p := make([]byte, 1100)
	for i := range p {
		p[i] = byte(rand.Uint32())
	}
	for _, l := range []Layout{Dense, LowEntropy} {
		d := NewDatagrams(Keys{[]byte("up"), []byte("down")}, Down, l)
		for _, rate := range []float64{0, 0.25} {
			e := d.NewEncoder(rate)
			b.Run(fmt.Sprintf("%s/encode/rate=%g", names[l], rate), func(b *testing.B) {
				var dst []byte
				b.SetBytes(int64(len(p)))
				for b.Loop() {
					dst = e.Append(dst[:0], p)
				}
			})
			b.Run(fmt.Sprintf("%s/decode/rate=%g", names[l], rate), func(b *testing.B) {
				src := e.Append(nil, p)
				buf := make([]byte, len(src))
				b.SetBytes(int64(len(p)))
				for b.Loop() {
					copy(buf, src)
					if _, err := d.Decode(buf, buf); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
