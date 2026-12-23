package formula

import (
	"math"
	"strconv"
)

// FillSeries returns the series that a drag of the fill handle writes on one
// line of target cells (spec rule 21a, technical design, section 8.5). src
// holds the contents of the line's source cells in order, n is the number
// of target cells, back tells that the target lies before the source, above
// or left of it, and step is the series mode, in which one plain number adds
// 1 for each cell. The series is listed from the target cell next to the
// source outward, so for a target before the source its first content is
// that of the cell just before the first source cell.
//
// It returns false, and no contents, when the source makes no series, and
// the line is then a copy. The work is linear in the source and the target.
// A text of the series is not checked against the length limit.
func FillSeries(src []Content, n int, back, step bool) ([]Content, bool) {
	return FillSeriesLive(src, n, nil, back, step)
}

// FillSeriesLive is FillSeries for a line of which only some target cells
// survive: alive tells for each target index, counted from the cell next
// to the source outward, whether the cell is still there. Only the
// contents of surviving cells are generated; the returned slice still
// holds all n targets, so a content keeps the index of its target. A nil
// alive generates every target. Technical design section 8.5 says why the
// slice is not cut to the surviving cells.
func FillSeriesLive(src []Content, n int, alive func(k int) bool, back, step bool) ([]Content, bool) {
	if len(src) == 0 || n <= 0 {
		return nil, false
	}
	kind := src[0].Kind
	for _, c := range src[1:] {
		if c.Kind != kind {
			return nil, false
		}
	}
	switch kind {
	case ContentNumber:
		return fillNumbers(src, n, alive, back, step)
	case ContentDate, ContentTime, ContentDateTime:
		return fillDates(src, n, alive, back)
	case ContentText:
		if out, ok := fillNames(src, n, alive, back); ok {
			return out, true
		}
		return fillNumbered(src, n, alive, back)
	}
	return nil, false
}

// trend is the line fitted by least squares through the values y at the
// positions 1 to m. Its value at position p is
//
//	scale·(base/scale + ((m²-1)·Σq + 3·(2p-m-1)·Σ(2x-m-1)·q) / (m·(m²-1)))
//
// where q is each value past the baseline, both divided by scale before
// they meet: q is y/scale - base/scale. scale is 1 unless the sources are
// huge, in which case it is an exact power of two near them, so neither
// the baseline subtraction nor the sums nor the way back overflow while
// every finite result the unscaled sums give stays bit for bit the same:
// scaling by a power of two is exact, and rounding commutes with it. The
// offsets of the positions stay apart from the values and divide once, so
// that small whole values give the correctly rounded result: 1, 2, 4 gives
// 16/3 and 41/6. Fitting the deviations past the baseline keeps a constant
// series exact: its deviations are zero, so the slope is zero and the
// value is the source itself, even when the values are decimals, such as
// 0.1, whose sums alone carry enough rounding error to show.
type trend struct {
	m        float64
	base     float64 // y(0): the deviations are past it
	scale    float64 // exact power of two dividing the sources
	sum, mom float64 // Σq and Σ(2x-m-1)·q
}

// maxPlainDeviation is the largest deviation past the first source value
// a trend fits without scaling. Below it no intermediate product can
// overflow for any line that fits in a sheet: the numerator stays under
// about 6·p·m² times the deviation, with p targets past m sources.
const maxPlainDeviation = 1e150

func fitTrend(y func(i int) float64, m int) trend {
	t := trend{m: float64(m), base: y(0), scale: 1}
	peak, widest := 0.0, 0.0
	for i := 0; i < m; i++ {
		if v := math.Abs(y(i)); v > widest {
			widest = v
		}
		if v := math.Abs(y(i) - t.base); v > peak {
			peak = v
		}
	}
	// The baseline subtraction itself can overflow past the largest
	// double for finite sources of opposite signs, leaving peak infinite
	// where the true deviation is merely huge. Then the scale comes from
	// the widest source instead, divided out before anything meets, so a
	// finite trend is not discarded.
	if peak > maxPlainDeviation && !math.IsInf(peak, 0) {
		_, exp := math.Frexp(peak)
		t.scale = math.Ldexp(1, exp-1)
	} else if math.IsInf(peak, 0) && widest > maxPlainDeviation && !math.IsInf(widest, 0) {
		_, exp := math.Frexp(widest)
		t.scale = math.Ldexp(1, exp-1)
	}
	for i := 0; i < m; i++ {
		v := y(i)/t.scale - t.base/t.scale
		t.sum += v
		t.mom += float64(2*(i+1)-m-1) * v
	}
	return t
}

func (t trend) at(p float64) float64 {
	sq := t.m*t.m - 1
	// The baseline is divided before it rejoins the quotient, and the
	// sum is scaled back last: either meeting before the division can
	// overflow again on the way to a finite result.
	return (t.base/t.scale + (sq*t.sum+3*(2*p-t.m-1)*t.mom)/(t.m*sq)) * t.scale
}

// position returns the position of the k-th target cell, counted from 0
// next to the source, for a source of m cells.
func position(k, m int, back bool) float64 {
	if back {
		return float64(-k)
	}
	return float64(m + 1 + k)
}

// seriesLine returns the value of the k-th target cell for the m values y
// of the source: one value steps by unit for each cell, and two or more
// continue their trend.
func seriesLine(y func(i int) float64, m int, unit float64, back bool) func(k int) float64 {
	if m == 1 {
		if back {
			unit = -unit
		}
		x := y(0)
		return func(k int) float64 { return x + float64(k+1)*unit }
	}
	t := fitTrend(y, m)
	return func(k int) float64 { return t.at(position(k, m, back)) }
}

// fillNumbers continues plain numbers. Their trend is not rounded. alive
// tells which targets survive; only their contents are stored.
func fillNumbers(src []Content, n int, alive func(k int) bool, back, step bool) ([]Content, bool) {
	m := len(src)
	if m == 1 && !step {
		return nil, false // one plain number is copied
	}
	next := seriesLine(func(i int) float64 { return src[i].Num }, m, 1, back)
	out := make([]Content, n)
	for k := range out {
		v := next(k)
		if math.IsInf(v, 0) || math.IsNaN(v) {
			return nil, false
		}
		if alive == nil || alive(k) {
			out[k] = Content{Kind: ContentNumber, Num: v}
		}
	}
	return out, true
}

// fillDates continues dates, times and dates with time in the units a cell
// holds them in (technical design, sections 4.3 and 8.5): whole days for a
// date, and whole seconds for a time and a date with time. The trend is
// rounded half away from zero to the unit, one date or date with time steps
// a day and one time an hour, and a time goes round within one day. Each
// content is built from its whole counts as typed entry builds it, so a
// filled time holds the number of the same time typed. A line that comes
// before 1900-01-01 or after 9999-12-31 has no series.
func fillDates(src []Content, n int, alive func(k int) bool, back bool) ([]Content, bool) {
	kind := src[0].Kind
	count := func(i int) float64 { return math.Round(src[i].Num) } // whole days
	unit := 1.0
	switch kind {
	case ContentTime:
		count = func(i int) float64 { return math.Round(src[i].Num * daySeconds) }
		unit = 3600
	case ContentDateTime:
		count = func(i int) float64 {
			days := math.Floor(src[i].Num)
			return days*daySeconds + math.Round((src[i].Num-days)*daySeconds)
		}
		unit = daySeconds
	}
	next := seriesLine(count, len(src), unit, back)
	out := make([]Content, n)
	for k := range out {
		v := math.Round(next(k))
		if math.IsInf(v, 0) || math.IsNaN(v) {
			return nil, false
		}
		var num float64
		switch kind {
		case ContentDate:
			if v < firstDateDay || v > lastDateDay {
				return nil, false
			}
			num = v
		case ContentTime:
			secs := int64(math.Mod(v, daySeconds))
			if secs < 0 {
				secs += daySeconds
			}
			num = float64(secs) / daySeconds
		case ContentDateTime:
			if v < firstDateDay*daySeconds || v >= (lastDateDay+1)*daySeconds {
				return nil, false
			}
			total := int64(v)
			num = float64(total/daySeconds) + float64(total%daySeconds)/daySeconds
		}
		if alive == nil || alive(k) {
			out[k] = Content{Kind: kind, Num: num}
		}
	}
	return out, true
}

var (
	weekdayNames   = [7]string{"Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday"}
	monthFullNames = [12]string{"January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"}
)

// nameForm is how a name of the fill is written.
type nameForm struct {
	months bool // a month name, not a weekday
	full   bool // the full name, not its first three letters
	both   bool // a name that is both, as May is
}

// maxFillDigits is the most digits of the number at the end of a text that
// a fill continues.
const maxFillDigits = 15

// readName reads a weekday or month name in its full or three-letter
// English form, capitals aside, and returns its place in its cycle.
func readName(s string) (int, nameForm, bool) {
	for i, name := range weekdayNames {
		switch {
		case asciiEqualFold(s, name):
			return i, nameForm{full: true}, true
		case asciiEqualFold(s, name[:3]):
			return i, nameForm{}, true
		}
	}
	for i, name := range monthFullNames {
		full, short := asciiEqualFold(s, name), asciiEqualFold(s, monthNames[i])
		if full || short {
			return i, nameForm{months: true, full: full, both: full && short}, true
		}
	}
	return 0, nameForm{}, false
}

// asciiEqualFold reports whether s is name apart from the capitals of ASCII
// letters. name holds letters only.
func asciiEqualFold(s, name string) bool {
	if len(s) != len(name) {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i]|0x20 != name[i]|0x20 || s[i]|0x20 < 'a' || s[i]|0x20 > 'z' {
			return false
		}
	}
	return true
}

// fillNames continues weekday and month names. One name steps by one, and
// two or more by the distance from one to the next in the cycle, which must
// be the same each time; equal names step by none and repeat the name.
func fillNames(src []Content, n int, alive func(k int) bool, back bool) ([]Content, bool) {
	at := make([]int, len(src))
	var form nameForm // the three-letter form unless a cell says otherwise
	for i, c := range src {
		place, f, ok := readName(c.Text)
		if !ok || (i > 0 && f.months != form.months) {
			return nil, false
		}
		at[i], form.months = place, f.months
		// The form is that of the last cell whose name has one form. May is
		// both forms, and leaves the form of a cell before it, or the
		// three-letter form when no cell has one.
		if !f.both {
			form.full = f.full
		}
	}
	cycle := 7
	if form.months {
		cycle = 12
	}
	stride := 1
	if len(at) > 1 {
		stride = (at[1] - at[0] + cycle) % cycle
		for i := 2; i < len(at); i++ {
			if (at[i]-at[i-1]+cycle)%cycle != stride {
				return nil, false
			}
		}
	}
	from, dir := at[len(at)-1], stride
	if back {
		from, dir = at[0], -stride
	}
	caps := capitalsOf(src[len(src)-1].Text)
	out := make([]Content, n)
	for k := range out {
		place := ((from+(k+1)*dir)%cycle + cycle) % cycle
		if alive == nil || alive(k) {
			var name string
			switch {
			case form.months && form.full:
				name = monthFullNames[place]
			case form.months:
				name = monthNames[place]
			case form.full:
				name = weekdayNames[place]
			default:
				name = weekdayNames[place][:3]
			}
			out[k] = Content{Kind: ContentText, Text: caps(name)}
		}
	}
	return out, true
}

// capitalsOf returns how a name is written in the capitals of s: all
// capitals when every letter of s is one, an initial capital when only the
// first letter is, and small letters otherwise.
func capitalsOf(s string) func(name string) string {
	upper := 0
	for i := 0; i < len(s); i++ {
		if s[i] >= 'A' && s[i] <= 'Z' {
			upper++
		}
	}
	return func(name string) string {
		b := []byte(name)
		for i := range b {
			b[i] |= 0x20
		}
		switch {
		case upper == len(s):
			for i := range b {
				b[i] &^= 0x20
			}
		case upper == 1 && s[0] >= 'A' && s[0] <= 'Z':
			b[0] &^= 0x20
		}
		return string(b)
	}
}

// fillNumbered continues texts that end in a number: all with the same
// text before it and with a number of at most 15 digits.
func fillNumbered(src []Content, n int, alive func(k int) bool, back bool) ([]Content, bool) {
	stem, width := "", 0
	values := make([]float64, len(src))
	for i, c := range src {
		end := len(c.Text)
		start := end
		for start > 0 && isDigit(c.Text[start-1]) {
			start--
		}
		digits := end - start
		if digits == 0 || digits > maxFillDigits || (i > 0 && c.Text[:start] != stem) {
			return nil, false
		}
		stem, width = c.Text[:start], digits
		v, _ := strconv.ParseInt(c.Text[start:], 10, 64)
		values[i] = float64(v)
	}
	next := seriesLine(func(i int) float64 { return values[i] }, len(values), 1, back)
	out := make([]Content, n)
	var buf []byte
	for k := range out {
		v := math.Abs(math.Round(next(k))) // a number below 0 is written without its sign
		if math.IsInf(v, 0) || math.IsNaN(v) {
			return nil, false
		}
		if alive == nil || alive(k) {
			buf = append(buf[:0], stem...)
			if v < 1e18 {
				buf = appendPadded(buf, int64(v), width)
			} else {
				buf = strconv.AppendFloat(buf, v, 'f', 0, 64) // more digits than width
			}
			out[k] = Content{Kind: ContentText, Text: string(buf)}
		}
	}
	return out, true
}
