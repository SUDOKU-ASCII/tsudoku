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

// Per-template tables shared by all codecs, so that a new epoch costs a
// few hundred table reads rather than recomputing projections.
var (
	projected [32][288]uint16  // grid index -> symbol, before the mask
	nonGrid   [32][736]uint16  // symbols no grid projects to, before the mask
	gridOf    [32][1024]uint16 // symbol before the mask -> grid index, or 288
)

func init() {
	for t := range Templates {
		for w := range gridOf[t] {
			gridOf[t][w] = 288
		}
		for g := range Grids {
			w := project(&Grids[g], &Templates[t])
			projected[t][g] = w
			gridOf[t][w] = uint16(g)
		}
		n := 0
		for w, g := range gridOf[t] {
			if g == 288 {
				nonGrid[t][n] = uint16(w)
				n++
			}
		}
	}
}

// epochs yields the per-direction mapping and epoch parameters.
type epochs struct {
	grid [288]uint16 // byte -> grid index; the last 32 grids carry no byte
	s    *Stream
}

func newEpochs(key []byte) epochs {
	e := epochs{s: NewStream(key, "tsudoku packed")}
	for i, g := range e.s.Perm(288) {
		e.grid[i] = uint16(g)
	}
	return e
}

// next returns the template index and mask of the next epoch.
func (e *epochs) next() (int, uint16) {
	t := e.s.Intn(len(Templates))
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

// NewPackedEncoder returns an encoder that adds paddingRate pads per data
// symbol on average; the rate is clamped to [0, 1].
func NewPackedEncoder(key []byte, paddingRate float64) *PackedEncoder {
	e := &PackedEncoder{ep: newEpochs(key)}
	var x uint64
	e.r, x = newRNG().next()
	e.pd = newPadder(paddingRate, x)
	e.rotate()
	return e
}

func (e *PackedEncoder) rotate() {
	t, mask := e.ep.next()
	p := &projected[t]
	for b, g := range e.ep.grid[:256] {
		e.enc[b] = p[g] ^ mask
	}
	if e.pd.rate > 0 {
		for i, w := range &nonGrid[t] {
			e.pool[i] = w ^ mask
		}
		for i, g := range e.ep.grid[256:] {
			e.pool[736+i] = p[g] ^ mask
		}
	}
	e.left = EpochSymbols
}

// chunk is how many symbols Append stages before packing them into groups.
const chunk = 256

// Append encodes p after dst. The output always ends on a whole group, so
// every call is self-contained on the wire.
func (e *PackedEncoder) Append(dst, p []byte) []byte {
	// Pads due in a call are at most rate x len(p) + 3 (credit carried in
	// plus the -1 floor), and alignment adds at most 3; 8 spare bytes let
	// each group be stored with one 64-bit write.
	syms := len(p) + int(int64(len(p))*e.pd.rate>>16) + 6
	w := len(dst)
	dst = slices.Grow(dst, (syms+3)/4*5+8)
	buf := dst[:cap(dst)]
	pd, r, i := e.pd, e.r, 0
	if pd.rate == 0 { // no padding: whole groups straight from p
		left := e.left
		for ; len(p)-i >= 4; i += 4 {
			q := p[i : i+4]
			binary.LittleEndian.PutUint64(buf[w:], uint64(e.enc[q[0]])|uint64(e.enc[q[1]])<<10|
				uint64(e.enc[q[2]])<<20|uint64(e.enc[q[3]])<<30)
			w += 5
			if left -= 4; left == 0 {
				e.rotate()
				left = EpochSymbols
			}
		}
		e.left = left
	}
	var sym [chunk]uint16
	for i < len(p) {
		// A pass fills at most limit symbols, so that neither chunk nor
		// epoch boundaries are crossed. Pads go first, each where it falls
		// due among the next n data bytes, noting how many precede each.
		limit, q := min(chunk, e.left), p[i:]
		var before [chunk]uint8
		n, m, at := 0, 0, 0 // data bytes and pads in the pass; data passed
		for {
			n = min(len(q), limit-m)
			k := at + min(pd.gap(), n-at)
			if k >= n && !(n == len(q) && (n+m)%4 != 0) {
				break // no pad due within the pass, and none needed to align
			}
			pd, at = pd.passed(k-at), k
			var x uint64
			r, x = r.next()
			pd = pd.spent(x)
			// k+m < limit <= chunk: the masks only drop bounds checks.
			sym[(k+m)&(chunk-1)] = e.pool[(x&0xffffffff)*768>>32]
			before[k&(chunk-1)]++
			m++
		}
		pd = pd.passed(n - at)
		// Then the data, each byte shifted past the pads before it.
		shift := 0
		for j, b := range q[:n] {
			shift += int(before[j&(chunk-1)])
			sym[(j+shift)&(chunk-1)] = e.enc[b]
		}
		i += n
		for j := 0; j < n+m; j += 4 {
			t := sym[j : j+4]
			binary.LittleEndian.PutUint64(buf[w:], uint64(t[0])|uint64(t[1])<<10|
				uint64(t[2])<<20|uint64(t[3])<<30)
			w += 5
		}
		if e.left -= n + m; e.left == 0 {
			e.rotate()
		}
	}
	e.pd, e.r = pd, r
	return dst[:w]
}

// PackedDecoder decodes one direction. It is not safe for concurrent use.
type PackedDecoder struct {
	ep   epochs
	dec  [1024]int16 // wire symbol -> byte, or -1 for padding
	left int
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
	p := &projected[t]
	for b, g := range d.ep.grid[:256] {
		d.dec[p[g]^mask] = int16(b)
	}
	d.left = EpochSymbols
}

// Decode decodes the whole groups of src (len(src) must be a multiple of 5)
// into dst and returns the number of bytes written. dst may be src itself:
// output never overtakes input, so decoding in place needs no extra buffer.
func (d *PackedDecoder) Decode(dst, src []byte) int {
	dec, left, j := &d.dec, d.left, 0
	for ; len(src) >= 5; src = src[5:] {
		x := uint64(src[0]) | uint64(src[1])<<8 | uint64(src[2])<<16 |
			uint64(src[3])<<24 | uint64(src[4])<<32
		o := dst[j : j+4 : j+4]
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
