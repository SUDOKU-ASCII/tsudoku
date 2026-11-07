package sudoku

import (
	"encoding/binary"
	"slices"
)

// Packed codec (data plane, 1.25x). The stream is a sequence of 10-bit
// symbols, four per 5-byte group (symbol k of a group occupies bits
// 10k..10k+9 of the group read as a little-endian 40-bit integer).
//
// Plaintext byte b maps to grid Grids[perm[b]] (perm keyed per direction).
// Within an epoch of EpochSymbols symbols the symbol for b is
//
//	sum(grid[T[i]] << 2i, i = 0..4) XOR mask
//
// where T is one of the 32 universal templates (five cells whose values
// tell all 288 grids apart) and mask is a 10-bit value; both are drawn per
// epoch from the direction's Stream. The 768 symbols that no plaintext
// byte maps to are padding: decoders skip them, which also lets encoders
// end every write on a whole group.

// EpochSymbols is the number of symbols, padding included, per epoch.
const EpochSymbols = 1 << 14

// Templates lists the 32 universal 5-cell templates in lexicographic order.
var Templates = universalTemplates()

func universalTemplates() (ts [][5]uint8) {
	var c [5]uint8
	var pick func(k int, from uint8)
	pick = func(k int, from uint8) {
		if k == 5 {
			var seen [1024]bool
			n := 0
			for i := range Grids {
				w := project(&Grids[i], &c)
				if !seen[w] {
					seen[w] = true
					n++
				}
			}
			if n == len(Grids) {
				ts = append(ts, c)
			}
			return
		}
		for x := from; x < 16; x++ {
			c[k] = x
			pick(k+1, x+1)
		}
	}
	pick(0, 0)
	return ts
}

func project(g *Grid, t *[5]uint8) uint16 {
	return uint16(g[t[0]]) | uint16(g[t[1]])<<2 | uint16(g[t[2]])<<4 |
		uint16(g[t[3]])<<6 | uint16(g[t[4]])<<8
}

// epochs yields the per-direction mapping and epoch parameters.
type epochs struct {
	grid [256]uint16 // byte -> grid index
	s    *Stream
}

func newEpochs(key []byte) epochs {
	e := epochs{s: NewStream(key, "tsudoku packed")}
	for b, g := range e.s.Perm(288)[:256] {
		e.grid[b] = uint16(g)
	}
	return e
}

// next returns the template and mask of the next epoch.
func (e *epochs) next() (*[5]uint8, uint16) {
	t := &Templates[e.s.Intn(len(Templates))]
	return t, uint16(e.s.Intn(1024))
}

// PackedEncoder encodes one direction. It is not safe for concurrent use.
type PackedEncoder struct {
	ep   epochs
	enc  [256]uint16 // byte -> wire symbol
	pool [768]uint16 // padding symbols
	left int         // symbols left in the epoch
	r    rng
	pd   padder
}

func NewPackedEncoder(key []byte, paddingRate float64) *PackedEncoder {
	e := &PackedEncoder{ep: newEpochs(key), r: newRNG()}
	e.pd = newPadder(paddingRate, &e.r)
	e.rotate()
	return e
}

func (e *PackedEncoder) rotate() {
	t, mask := e.ep.next()
	var data [1024]bool
	for b, g := range e.ep.grid {
		w := project(&Grids[g], t) ^ mask
		e.enc[b] = w
		data[w] = true
	}
	n := 0
	for w, d := range data {
		if !d {
			e.pool[n] = uint16(w)
			n++
		}
	}
	e.left = EpochSymbols
}

// chunk is how many symbols Append stages before packing them into groups.
const chunk = 256

// Append encodes p after dst. The output always ends on a whole group, so
// every call is self-contained on the wire.
func (e *PackedEncoder) Append(dst, p []byte) []byte {
	// Pads never exceed rate x len(p) + 1, plus 3 to align the last group;
	// 8 spare bytes let each group be stored with one 64-bit write.
	syms := len(p) + int(int64(len(p))*e.pd.rate>>16) + 4
	n := len(dst)
	dst = slices.Grow(dst, (syms+3)/4*5+8)
	buf := dst[:cap(dst)]
	var sym [chunk + 8]uint16
	pd, r, i := e.pd, e.r, 0
	if pd.rate == 0 { // no padding: whole groups straight from p
		left := e.left
		for ; len(p)-i >= 4; i += 4 {
			q := p[i : i+4]
			binary.LittleEndian.PutUint64(buf[n:], uint64(e.enc[q[0]])|uint64(e.enc[q[1]])<<10|
				uint64(e.enc[q[2]])<<20|uint64(e.enc[q[3]])<<30)
			n += 5
			if left -= 4; left == 0 {
				e.rotate()
				left = EpochSymbols
			}
		}
		e.left = left
	}
	for i < len(p) {
		// Stage symbols: runs of data, each followed by the pad that falls
		// due after it. Neither chunk nor epoch boundaries are crossed.
		limit, s := min(chunk, e.left), 0
		for {
			run := min(len(p)-i, limit-s)
			if pd.rate > 0 {
				run = min(run, int(max(pd.next-pd.credit+pd.rate-1, 0)/pd.rate))
			}
			if run <= 8 && len(p)-i >= 8 { // copy 8 without branching, keep run
				q, t := p[i:i+8], sym[s:s+8]
				t[0], t[1], t[2], t[3] = e.enc[q[0]], e.enc[q[1]], e.enc[q[2]], e.enc[q[3]]
				t[4], t[5], t[6], t[7] = e.enc[q[4]], e.enc[q[5]], e.enc[q[6]], e.enc[q[7]]
			} else {
				for j, b := range p[i : i+run] {
					sym[s+j] = e.enc[b]
				}
			}
			i, s = i+run, s+run
			pd.credit += int64(run) * pd.rate
			if s == limit || i == len(p) && s%4 == 0 {
				break
			}
			pd.spend(&r) // the due pad, or alignment once p is used up
			sym[s] = e.pool[(r.next()&0xffffffff)*768>>32]
			s++
		}
		for j := 0; j < s; j += 4 {
			t := sym[j : j+4]
			binary.LittleEndian.PutUint64(buf[n:], uint64(t[0])|uint64(t[1])<<10|
				uint64(t[2])<<20|uint64(t[3])<<30)
			n += 5
		}
		if e.left -= s; e.left == 0 {
			e.rotate()
		}
	}
	e.pd, e.r = pd, r
	return dst[:n]
}

// PackedDecoder decodes one direction. It is not safe for concurrent use.
type PackedDecoder struct {
	ep   epochs
	dec  [1024]int16 // wire symbol -> byte, or -1 for padding
	left int
	part [5]byte // partial group carried between calls
	have int
}

func NewPackedDecoder(key []byte) *PackedDecoder {
	d := &PackedDecoder{ep: newEpochs(key)}
	d.rotate()
	return d
}

func (d *PackedDecoder) rotate() {
	t, mask := d.ep.next()
	for i := range d.dec {
		d.dec[i] = -1
	}
	for b, g := range d.ep.grid {
		d.dec[project(&Grids[g], t)^mask] = int16(b)
	}
	d.left = EpochSymbols
}

// Append decodes src after dst. Any trailing partial group is kept for the
// next call.
func (d *PackedDecoder) Append(dst, src []byte) []byte {
	dst = slices.Grow(dst, (d.have+len(src))/5*4)
	if d.have > 0 {
		c := copy(d.part[d.have:], src)
		if d.have += c; d.have < 5 {
			return dst
		}
		src = src[c:]
		d.have = 0
		dst = dst[:len(dst)+d.decode(dst[len(dst):cap(dst)], d.part[:])]
	}
	whole := len(src) / 5 * 5
	dst = dst[:len(dst)+d.decode(dst[len(dst):cap(dst)], src[:whole])]
	d.have = copy(d.part[:], src[whole:])
	return dst
}

// decode decodes whole groups from src into out and returns the bytes
// written; out has room for four bytes per group.
func (d *PackedDecoder) decode(out, src []byte) int {
	dec, left, j := &d.dec, d.left, 0
	for ; len(src) >= 5; src = src[5:] {
		x := uint64(src[0]) | uint64(src[1])<<8 | uint64(src[2])<<16 |
			uint64(src[3])<<24 | uint64(src[4])<<32
		o := out[j : j+4 : j+4]
		// Padding decodes to -1: write anyway, advance only on data.
		v := dec[x&1023]
		o[0] = byte(v)
		n := 1 + int(v>>15)
		v = dec[x>>10&1023]
		o[n&3] = byte(v)
		n += 1 + int(v>>15)
		v = dec[x>>20&1023]
		o[n&3] = byte(v)
		n += 1 + int(v>>15)
		v = dec[x>>30&1023]
		o[n&3] = byte(v)
		j += n + 1 + int(v>>15)
		if left -= 4; left == 0 {
			d.rotate()
			left = EpochSymbols
		}
	}
	d.left = left
	return j
}
