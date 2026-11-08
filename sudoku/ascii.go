package sudoku

import (
	"errors"
	"math/bits"
)

// ASCII codec (handshake only). A plaintext byte b maps to grid
// Grids[perm[b]], where perm is a keyed permutation of the 288 grids, and is
// sent as four hints that single out that grid among all 288, in random
// order. A hint for value v at cell p is the byte 0x40|v<<4|p, except that
// 0x7F is sent as '\n'. Padding bytes come from 0x20..0x3F and may precede
// any hint. Every byte on the wire is therefore printable ASCII or '\n'.

var ErrASCII = errors.New("sudoku: malformed ASCII stream")

const (
	hintBase = 0x40
	padBase  = 0x20
)

func hintByte(cell, v uint8) byte {
	if b := hintBase | v<<4 | cell; b != 0x7F {
		return b
	}
	return '\n'
}

type gridSet [5]uint64 // bit g set for grid index g

var (
	// hintGrids[cell<<2|v] is the set of grids with value v at cell.
	hintGrids [64]gridSet
	// puzzles[puzzleStart[g]:puzzleStart[g+1]] are the hint quadruples
	// (one hint per byte, ascending cell) that identify grid g uniquely.
	puzzles     []uint32
	puzzleStart [289]uint32
)

// puzzleCount is len(puzzles), so that init allocates them once.
const puzzleCount = 25728

func init() {
	for g, grid := range Grids {
		for c, v := range grid {
			hintGrids[c<<2|int(v)][g>>6] |= 1 << (g & 63)
		}
	}
	// Renaming the values of a grid gives a grid, and keeps the cells any
	// two grids agree on: the cells that tell a grid apart are those of its
	// class up to renaming. So 12 classes are searched rather than 288
	// grids, each keyed by its grid renamed to begin 0, 1, 2, 3.
	quads := make(map[Grid][]uint16, 12)
	puzzles = make([]uint32, 0, puzzleCount)
	for g, grid := range Grids {
		var name [4]uint8
		for i, v := range grid[:4] {
			name[v] = uint8(i)
		}
		var key Grid
		for c, v := range grid {
			key[c] = name[v]
		}
		qs, ok := quads[key]
		if !ok {
			qs = quadsOf(&grid)
			quads[key] = qs
		}
		puzzleStart[g] = uint32(len(puzzles))
		for _, q := range qs {
			var p uint32
			for i := range 4 {
				c := uint8(q >> (4 * i) & 15)
				p |= uint32(hintByte(c, grid[c])) << (8 * i)
			}
			puzzles = append(puzzles, p)
		}
	}
	puzzleStart[288] = uint32(len(puzzles))
}

// quadsOf returns the cells a < b < c < d, as a | b<<4 | c<<8 | d<<12 in
// ascending order, whose values tell grid apart from every other grid.
func quadsOf(grid *Grid) (qs []uint16) {
	for a := uint8(0); a < 16; a++ {
		for b := a + 1; b < 16; b++ {
			for c := b + 1; c < 16; c++ {
				for d := c + 1; d < 16; d++ {
					s := hintGrids[a<<2|grid[a]]
					for _, x := range [3]uint8{b, c, d} {
						s = s.and(&hintGrids[x<<2|grid[x]])
					}
					if s.count() == 1 {
						qs = append(qs, uint16(a)|uint16(b)<<4|uint16(c)<<8|uint16(d)<<12)
					}
				}
			}
		}
	}
	return qs
}

func (s gridSet) and(t *gridSet) gridSet {
	for i := range s {
		s[i] &= t[i]
	}
	return s
}

func (s *gridSet) count() int {
	n := 0
	for _, w := range s {
		n += bits.OnesCount64(w)
	}
	return n
}

// ASCII holds one keyed byte<->grid mapping; it is immutable and may be
// shared by any number of encoders and decoders.
type ASCII struct {
	grid   [256]uint16 // byte -> grid index
	byteOf [288]int16  // grid index -> byte, or -1
}

// NewASCII derives the mapping from key; label separates independent
// mappings under one key, such as the two directions.
func NewASCII(key []byte, label string) *ASCII {
	a := new(ASCII)
	for i := range a.byteOf {
		a.byteOf[i] = -1
	}
	for b, g := range NewStream(key, label).Perm(288)[:256] {
		a.grid[b] = uint16(g)
		a.byteOf[g] = int16(b)
	}
	return a
}

// ASCIIEncoder appends encoded bytes with padding at a fixed ratio to hints.
type ASCIIEncoder struct {
	a   *ASCII
	r   rng
	pad padder
}

func (a *ASCII) NewEncoder(paddingRate float64) *ASCIIEncoder {
	e := &ASCIIEncoder{a: a}
	var x uint64
	e.r, x = newRNG().next()
	e.pad = newPadder(paddingRate, x)
	return e
}

func (e *ASCIIEncoder) Append(dst, p []byte) []byte {
	for _, b := range p {
		g := e.a.grid[b]
		var x uint64
		e.r, x = e.r.next()
		lo, hi := puzzleStart[g], puzzleStart[g+1]
		q := puzzles[lo+uint32(below(x, int(hi-lo)))]
		h := [4]byte{byte(q), byte(q >> 8), byte(q >> 16), byte(q >> 24)}
		for i := 3; i > 0; i-- { // shuffle hints with spare bits of x
			j := int(x&0xff) % (i + 1)
			x >>= 8
			h[i], h[j] = h[j], h[i]
		}
		for _, c := range h {
			for e.pad.gap() == 0 {
				var x uint64
				e.r, x = e.r.next()
				e.pad = e.pad.spent(x)
				dst = append(dst, padBase+byte(x&31))
			}
			e.pad = e.pad.passed(1)
			dst = append(dst, c)
		}
	}
	return dst
}

// ASCIIDecoder is the streaming inverse of ASCIIEncoder.
type ASCIIDecoder struct {
	a    *ASCII
	set  gridSet
	hint int
}

func (a *ASCII) NewDecoder() *ASCIIDecoder { return &ASCIIDecoder{a: a} }

// Decode decodes from src into dst until dst is full or src is used up and
// returns the bytes written and consumed. Bytes past the last one consumed
// belong to whatever follows the ASCII stream.
func (d *ASCIIDecoder) Decode(dst, src []byte) (n, used int, err error) {
	for used < len(src) && n < len(dst) {
		c := src[used]
		used++
		switch {
		case c == '\n':
			c = 0x7F
		case c >= padBase && c < hintBase:
			continue
		case c < hintBase || c > 0x7F:
			return n, used, ErrASCII
		}
		h := &hintGrids[(c&0xF)<<2|(c>>4&3)]
		if d.hint == 0 {
			d.set = *h
		} else {
			d.set = d.set.and(h)
		}
		if d.hint++; d.hint < 4 {
			continue
		}
		d.hint = 0
		g := -1
		for i, w := range d.set {
			if w != 0 {
				if g >= 0 || w&(w-1) != 0 {
					return n, used, ErrASCII
				}
				g = i<<6 | bits.TrailingZeros64(w)
			}
		}
		if g < 0 || d.a.byteOf[g] < 0 {
			return n, used, ErrASCII
		}
		dst[n] = byte(d.a.byteOf[g])
		n++
	}
	return n, used, nil
}
