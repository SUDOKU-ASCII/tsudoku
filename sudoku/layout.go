package sudoku

import "encoding/binary"

// A Layout is how the packed and datagram codecs put symbols on the wire,
// four to a 5-byte group.
//
// Dense sends each symbol as it is, the ten bits of its five hints, and
// reads the group as a little-endian 40-bit integer: its bytes look
// random.
//
// LowEntropy sends instead each symbol's rank, the place of its five hints
// among the 288 hint tuples of the template's grids, in ascending order.
// The template being universal, the rank tells the grid as the hints do.
// A group's four ranks make a number below 288⁴, which is below 93⁵: in
// base 93, most significant digit first, each digit d sent as Alphabet[d],
// they fill the same five bytes. The bytes then come from Alphabet alone,
// with about three bits set and two in three printable ASCII, like those of
// the original Sudoku's prefer_entropy layout. Only the 32 spare grids pad
// a LowEntropy stream: the 736 hint tuples of no grid have no rank.
type Layout uint8

const (
	Dense Layout = iota
	LowEntropy
)

// Alphabet holds, in ascending order, the 93 bytes of the LowEntropy
// layout: the hint bytes (0vv0pppp) and padding bytes (0x10..0x17,
// 0x80..0x87) of the original Sudoku's entropy layout, and 0x30..0x3C.
var Alphabet [93]byte

var (
	digit [256]uint8      // byte -> index in Alphabet, or 0xFF
	pairs [93 * 93]uint16 // two digits, high first -> their bytes, little-endian
)

func init() {
	n := 0
	for b := range digit {
		digit[b] = 0xFF
		if b&0x90 == 0 || b&0xF8 == 0x10 || b&0xF8 == 0x80 || 0x30 <= b && b <= 0x3C {
			Alphabet[n], digit[b] = byte(b), uint8(n)
			n++
		}
	}
	for i := range pairs {
		pairs[i] = uint16(Alphabet[i/93]) | uint16(Alphabet[i%93])<<8
	}
}

// Rank tables, filled with the symbol tables of packed.go.
var (
	rankOf [32][288]uint16  // grid index -> rank
	ranked [32][1024]uint16 // rank -> grid index, or 288 past the ranks
)

// symbols returns template t's table of grid index -> symbol.
func (l Layout) symbols(t int) *[288]uint16 {
	if l == Dense {
		return &projected[t]
	}
	return &rankOf[t]
}

// grids returns template t's table of symbol -> grid index, or 288.
func (l Layout) grids(t int) *[1024]uint16 {
	if l == Dense {
		return &gridOf[t]
	}
	return &ranked[t]
}

// nonGrid returns template t's padding symbols other than the spare
// grids'.
func (l Layout) nonGrid(t int) []uint16 {
	if l == Dense {
		return nonGrid[t][:]
	}
	return nil
}

// word returns the five bytes of group g on the wire, little-endian in a
// uint64. The codecs hold a group as its four symbols in 10-bit fields, the
// first sent in the lowest: a Dense group as it is on the wire.
func (l Layout) word(g uint64) uint64 {
	if l == Dense {
		return g
	}
	return base93(g)
}

// le40 reads a Dense group; ranks reads a LowEntropy one.
func le40(b []byte) uint64 {
	return uint64(binary.LittleEndian.Uint32(b)) | uint64(b[4])<<32
}

// base93 writes the ranks of g as five base-93 digits. The number splits at
// 93³ into two digits and three, the low part in 32 bits; pairs writes two
// digits at once. The remainders past the split only drop bounds checks.
func base93(g uint64) uint64 {
	v := (g&1023)*(288*288*288) + (g>>10&1023)*(288*288) + (g>>20&1023)*288 + g>>30
	hi, lo := v/(93*93*93), uint32(v%(93*93*93))
	return uint64(pairs[hi%(93*93)]) | uint64(Alphabet[lo/(93*93)%93])<<16 | uint64(pairs[lo%(93*93)])<<24
}

// ranks reads five base-93 digits back into a group. They are one if every
// byte is in Alphabet and the number is below 288⁴.
func ranks(b []byte) (uint64, bool) {
	b = b[:5]
	d0, d1, d2, d3, d4 := digit[b[0]], digit[b[1]], digit[b[2]], digit[b[3]], digit[b[4]]
	v := (uint64(d0)*93+uint64(d1))*(93*93*93) + uint64((uint32(d2)*93+uint32(d3))*93+uint32(d4))
	r0, low := v/(288*288*288), uint32(v%(288*288*288))
	r1, r23 := low/(288*288), low%(288*288)
	return r0 | uint64(r1)<<10 | uint64(r23/288)<<20 | uint64(r23%288)<<30,
		(d0|d1|d2|d3|d4) < 0x80 && r0 < 288
}
