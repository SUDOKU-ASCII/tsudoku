package sudoku

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"math/bits"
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
	for range 100 {
		p := randBytes(1 + rand.IntN(200))
		for _, l := range []Layout{Dense, LowEntropy} {
			w := a.NewEncoder(l, 0.3).Append(nil, p)
			if LayoutOf(w[0]) != l {
				t.Fatalf("layout %d: first byte %#x", l, w[0])
			}
			for _, c := range w {
				if l == Dense && c != '\n' && (c < 0x20 || c > 0x7E) ||
					l == LowEntropy && c&0x90 != 0 && c&0xF8 != 0x10 && c&0xF8 != 0x80 {
					t.Fatalf("layout %d: byte %#x", l, c)
				}
			}
			got := decodeASCII(t, a.NewDecoder(l), w, len(p))
			if !bytes.Equal(got, p) {
				t.Fatal("ASCII round trip mismatch")
			}
		}
	}
	for l, bad := range [...]byte{Dense: 0x80, LowEntropy: 0x30} {
		if _, _, err := a.NewDecoder(Layout(l)).Decode(make([]byte, 1), []byte{bad}); err != ErrASCII {
			t.Fatalf("layout %d: accepted byte %#x", l, bad)
		}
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
	for _, l := range []Layout{Dense, LowEntropy} {
		for _, rate := range []float64{0, 0.2, 1} {
			k := Keys{[]byte("up"), []byte("down")}
			e, d := NewPackedEncoder(k, Down, l, rate), NewPackedDecoder(k, Down, l)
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
			if l == LowEntropy && !inAlphabet(wire) {
				t.Fatal("byte not in Alphabet")
			}
			for w := wire; len(w) > 0; { // in place, uneven whole-group pieces
				k := min(len(w), 5*(1+rand.IntN(9)))
				buf := append([]byte(nil), w[:k]...)
				n, err := d.Decode(buf, buf)
				if err != nil {
					t.Fatal(err)
				}
				got = append(got, buf[:n]...)
				w = w[k:]
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("layout %d rate %v: round trip mismatch", l, rate)
			}
			ratio := float64(len(wire)) / float64(len(want)) / 1.25
			if ratio < 1+rate || ratio > 1+rate+0.01 {
				t.Fatalf("layout %d rate %v: expansion %v", l, rate, ratio)
			}
		}
	}
}

// TestBlurred checks that AppendBlurred round-trips, crossing chunks and
// epochs, and that it spreads the wire length of a fixed write over the
// whole tail range, 0 to 255 pads.
func TestBlurred(t *testing.T) {
	for _, l := range []Layout{Dense, LowEntropy} {
		for _, rate := range []float64{0, 0.2} {
			k := Keys{[]byte("up"), []byte("down")}
			e, d := NewPackedEncoder(k, Down, l, rate), NewPackedDecoder(k, Down, l)
			var wire, want []byte
			lens := map[int]bool{}
			for range 2000 { // some 3 epochs of tails alone
				p := randBytes(15) // a tsumux ping
				want = append(want, p...)
				n := len(wire)
				wire = e.AppendBlurred(wire, p)
				lens[len(wire)-n] = true
			}
			if len(e.AppendBlurred(nil, nil)) != 0 {
				t.Fatal("empty write padded")
			}
			got := make([]byte, len(wire))
			n, err := d.Decode(got, wire)
			if err != nil || !bytes.Equal(got[:n], want) {
				t.Fatalf("layout %d rate %v: round trip mismatch", l, rate)
			}
			if len(lens) < 60 { // (15 + 0..255 + rate pads) / 4 groups
				t.Fatalf("layout %d rate %v: %d distinct lengths", l, rate, len(lens))
			}
		}
	}
}

// TestBase93 checks the fixed-point digits against division, at both ends
// of [0, 288⁴) and at a stride through it.
func TestBase93(t *testing.T) {
	const top = 288 * 288 * 288 * 288
	check := func(v uint64) {
		g := v/(288*288*288) | v/(288*288)%288<<10 | v/288%288<<20 | v%288<<30
		var want [8]byte
		for i, x := 0, v; i < 5; i++ {
			want[4-i], x = Alphabet[x%93], x/93
		}
		w := binary.LittleEndian.AppendUint64(nil, base93(g))
		if !bytes.Equal(w, want[:]) {
			t.Fatalf("%d: % x, want % x", v, w, want)
		}
		if r0, r1, r2, r3, ok := ranks(number(w)); !ok || r0|r1<<10|r2<<20|r3<<30 != g {
			t.Fatalf("%d does not read back", v)
		}
	}
	for v := uint64(0); v < 1<<16; v++ {
		check(v)
		check(top - 1 - v)
	}
	for v := uint64(1 << 16); v < top; v += 7919 {
		check(v)
	}
}

func inAlphabet(p []byte) bool {
	for _, b := range p {
		if digit[b] == 0xFF {
			return false
		}
	}
	return true
}

// TestLowEntropy pins the alphabet and a group, and checks that bytes off
// the alphabet and numbers past 288⁴ are refused.
func TestLowEntropy(t *testing.T) {
	ones, printable := 0, 0
	for _, b := range Alphabet {
		ones += bits.OnesCount8(b)
		if 0x20 <= b && b < 0x7F {
			printable++
		}
	}
	if ones != 280 || printable != 61 {
		t.Fatalf("alphabet: %d bits set, %d printable", ones, printable)
	}
	// The ranks of "GET " if byte b were grid b, under template 0.
	var g uint64
	for i, b := range []byte("GET ") {
		g |= uint64(rankOf[0][b]) << (10 * i)
	}
	if g != 256|184<<10|36<<20|142<<30 {
		t.Fatalf("ranks %x", g)
	}
	w := binary.LittleEndian.AppendUint64(nil, base93(g))[:5]
	if !bytes.Equal(w, []byte{0x6c, 0x83, 0x4c, 0x05, 0x86}) {
		t.Fatalf("group % x", w)
	}
	if r0, r1, r2, r3, ok := ranks(number(w)); !ok || r0|r1<<10|r2<<20|r3<<30 != g {
		t.Fatal("group does not read back")
	}
	for _, bad := range [][]byte{
		{0x6c, 0x83, 0x4c, 0x05, 0xFF}, // 0xFF is not in Alphabet
		{0x87, 0x86, 0x86, 0x86, 0x86}, // 93⁵ - 1 >= 288⁴
	} {
		if _, _, _, _, ok := ranks(number(bad)); ok {
			t.Fatalf("% x read as a group", bad)
		}
	}
	d := NewPackedDecoder(Keys{[]byte("up"), []byte("down")}, Down, LowEntropy)
	if _, err := d.Decode(w, append(w, 0xFF, 0, 0, 0, 0)); err != ErrGroup {
		t.Fatal("decoded a bad group:", err)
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
	for _, l := range []Layout{Dense, LowEntropy} {
		for _, rate := range []float64{0, 0.2, 1} {
			d := NewDatagrams(Keys{[]byte("up"), []byte("down")}, Down, l)
			e := d.NewEncoder(rate)
			data, syms := 0, 0
			for range 2000 {
				p := randBytes(rand.IntN(1500))
				w := e.Append(nil, p)
				if l == LowEntropy && !inAlphabet(w) {
					t.Fatal("byte not in Alphabet")
				}
				n, err := d.Decode(w, w) // in place
				if err != nil || !bytes.Equal(w[:n], p) {
					t.Fatalf("layout %d rate %v: round trip mismatch", l, rate)
				}
				data, syms = data+len(p), syms+len(w)/5*4
			}
			// Padding beyond the rate is only what alignment forces.
			if pads := float64(syms-2000-data) / float64(data); pads < rate || pads > rate+0.01 {
				t.Fatalf("layout %d rate %v: padding %v", l, rate, pads)
			}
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
