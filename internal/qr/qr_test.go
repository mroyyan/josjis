package qr

import (
	"bytes"
	"errors"
	"os/exec"
	"strings"
	"testing"
)

const sampleURI = "otpauth://totp/Josjis:owner?algorithm=SHA1&digits=6&issuer=Josjis&period=30&secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"

// Known answer from the specification's tables: format information for level M, masks 0 to 7.
func TestFormatInformationKnownAnswers(t *testing.T) {
	want := []int{0b101010000010010, 0b101000100100101, 0b101111001111100, 0b101101101001011,
		0b100010111111001, 0b100000011001110, 0b100111110010111, 0b100101010100000}
	for mask, w := range want {
		if got := formatBits(mask); got != w {
			t.Errorf("mask %d: format bits %015b, want %015b", mask, got, w)
		}
	}
}

// Known answer: the "HELLO WORLD" example for version 1-M (10 error correction codewords).
func TestReedSolomonKnownAnswer(t *testing.T) {
	data := []byte{32, 91, 11, 120, 209, 114, 220, 77, 67, 64, 236, 17, 236, 17, 236, 17}
	want := []byte{196, 35, 39, 119, 235, 215, 231, 226, 93, 23}
	if got := rsRemainder(data, rsGenerator(10)); !bytes.Equal(got, want) {
		t.Errorf("remainder %v, want %v", got, want)
	}
}

func readFormat(c *Code, second bool) int {
	bits := 0
	get := func(i, x, y int) {
		if c.Dark(x, y) {
			bits |= 1 << uint(i)
		}
	}
	n := c.Size
	if !second {
		for i := 0; i <= 5; i++ {
			get(i, 8, i)
		}
		get(6, 8, 7)
		get(7, 8, 8)
		get(8, 7, 8)
		for i := 9; i < 15; i++ {
			get(i, 14-i, 8)
		}
	} else {
		for i := 0; i < 8; i++ {
			get(i, n-1-i, 8)
		}
		for i := 8; i < 15; i++ {
			get(i, 8, n-15+i)
		}
	}
	return bits
}

func TestFormatInformationIsInTheMatrix(t *testing.T) {
	for _, in := range []string{"1", "hello", sampleURI} {
		c, err := Encode([]byte(in))
		if err != nil {
			t.Fatal(err)
		}
		want := formatBits(c.Mask)
		if a, b := readFormat(c, false), readFormat(c, true); a != want || b != want {
			t.Errorf("%q: format copies %015b and %015b, want %015b", in, a, b, want)
		}
		if !c.Dark(8, c.Size-8) {
			t.Errorf("%q: the always-dark module is light", in)
		}
	}
}

func TestSizesAndLimits(t *testing.T) {
	c, err := Encode([]byte(sampleURI))
	if err != nil {
		t.Fatal(err)
	}
	if c.Version != 7 || c.Size != 45 {
		t.Errorf("sample URI: version %d size %d, want 7 and 45", c.Version, c.Size)
	}
	// Capacity at level M, byte mode: 14 (v1), 26, 42, 62, 84, 106, 122, 152, 180, 213 (v10).
	caps := []int{14, 26, 42, 62, 84, 106, 122, 152, 180, 213}
	for i, n := range caps {
		c, err := Encode(bytes.Repeat([]byte{'x'}, n))
		if err != nil || c.Version != i+1 {
			t.Errorf("%d bytes: version %v err %v, want %d", n, c, err, i+1)
		}
	}
	if _, err := Encode(bytes.Repeat([]byte{'x'}, 214)); !errors.Is(err, ErrTooLong) {
		t.Errorf("214 bytes: err %v, want ErrTooLong", err)
	}
}

// qrencodeMatrix runs the qrencode program (level M, no margin) and returns the module matrix.
func qrencodeMatrix(t *testing.T, in string) [][]bool {
	t.Helper()
	out, err := exec.Command("qrencode", "-8", "-l", "M", "-m", "0", "-t", "ASCII", "-o", "-", in).Output()
	if err != nil {
		t.Fatalf("qrencode: %v", err)
	}
	var m [][]bool
	for _, line := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
		var row []bool
		for i := 0; i+1 < len(line); i += 2 {
			row = append(row, line[i] == '#')
		}
		m = append(m, row)
	}
	return m
}

func TestMatchesQrencode(t *testing.T) {
	if _, err := exec.LookPath("qrencode"); err != nil {
		t.Skip("qrencode is not installed")
	}
	inputs := []string{"1", "hello", "Hello, World! 0123456789", sampleURI,
		"otpauth://totp/Josjis:owner?algorithm=SHA1&digits=6&issuer=Josjis&period=30&secret=ABCDEFGHIJKLMNOPQRSTUVWXYZ234567",
		strings.Repeat("WireGuard ", 20), strings.Repeat("é", 106), strings.Repeat("a", 213)}
	for _, in := range inputs {
		ref := qrencodeMatrix(t, in)
		auto, err := Encode([]byte(in))
		if err != nil {
			t.Fatal(err)
		}
		if len(ref) != auto.Size {
			t.Errorf("%.20q: qrencode size %d, ours %d", in, len(ref), auto.Size)
			continue
		}
		// qrencode may break a penalty tie differently, so read its mask from its format bits
		// and force that mask: the rest of the matrix must then be identical.
		bits := 0
		for i := 0; i <= 5; i++ {
			if ref[i][8] {
				bits |= 1 << uint(i)
			}
		}
		if ref[7][8] {
			bits |= 1 << 6
		}
		if ref[8][8] {
			bits |= 1 << 7
		}
		if ref[8][7] {
			bits |= 1 << 8
		}
		for i := 9; i < 15; i++ {
			if ref[8][14-i] {
				bits |= 1 << uint(i)
			}
		}
		mask := -1
		for m := 0; m < 8; m++ {
			if formatBits(m) == bits {
				mask = m
			}
		}
		if mask < 0 {
			t.Errorf("%.20q: unknown format bits %015b from qrencode", in, bits)
			continue
		}
		if mask != auto.Mask {
			t.Logf("%.20q: qrencode chose mask %d, we chose %d", in, mask, auto.Mask)
		}
		ours, err := encode([]byte(in), mask)
		if err != nil {
			t.Fatal(err)
		}
		for y := 0; y < ours.Size; y++ {
			for x := 0; x < ours.Size; x++ {
				if ours.Dark(x, y) != ref[y][x] {
					t.Fatalf("%.20q (v%d, mask %d): module (%d,%d) differs from qrencode", in, ours.Version, mask, x, y)
				}
			}
		}
	}
}

func TestDeterministicAndMaskChoiceIsLowestPenalty(t *testing.T) {
	a, _ := Encode([]byte(sampleURI))
	b, _ := Encode([]byte(sampleURI))
	if a.String() != b.String() {
		t.Fatal("not deterministic")
	}
	words := interleave(dataCodewords([]byte(sampleURI), a.Version), a.Version)
	best, bestMask := 1<<30, -1
	for mask := 0; mask < 8; mask++ {
		m := newMatrix(a.Size)
		m.drawFunctionPatterns(a.Version)
		m.drawCodewords(words)
		m.applyMask(mask)
		m.drawFormat(mask)
		if p := m.penalty(); p < best {
			best, bestMask = p, mask
		}
	}
	if a.Mask != bestMask {
		t.Errorf("mask %d, lowest penalty is mask %d", a.Mask, bestMask)
	}
}
