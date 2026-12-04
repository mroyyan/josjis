// Package qr is a small QR Code encoder (ISO/IEC 18004) and a terminal renderer.
//
// It supports byte mode, error correction level M and versions 1 to 10 (up to
// 213 bytes), which is plenty for a TOTP provisioning URI or a WireGuard
// device config. It is original code written from the specification, with no
// third-party dependency; see docs/third-party.md.
package qr

import "errors"

// MaxVersion is the largest version the encoder produces.
const MaxVersion = 10

// ErrTooLong is returned when the data does not fit in version MaxVersion at level M.
var ErrTooLong = errors.New("qr: data is too long for a QR code of this encoder (version 10, level M)")

// Per version 1..10 at level M: error correction codewords per block, blocks, total codewords.
var (
	eccPerBlock = [MaxVersion + 1]int{0, 10, 16, 26, 18, 24, 16, 18, 22, 22, 26}
	numBlocks   = [MaxVersion + 1]int{0, 1, 1, 1, 2, 2, 4, 4, 4, 5, 5}
	totalWords  = [MaxVersion + 1]int{0, 26, 44, 70, 100, 134, 172, 196, 242, 292, 346}
	alignPos    = [MaxVersion + 1][]int{nil, nil, {6, 18}, {6, 22}, {6, 26}, {6, 30}, {6, 34}, {6, 22, 38}, {6, 24, 42}, {6, 26, 46}, {6, 28, 50}}
)

// Code is an encoded QR symbol: a square matrix of modules.
type Code struct {
	Version int
	Size    int
	Mask    int
	mod     [][]bool
}

// Dark reports whether the module at column x, row y is dark. Outside the symbol it is false.
func (c *Code) Dark(x, y int) bool {
	if x < 0 || y < 0 || x >= c.Size || y >= c.Size {
		return false
	}
	return c.mod[y][x]
}

// Encode encodes data in byte mode at error correction level M, with the smallest version that fits.
func Encode(data []byte) (*Code, error) { return encode(data, -1) }

func encode(data []byte, forceMask int) (*Code, error) {
	version := 0
	for v := 1; v <= MaxVersion; v++ {
		if capacityBits(v) >= 4+countBits(v)+8*len(data) {
			version = v
			break
		}
	}
	if version == 0 {
		return nil, ErrTooLong
	}
	words := interleave(dataCodewords(data, version), version)
	return build(words, version, forceMask), nil
}

func countBits(version int) int {
	if version >= 10 {
		return 16
	}
	return 8
}

func dataWords(version int) int { return totalWords[version] - eccPerBlock[version]*numBlocks[version] }

func capacityBits(version int) int { return dataWords(version) * 8 }

type bitBuf struct {
	bits []byte
}

func (b *bitBuf) add(val, n int) {
	for i := n - 1; i >= 0; i-- {
		b.bits = append(b.bits, byte(val>>uint(i))&1)
	}
}

// dataCodewords builds the data part of the message: mode, length, bytes, terminator and padding.
func dataCodewords(data []byte, version int) []byte {
	var b bitBuf
	b.add(0x4, 4) // byte mode
	b.add(len(data), countBits(version))
	for _, c := range data {
		b.add(int(c), 8)
	}
	capBits := capacityBits(version)
	term := capBits - len(b.bits)
	if term > 4 {
		term = 4
	}
	b.add(0, term)
	for len(b.bits)%8 != 0 {
		b.bits = append(b.bits, 0)
	}
	out := make([]byte, 0, dataWords(version))
	for i := 0; i < len(b.bits); i += 8 {
		var v byte
		for j := 0; j < 8; j++ {
			v = v<<1 | b.bits[i+j]
		}
		out = append(out, v)
	}
	for pad := byte(0xEC); len(out) < dataWords(version); pad ^= 0xEC ^ 0x11 {
		out = append(out, pad)
	}
	return out
}

// interleave splits the data into blocks, adds Reed-Solomon codewords to each and interleaves them.
func interleave(data []byte, version int) []byte {
	nb, ecc, total := numBlocks[version], eccPerBlock[version], totalWords[version]
	shortLen := total / nb
	numShort := nb - total%nb
	gen := rsGenerator(ecc)
	blocks := make([][]byte, nb)
	ecs := make([][]byte, nb)
	k := 0
	for i := 0; i < nb; i++ {
		n := shortLen - ecc
		if i >= numShort {
			n++
		}
		blocks[i] = data[k : k+n]
		k += n
		ecs[i] = rsRemainder(blocks[i], gen)
	}
	out := make([]byte, 0, total)
	for i := 0; i <= shortLen-ecc; i++ {
		for j := 0; j < nb; j++ {
			if i < len(blocks[j]) {
				out = append(out, blocks[j][i])
			}
		}
	}
	for i := 0; i < ecc; i++ {
		for j := 0; j < nb; j++ {
			out = append(out, ecs[j][i])
		}
	}
	return out
}

// GF(256) with the QR polynomial x^8+x^4+x^3+x^2+1.
func gfMul(x, y byte) byte {
	var z int
	for i := 7; i >= 0; i-- {
		z = z<<1 ^ (z>>7)*0x11D
		z ^= (int(y) >> uint(i) & 1) * int(x)
	}
	return byte(z)
}

// rsGenerator returns the coefficients (without the leading 1) of the generator polynomial of the given degree.
func rsGenerator(degree int) []byte {
	g := make([]byte, degree)
	g[degree-1] = 1
	root := byte(1)
	for i := 0; i < degree; i++ {
		for j := range g {
			g[j] = gfMul(g[j], root)
			if j+1 < len(g) {
				g[j] ^= g[j+1]
			}
		}
		root = gfMul(root, 2)
	}
	return g
}

func rsRemainder(data, gen []byte) []byte {
	rem := make([]byte, len(gen))
	for _, b := range data {
		f := b ^ rem[0]
		copy(rem, rem[1:])
		rem[len(rem)-1] = 0
		for i, c := range gen {
			rem[i] ^= gfMul(c, f)
		}
	}
	return rem
}

type matrix struct {
	size int
	mod  [][]bool
	fn   [][]bool // function patterns: not data, never masked
}

func newMatrix(size int) *matrix {
	m := &matrix{size: size}
	m.mod = make([][]bool, size)
	m.fn = make([][]bool, size)
	for i := range m.mod {
		m.mod[i] = make([]bool, size)
		m.fn[i] = make([]bool, size)
	}
	return m
}

func (m *matrix) set(x, y int, dark bool) {
	m.mod[y][x] = dark
	m.fn[y][x] = true
}

func abs(a int) int {
	if a < 0 {
		return -a
	}
	return a
}

func (m *matrix) drawFunctionPatterns(version int) {
	size := m.size
	for i := 0; i < size; i++ {
		m.set(6, i, i%2 == 0)
		m.set(i, 6, i%2 == 0)
	}
	for _, c := range [][2]int{{3, 3}, {size - 4, 3}, {3, size - 4}} {
		for dy := -4; dy <= 4; dy++ {
			for dx := -4; dx <= 4; dx++ {
				x, y := c[0]+dx, c[1]+dy
				if x < 0 || y < 0 || x >= size || y >= size {
					continue
				}
				d := max(abs(dx), abs(dy))
				m.set(x, y, d != 2 && d != 4)
			}
		}
	}
	pos := alignPos[version]
	for i, cy := range pos {
		for j, cx := range pos {
			if (i == 0 && j == 0) || (i == 0 && j == len(pos)-1) || (i == len(pos)-1 && j == 0) {
				continue
			}
			for dy := -2; dy <= 2; dy++ {
				for dx := -2; dx <= 2; dx++ {
					m.set(cx+dx, cy+dy, max(abs(dx), abs(dy)) != 1)
				}
			}
		}
	}
	m.drawFormat(0)
	if version >= 7 {
		rem := version
		for i := 0; i < 12; i++ {
			rem = rem<<1 ^ (rem>>11)*0x1F25
		}
		bits := version<<12 | rem
		for i := 0; i < 18; i++ {
			dark := bits>>uint(i)&1 != 0
			a, b := size-11+i%3, i/3
			m.set(a, b, dark)
			m.set(b, a, dark)
		}
	}
}

// formatBits returns the 15 format information bits for level M and the given mask.
func formatBits(mask int) int {
	data := 0<<3 | mask // level M is 00
	rem := data
	for i := 0; i < 10; i++ {
		rem = rem<<1 ^ (rem>>9)*0x537
	}
	return (data<<10 | rem) ^ 0x5412
}

func (m *matrix) drawFormat(mask int) {
	bits := formatBits(mask)
	bit := func(i int) bool { return bits>>uint(i)&1 != 0 }
	size := m.size
	for i := 0; i <= 5; i++ {
		m.set(8, i, bit(i))
	}
	m.set(8, 7, bit(6))
	m.set(8, 8, bit(7))
	m.set(7, 8, bit(8))
	for i := 9; i < 15; i++ {
		m.set(14-i, 8, bit(i))
	}
	for i := 0; i < 8; i++ {
		m.set(size-1-i, 8, bit(i))
	}
	for i := 8; i < 15; i++ {
		m.set(8, size-15+i, bit(i))
	}
	m.set(8, size-8, true) // the always-dark module
}

func (m *matrix) drawCodewords(words []byte) {
	i := 0
	for right := m.size - 1; right >= 1; right -= 2 {
		if right == 6 {
			right = 5
		}
		for vert := 0; vert < m.size; vert++ {
			for j := 0; j < 2; j++ {
				x := right - j
				y := vert
				if (right+1)&2 == 0 {
					y = m.size - 1 - vert
				}
				if !m.fn[y][x] && i < len(words)*8 {
					m.mod[y][x] = words[i>>3]>>uint(7-i&7)&1 != 0
					i++
				}
			}
		}
	}
}

func maskBit(mask, x, y int) bool {
	switch mask {
	case 0:
		return (x+y)%2 == 0
	case 1:
		return y%2 == 0
	case 2:
		return x%3 == 0
	case 3:
		return (x+y)%3 == 0
	case 4:
		return (x/3+y/2)%2 == 0
	case 5:
		return x*y%2+x*y%3 == 0
	case 6:
		return (x*y%2+x*y%3)%2 == 0
	default:
		return ((x+y)%2+x*y%3)%2 == 0
	}
}

func (m *matrix) applyMask(mask int) {
	for y := 0; y < m.size; y++ {
		for x := 0; x < m.size; x++ {
			if !m.fn[y][x] && maskBit(mask, x, y) {
				m.mod[y][x] = !m.mod[y][x]
			}
		}
	}
}

// penalty scores a masked symbol with the four rules of the specification.
func (m *matrix) penalty() int {
	n := m.size
	score := 0
	line := func(get func(i int) bool) {
		run := 1
		for i := 1; i < n; i++ {
			if get(i) == get(i-1) {
				run++
				continue
			}
			if run >= 5 {
				score += 3 + run - 5
			}
			run = 1
		}
		if run >= 5 {
			score += 3 + run - 5
		}
		// finder-like pattern 1011101 with four light modules on either side
		pat := [7]bool{true, false, true, true, true, false, true}
		for i := 0; i+7 <= n; i++ {
			ok := true
			for k := 0; k < 7; k++ {
				if get(i+k) != pat[k] {
					ok = false
					break
				}
			}
			if !ok {
				continue
			}
			light := func(from, to int) bool {
				for k := from; k < to; k++ {
					if k >= 0 && k < n && get(k) {
						return false
					}
				}
				return true
			}
			if light(i-4, i) {
				score += 40
			}
			if light(i+7, i+11) {
				score += 40
			}
		}
	}
	for a := 0; a < n; a++ {
		line(func(i int) bool { return m.mod[a][i] })
		line(func(i int) bool { return m.mod[i][a] })
	}
	dark := 0
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			if m.mod[y][x] {
				dark++
			}
			if x+1 < n && y+1 < n {
				c := m.mod[y][x]
				if c == m.mod[y][x+1] && c == m.mod[y+1][x] && c == m.mod[y+1][x+1] {
					score += 3
				}
			}
		}
	}
	total := n * n
	k := (abs(dark*20-total*10)+total-1)/total - 1
	return score + k*10
}

func build(words []byte, version, forceMask int) *Code {
	m := newMatrix(version*4 + 17)
	m.drawFunctionPatterns(version)
	m.drawCodewords(words)
	mask := forceMask
	if mask < 0 {
		best := 1 << 30
		for i := 0; i < 8; i++ {
			m.applyMask(i)
			m.drawFormat(i)
			if p := m.penalty(); p < best {
				best, mask = p, i
			}
			m.applyMask(i) // undo
		}
	}
	m.applyMask(mask)
	m.drawFormat(mask)
	return &Code{Version: version, Size: m.size, Mask: mask, mod: m.mod}
}

// String draws the matrix as text, one character per module (for tests and debugging).
func (c *Code) String() string {
	out := make([]byte, 0, c.Size*(c.Size+1))
	for y := 0; y < c.Size; y++ {
		for x := 0; x < c.Size; x++ {
			if c.mod[y][x] {
				out = append(out, '#')
			} else {
				out = append(out, '.')
			}
		}
		out = append(out, '\n')
	}
	return string(out)
}
