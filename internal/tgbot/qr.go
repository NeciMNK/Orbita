package tgbot

// This file encodes subscription links as QR codes, written from the published description of the
// symbol (ISO/IEC 18004) with the standard library only.
//
// Scope: byte mode, versions 1 to 6 and error correction level L. That holds 134 bytes, enough for
// a subscription link, and avoids the version blocks and multiple alignment patterns of larger
// symbols. Level L is sufficient because the code is read from a screen and not from worn paper.

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/png"
)

const (
	qrQuiet = 4  // light modules around the symbol, required by the standard
	qrScale = 10 // pixels per module; large enough to survive the JPEG compression of Telegram
)

// qrVersions lists the sizes at level L; the index is the version minus one.
var qrVersions = []struct{ data, ecc, blocks int }{ // data codewords in total, ECC codewords per block
	{19, 7, 1}, {34, 10, 1}, {55, 15, 1}, {80, 20, 1}, {108, 26, 1}, {136, 18, 2},
}

// qrMasks are the eight patterns of the standard; true inverts the module at x, y.
var qrMasks = [8]func(x, y int) bool{
	func(x, y int) bool { return (x+y)%2 == 0 },
	func(_, y int) bool { return y%2 == 0 },
	func(x, _ int) bool { return x%3 == 0 },
	func(x, y int) bool { return (x+y)%3 == 0 },
	func(x, y int) bool { return (x/3+y/2)%2 == 0 },
	func(x, y int) bool { return x*y%2+x*y%3 == 0 },
	func(x, y int) bool { return (x*y%2+x*y%3)%2 == 0 },
	func(x, y int) bool { return ((x+y)%2+x*y%3)%2 == 0 },
}

// qrCode is a square symbol. Modules are addressed as [y][x].
type qrCode struct {
	size     int
	dark     [][]bool
	function [][]bool // belongs to a fixed pattern and carries no data
}

// qrPNG returns a scannable image of the text.
func qrPNG(text string) ([]byte, error) {
	q, err := encodeQR(text)
	if err != nil {
		return nil, err
	}
	side := (q.size + 2*qrQuiet) * qrScale
	img := image.NewPaletted(image.Rect(0, 0, side, side), color.Palette{color.White, color.Black})
	for py := range side {
		for px := range side {
			x, y := px/qrScale-qrQuiet, py/qrScale-qrQuiet
			if x >= 0 && y >= 0 && x < q.size && y < q.size && q.dark[y][x] {
				img.SetColorIndex(px, py, 1)
			}
		}
	}
	var out bytes.Buffer
	err = png.Encode(&out, img)
	return out.Bytes(), err
}

// encodeQR picks the smallest version that holds the text, and the mask that is easiest to scan.
func encodeQR(text string) (*qrCode, error) {
	for i, v := range qrVersions {
		if len(text)+2 > v.data { // the mode, the length and the terminator take two bytes
			continue
		}
		q := newQR(i + 1)
		q.place(qrCodewords(text, v.data, v.ecc, v.blocks))
		best, lowest := 0, -1
		for mask := range qrMasks {
			q.format(mask)
			q.mask(mask)
			if p := q.penalty(); lowest < 0 || p < lowest {
				best, lowest = mask, p
			}
			q.mask(mask) // applying it twice removes it
		}
		q.format(best)
		q.mask(best)
		return q, nil
	}
	return nil, errors.New("the text is too long for a QR code") // linkScreen then shows the link alone
}

// qrCodewords returns the padded data followed by the error correction, interleaved by block.
func qrCodewords(text string, size, ecc, blocks int) []byte {
	// Mode 0100 and an 8-bit length shift the text by half a byte; the last half is the terminator.
	data := []byte{0x40 | byte(len(text)>>4), byte(len(text) << 4)}
	for _, c := range []byte(text) {
		data[len(data)-1] |= c >> 4
		data = append(data, c<<4)
	}
	for pad := byte(0xEC); len(data) < size; pad ^= 0xEC ^ 0x11 {
		data = append(data, pad)
	}
	var out, check []byte
	length := size / blocks // all blocks of these versions are equally long
	for i := range length {
		for b := range blocks {
			out = append(out, data[b*length+i])
		}
	}
	var parity [][]byte
	for b := range blocks {
		parity = append(parity, reedSolomon(data[b*length:(b+1)*length], ecc))
	}
	for i := range ecc {
		for b := range blocks {
			check = append(check, parity[b][i])
		}
	}
	return append(out, check...)
}

// gfMul multiplies in GF(256) with the polynomial 0x11D of the standard.
func gfMul(a, b byte) byte {
	var out byte
	for ; b > 0; b >>= 1 {
		if b&1 != 0 {
			out ^= a
		}
		carry := a >> 7
		a = a<<1 ^ carry*0x1D
	}
	return out
}

// reedSolomon returns the remainder of the data divided by the generator of degree n.
func reedSolomon(data []byte, n int) []byte {
	generator := make([]byte, n) // without the leading 1, highest power first
	generator[n-1] = 1
	root := byte(1)
	for range n { // multiplies by (x - root)
		for j := range generator {
			generator[j] = gfMul(generator[j], root)
			if j+1 < n {
				generator[j] ^= generator[j+1]
			}
		}
		root = gfMul(root, 2)
	}
	out := make([]byte, n)
	for _, c := range data {
		factor := c ^ out[0]
		copy(out, out[1:])
		out[n-1] = 0
		for j := range out {
			out[j] ^= gfMul(generator[j], factor)
		}
	}
	return out
}

// newQR draws the fixed patterns of a version.
func newQR(version int) *qrCode {
	q := &qrCode{size: 17 + 4*version}
	for range q.size {
		q.dark, q.function = append(q.dark, make([]bool, q.size)), append(q.function, make([]bool, q.size))
	}
	for i := range q.size { // timing patterns; the finders overwrite their ends
		q.set(6, i, i%2 == 0)
		q.set(i, 6, i%2 == 0)
	}
	// Finders including their light separator. Rings have a constant distance to the center.
	for _, c := range [][2]int{{3, 3}, {q.size - 4, 3}, {3, q.size - 4}} {
		q.rings(c[0], c[1], 4, func(d int) bool { return d != 2 && d != 4 })
	}
	if version > 1 {
		q.rings(q.size-7, q.size-7, 2, func(d int) bool { return d != 1 })
	}
	q.format(0) // reserves the modules
	return q
}

func (q *qrCode) set(x, y int, dark bool) { q.dark[y][x], q.function[y][x] = dark, true }

func (q *qrCode) rings(cx, cy, radius int, dark func(distance int) bool) {
	for dy := -radius; dy <= radius; dy++ {
		for dx := -radius; dx <= radius; dx++ {
			if x, y := cx+dx, cy+dy; x >= 0 && y >= 0 && x < q.size && y < q.size {
				q.set(x, y, dark(max(dx, -dx, dy, -dy)))
			}
		}
	}
}

// qrFormat returns the 15 bits that tell a reader the level and the mask, protected by a BCH code.
func qrFormat(mask int) int {
	data := 1<<3 | mask // 01 is level L
	rest := data
	for range 10 {
		rest = rest<<1 ^ rest>>9*0x537
	}
	return (data<<10 | rest) ^ 0x5412 // the constant avoids an all-light result
}

// format writes both copies of the format bits.
func (q *qrCode) format(mask int) {
	bits := qrFormat(mask)
	for i := range 15 {
		dark := bits>>i&1 != 0
		switch { // around the top left finder, leaving out the timing patterns
		case i < 6:
			q.set(8, i, dark)
		case i < 8:
			q.set(8, i+1, dark)
		case i == 8:
			q.set(7, 8, dark)
		default:
			q.set(14-i, 8, dark)
		}
		if i < 8 { // split between the other two finders
			q.set(q.size-1-i, 8, dark)
		} else {
			q.set(8, q.size-15+i, dark)
		}
	}
	q.set(8, q.size-8, true) // always dark
}

// each visits the data modules in the order of the standard: pairs of columns from the right,
// alternately upwards and downwards, without the column of the vertical timing pattern.
func (q *qrCode) each(visit func(x, y int)) {
	up := true
	for right := q.size - 1; right > 0; right -= 2 {
		if right == 6 {
			right--
		}
		for i := range q.size {
			y := i
			if up {
				y = q.size - 1 - i
			}
			for _, x := range []int{right, right - 1} {
				if !q.function[y][x] {
					visit(x, y)
				}
			}
		}
		up = !up
	}
}

func (q *qrCode) place(codewords []byte) {
	i := 0
	q.each(func(x, y int) {
		if i < 8*len(codewords) { // up to seven remainder modules stay light
			q.dark[y][x] = codewords[i/8]>>(7-i%8)&1 != 0
		}
		i++
	})
}

func (q *qrCode) mask(mask int) {
	q.each(func(x, y int) { q.dark[y][x] = q.dark[y][x] != qrMasks[mask](x, y) })
}

// penalty rates how hard the symbol is to scan, by the four rules of the standard: long runs,
// blocks, sequences that look like a finder, and an uneven share of dark modules.
func (q *qrCode) penalty() int {
	total, count := 0, 0
	for _, at := range []func(line, i int) bool{
		func(line, i int) bool { return q.dark[line][i] }, func(line, i int) bool { return q.dark[i][line] },
	} {
		for line := range q.size {
			run, window := 0, 0
			for i := range q.size {
				bit := 0
				if at(line, i) {
					bit = 1
				}
				if i > 0 && bit == window&1 {
					run++
				} else {
					run = 1
				}
				if run == 5 {
					total += 3
				} else if run > 5 {
					total++
				}
				window = (window<<1 | bit) & 0x7FF
				if i >= 10 && (window == 0b10111010000 || window == 0b00001011101) {
					total += 40
				}
			}
		}
	}
	for y := range q.size {
		for x := range q.size {
			d := q.dark[y][x]
			if d {
				count++
			}
			if x > 0 && y > 0 && d == q.dark[y-1][x] && d == q.dark[y][x-1] && d == q.dark[y-1][x-1] {
				total += 3
			}
		}
	}
	percent := 100 * count / (q.size * q.size)
	return total + max(percent-50, 50-percent)/5*10
}
