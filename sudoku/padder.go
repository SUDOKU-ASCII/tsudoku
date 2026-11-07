package sudoku

// padder places padding units between data units so that over any long run
// padding = rate x data, with every placement random: a pad is due once the
// accumulated credit reaches a threshold drawn uniformly from (0, 1], and
// each pad, owed or not, costs one unit of credit. Credit never drops below
// -1 unit, so the ratio is exact whenever forced padding (group alignment)
// stays below the rate, and padding never exceeds what was forced plus the
// rate. Randomness is drawn per pad, not per data unit.
type padder struct {
	rate, credit, next int64 // 16.16 fixed point
}

func newPadder(rate float64, r *rng) padder {
	p := padder{rate: int64(rate*65536 + 0.5)}
	p.spend(r)
	p.credit = 0
	return p
}

// due reports whether a pad must precede the next data unit.
func (p *padder) due() bool { return p.credit >= p.next }

// spend charges one pad and draws the next threshold.
func (p *padder) spend(r *rng) {
	p.credit = max(p.credit-1<<16, -1<<16)
	p.next = 1 + int64(r.next()>>48)
}
