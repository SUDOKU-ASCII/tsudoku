package sudoku

import "errors"

// Datagram codec (native UDP). A datagram is whole groups of packed symbols
// and decodes on its own, whatever was lost or reordered before it. Its
// first symbol is the selector: a plaintext byte s under the direction's
// base epoch, which picks epoch s of a 256-entry table drawn after it for
// the rest of the datagram. Padding is placed as in the packed codec and
// ends every datagram on a whole group.

var errDatagram = errors.New("sudoku: bad datagram")

type epoch struct {
	t    int
	mask uint16
}

// Datagrams holds the tables of one direction. It is immutable, so safe
// for concurrent use.
type Datagrams struct {
	grid   [288]uint16 // byte -> grid index; the last 32 grids carry no byte
	byteOf [289]int16  // grid index -> byte, or -1; 288 stands for no grid
	base   epoch
	sel    [256]epoch
}

func NewDatagrams(key []byte) *Datagrams {
	d := &Datagrams{}
	s := NewStream(key, "tsudoku datagram")
	for i := range d.byteOf {
		d.byteOf[i] = -1
	}
	for b, g := range s.Perm(288) {
		d.grid[b] = uint16(g)
		if b < 256 {
			d.byteOf[g] = int16(b)
		}
	}
	d.base = epoch{s.Intn(len(Templates)), uint16(s.Intn(1024))}
	for i := range d.sel {
		d.sel[i] = epoch{s.Intn(len(Templates)), uint16(s.Intn(1024))}
	}
	return d
}

// symbol returns the wire symbol of grid g in epoch e.
func (e epoch) symbol(g uint16) uint16 { return projected[e.t][g] ^ e.mask }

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
	d, r, pd := e.d, e.r, e.pd
	var acc uint64 // the open group
	n := 0         // symbols in it
	put := func(w uint16) {
		acc |= uint64(w) << (10 * n)
		if n++; n == 4 {
			dst = append(dst, byte(acc), byte(acc>>8), byte(acc>>16), byte(acc>>24), byte(acc>>32))
			acc, n = 0, 0
		}
	}
	var x uint64
	r, x = r.next()
	ep := d.sel[byte(x)]
	put(d.base.symbol(d.grid[byte(x)]))
	pad := func() {
		r, x = r.next()
		pd = pd.spent(x)
		if i := (x & 0xffffffff) * 768 >> 32; i < 736 {
			put(nonGrid[ep.t][i] ^ ep.mask)
		} else {
			put(ep.symbol(d.grid[256+i-736]))
		}
	}
	for _, b := range p {
		for pd.gap() == 0 {
			pad()
		}
		pd = pd.passed(1)
		put(ep.symbol(d.grid[b]))
	}
	for n != 0 {
		pad()
	}
	e.r, e.pd = r, pd
	return dst
}

// Decode decodes datagram src into dst and returns the number of bytes
// written. dst needs room for len(src)/5*4 - 1 bytes and may be src itself.
func (d *Datagrams) Decode(dst, src []byte) (int, error) {
	if len(src) == 0 || len(src)%5 != 0 {
		return 0, errDatagram
	}
	sel := d.byteOf[gridOf[d.base.t][(uint16(src[0])|uint16(src[1]&3)<<8)^d.base.mask]]
	if sel < 0 {
		return 0, errDatagram
	}
	ep := d.sel[sel]
	tab := &gridOf[ep.t]
	j, k := 0, 1 // bytes written; symbol within the group, past the selector
	for ; len(src) > 0; src = src[5:] {
		x := uint64(src[0]) | uint64(src[1])<<8 | uint64(src[2])<<16 |
			uint64(src[3])<<24 | uint64(src[4])<<32
		for ; k < 4; k++ {
			if b := d.byteOf[tab[uint16(x>>(10*k))&1023^ep.mask]]; b >= 0 {
				dst[j] = byte(b)
				j++
			}
		}
		k = 0
	}
	return j, nil
}
