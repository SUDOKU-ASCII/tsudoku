package sudoku

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"math/rand/v2"
	"testing"
)

// TestCanonical pins every derived constant other implementations must
// reproduce: grid order, templates, and the keyed Stream.
func TestCanonical(t *testing.T) {
	if len(Grids) != 288 || len(Templates) != 32 {
		t.Fatalf("grids %d templates %d", len(Grids), len(Templates))
	}
	h := sha256.New()
	for _, g := range Grids {
		h.Write(g[:])
	}
	for _, c := range Templates {
		h.Write(c[:])
	}
	for _, v := range NewStream([]byte("tsudoku"), "test").Perm(288) {
		h.Write(binary.BigEndian.AppendUint16(nil, uint16(v)))
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != canonicalDigest {
		t.Fatalf("canonical digest %s", got)
	}
}

const canonicalDigest = "7185e2729f3a8d3036bbf9dcc0ad123453adc4bd36c607e88f838066d96a9353"

func TestASCII(t *testing.T) {
	a := NewASCII([]byte("key"), "test")
	p := randBytes(5000)
	w := a.NewEncoder(0.3).Append(nil, p)
	for _, c := range w {
		if c != '\n' && (c < 0x20 || c > 0x7E) {
			t.Fatalf("non-printable byte %#x", c)
		}
	}
	got := decodeASCII(t, a.NewDecoder(), w, len(p))
	if !bytes.Equal(got, p) {
		t.Fatal("ASCII round trip mismatch")
	}
	if _, _, err := a.NewDecoder().Decode(make([]byte, 1), []byte{0x80}); err != ErrASCII {
		t.Fatal("accepted non-ASCII byte")
	}
}

func decodeASCII(t *testing.T, d *ASCIIDecoder, w []byte, n int) []byte {
	out := make([]byte, n)
	got := 0
	for len(w) > 0 { // feed in uneven pieces
		k := min(len(w), 1+rand.IntN(17))
		m, used, err := d.Decode(out[got:], w[:k])
		if err != nil {
			t.Fatal(err)
		}
		got += m
		w = w[used:]
	}
	return out[:got]
}

func TestPacked(t *testing.T) {
	for _, rate := range []float64{0, 0.2, 1} {
		k := Keys{[]byte("up"), []byte("down")}
		e, d := NewPackedEncoder(k, Down, rate), NewPackedDecoder(k, Down)
		var wire, want, got []byte
		for total := 0; total < 3*EpochSymbols; { // cross several epochs
			p := randBytes(rand.IntN(3000))
			want = append(want, p...)
			n := len(wire)
			wire = e.Append(wire, p)
			if (len(wire)-n)%5 != 0 {
				t.Fatal("write not group aligned")
			}
			total += len(p)
		}
		for w := wire; len(w) > 0; { // in place, uneven whole-group pieces
			k := min(len(w), 5*(1+rand.IntN(9)))
			buf := append([]byte(nil), w[:k]...)
			got = append(got, buf[:d.Decode(buf, buf)]...)
			w = w[k:]
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("rate %v: round trip mismatch", rate)
		}
		ratio := float64(len(wire)) / float64(len(want)) / 1.25
		if ratio < 1+rate || ratio > 1+rate+0.01 {
			t.Fatalf("rate %v: expansion %v", rate, ratio)
		}
	}
}

// TestTemplatePairs: the two directions of a session draw the same
// sequence of template pairs and never use the same template at once.
func TestTemplatePairs(t *testing.T) {
	k := Keys{[]byte("up"), []byte("down")}
	up, down := k.templates(Up, "x"), Keys{Up: k.Up}.templates(Down, "x")
	seen := make(map[int]bool)
	for range 10000 {
		u, d := up.next(), down.next()
		if u == d {
			t.Fatal("directions share a template")
		}
		seen[u], seen[d] = true, true
	}
	if len(seen) != len(Templates) {
		t.Fatal("templates not all drawn:", len(seen))
	}
}

func TestDatagram(t *testing.T) {
	for _, rate := range []float64{0, 0.2, 1} {
		d := NewDatagrams(Keys{[]byte("up"), []byte("down")}, Down)
		e := d.NewEncoder(rate)
		data, syms := 0, 0
		for range 2000 {
			p := randBytes(rand.IntN(1500))
			w := e.Append(nil, p)
			n, err := d.Decode(w, w) // in place
			if err != nil || !bytes.Equal(w[:n], p) {
				t.Fatalf("rate %v: round trip mismatch", rate)
			}
			data, syms = data+len(p), syms+len(w)/5*4
		}
		// Padding beyond the rate is only what alignment forces.
		if pads := float64(syms-2000-data) / float64(data); pads < rate || pads > rate+0.01 {
			t.Fatalf("rate %v: padding %v", rate, pads)
		}
	}
}

func randBytes(n int) []byte {
	p := make([]byte, n)
	for i := range p {
		p[i] = byte(rand.Uint32())
	}
	return p
}

func BenchmarkPackedEncode(b *testing.B) {
	for _, rate := range []float64{0, 0.2} {
		b.Run(rateName(rate), func(b *testing.B) {
			e, p := NewPackedEncoder(Keys{Up: []byte("k")}, Up, rate), randBytes(16<<10)
			buf := make([]byte, 0, 64<<10)
			b.SetBytes(int64(len(p)))
			for b.Loop() {
				buf = e.Append(buf[:0], p)
			}
		})
	}
}

func BenchmarkPackedDecode(b *testing.B) {
	p := randBytes(16 << 10)
	w := NewPackedEncoder(Keys{Up: []byte("k")}, Up, 0).Append(nil, p)
	d, buf := NewPackedDecoder(Keys{Up: []byte("k")}, Up), make([]byte, len(w))
	b.SetBytes(int64(len(p)))
	for b.Loop() {
		copy(buf, w)
		d.Decode(buf, buf)
	}
}

func rateName(r float64) string {
	if r == 0 {
		return "nopad"
	}
	return "pad"
}
