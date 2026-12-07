package sudoku

import (
	"encoding/binary"
	"errors"
	"slices"
)

// Datagram codec (native UDP). A datagram is whole groups of packed symbols
// in the direction's Layout, and decodes on its own, whatever was lost or
// reordered before it. Its first symbol is the selector: a plaintext byte s
// under the direction's base template, which picks template s of a
// 256-entry table drawn after it for the rest of the datagram. Like the
// packed codec's epochs, the base and each table entry are drawn in pairs,
// so the two directions differ in each. Padding is placed as in the packed
// codec and ends every datagram on a whole group.

var errDatagram = errors.New("sudoku: bad datagram")

// Datagrams holds the tables of one direction. It is immutable, so safe
// for concurrent use.
type Datagrams struct {
	grid   [288]uint16 // byte -> grid index; the last 32 grids carry no byte
	byteOf [289]int16  // grid index -> byte, or -1; 288 stands for no grid
	base   int         // template of the selector
	sel    [256]int    // selector -> template of the rest
	layout Layout
}

// NewDatagrams returns the tables of direction d in layout l.
func NewDatagrams(k Keys, d Dir, l Layout) *Datagrams {
	dg := &Datagrams{grid: k.mapping(d, "tsudoku datagram"), layout: l}
	for i := range dg.byteOf {
		dg.byteOf[i] = -1
	}
	for b, g := range dg.grid[:256] {
		dg.byteOf[g] = int16(b)
	}
	ts := k.templates(d, "tsudoku datagram")
	dg.base = ts.next()
	for i := range dg.sel {
		dg.sel[i] = ts.next()
	}
	return dg
}

// DatagramEncoder encodes datagrams of one direction. It is not safe for
// concurrent use.
type DatagramEncoder struct {
	d  *Datagrams
	r  rng
	pd padder
}

// NewEncoder returns an encoder that adds paddingRate pads per data symbol
// on average; the rate is clamped to [0, 1].
func (d *Datagrams) NewEncoder(paddingRate float64) *DatagramEncoder {
	e := &DatagramEncoder{d: d}
	var x uint64
	e.r, x = newRNG().next()
	e.pd = newPadder(paddingRate, x)
	return e
}

// Append encodes p as one datagram after dst.
func (e *DatagramEncoder) Append(dst, p []byte) []byte {
	d, r, pd, l := e.d, e.r, e.pd, e.d.layout // in locals, so that they stay in registers
	var x uint64
	r, x = r.next()
	t := d.sel[byte(x)]
	proj, grid, pads := l.symbols(t), &d.grid, l.nonGrid(t)
	// Symbols are the selector, the data, the pads due (at most rate x
	// len(p) + 3) and those that align (at most 3); 8 spare bytes let each
	// group be stored with one 64-bit write.
	n := 7 + len(p) + int(int64(len(p))*pd.rate>>16)
	w := len(dst)
	dst = slices.Grow(dst, (n+3)/4*5+8)
	buf := dst[:cap(dst)]
	acc, m := uint64(l.symbols(d.base)[grid[byte(x)]]), 1 // the open group, and its symbols
	for {
		// The data up to the next pad: into the open group, then whole
		// groups, then the rest into a new open group.
		k := min(pd.gap(), len(p))
		pd = pd.passed(k)
		q := p[:k]
		p = p[k:]
		for ; m != 0 && len(q) > 0; q = q[1:] {
			acc |= uint64(proj[grid[q[0]]]) << (10 * m)
			if m++; m == 4 {
				binary.LittleEndian.PutUint64(buf[w:], l.word(acc))
				w += 5
				acc, m = 0, 0
			}
		}
		for ; len(q) >= 4; q = q[4:] {
			binary.LittleEndian.PutUint64(buf[w:], l.word(uint64(proj[grid[q[0]]])|uint64(proj[grid[q[1]]])<<10|
				uint64(proj[grid[q[2]]])<<20|uint64(proj[grid[q[3]]])<<30))
			w += 5
		}
		for _, b := range q {
			acc |= uint64(proj[grid[b]]) << (10 * m)
			m++
		}
		if len(p) == 0 && m == 0 {
			break
		}
		// A pad, due or to end on a whole group.
		r, x = r.next()
		pd = pd.spent(x)
		var s uint16
		if i := int((x & 0xffffffff) * uint64(len(pads)+32) >> 32); i < len(pads) {
			s = pads[i]
		} else {
			s = proj[grid[256+i-len(pads)]]
		}
		acc |= uint64(s) << (10 * m)
		if m++; m == 4 {
			binary.LittleEndian.PutUint64(buf[w:], l.word(acc))
			w += 5
			acc, m = 0, 0
		}
	}
	e.r, e.pd = r, pd
	return dst[:w]
}

// Decode decodes datagram src into dst and returns the number of bytes
// written. dst needs room for len(src)/5*4 - 1 bytes and may be src itself:
// output never overtakes input.
func (d *Datagrams) Decode(dst, src []byte) (int, error) {
	if len(src) == 0 || len(src)%5 != 0 {
		return 0, errDatagram
	}
	l, x, ok := d.layout, uint64(0), true
	if l == Dense {
		x = le40(src)
	} else {
		x, ok = ranks(src)
	}
	sel := d.byteOf[l.grids(d.base)[x&1023]]
	if !ok || sel < 0 {
		return 0, errDatagram
	}
	tab, byteOf := l.grids(d.sel[sel]), &d.byteOf
	// As in PackedDecoder.Decode, padding decodes to -1: write anyway,
	// advance only on data. The first group goes on past the selector.
	j := 0
	for range 3 {
		x >>= 10
		v := byteOf[tab[x&1023]]
		dst[j] = byte(v)
		j += 1 + int(v>>15)
	}
	for src = src[5:]; len(src) >= 5; src = src[5:] {
		if l == Dense {
			x = le40(src)
		} else if x, ok = ranks(src); !ok {
			return 0, errDatagram
		}
		o := dst[j : j+4 : j+4]
		v := byteOf[tab[x&1023]]
		o[0] = byte(v)
		n := 1 + int(v>>15)
		v = byteOf[tab[x>>10&1023]]
		o[n&3] = byte(v)
		n += 1 + int(v>>15)
		v = byteOf[tab[x>>20&1023]]
		o[n&3] = byte(v)
		n += 1 + int(v>>15)
		v = byteOf[tab[x>>30&1023]]
		o[n&3] = byte(v)
		j += n + 1 + int(v>>15)
	}
	return j, nil
}
