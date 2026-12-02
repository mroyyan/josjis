package webauthn

import (
	"errors"
	"math"
	"unicode/utf8"
)

// A small CBOR reader (RFC 8949), limited to what WebAuthn needs: integers,
// byte and text strings, arrays, maps with integer or text keys, booleans and
// null. Indefinite lengths, tags, floats and duplicate map keys are refused, so
// there is exactly one way to read any input.

var errCBOR = errors.New("webauthn: malformed CBOR")

const maxDepth = 8

// cborDecode reads one item and returns it with the bytes that follow.
// Integers are int64, strings are string, byte strings are []byte, arrays are
// []any and maps are map[any]any.
func cborDecode(b []byte) (any, []byte, error) { return cborItem(b, 0) }

// cborHead reads the initial byte and its argument. info is the raw 5 bit
// additional information, which matters for major type 7 (simple values).
func cborHead(b []byte) (major, info byte, arg uint64, rest []byte, err error) {
	if len(b) == 0 {
		return 0, 0, 0, nil, errCBOR
	}
	major, info = b[0]>>5, b[0]&0x1f
	b = b[1:]
	switch {
	case info < 24:
		return major, info, uint64(info), b, nil
	case info > 27:
		return 0, 0, 0, nil, errCBOR // reserved values and indefinite lengths
	}
	n := 1 << (info - 24)
	if len(b) < n {
		return 0, 0, 0, nil, errCBOR
	}
	var v uint64
	for _, c := range b[:n] {
		v = v<<8 | uint64(c)
	}
	return major, info, v, b[n:], nil
}

func cborItem(b []byte, depth int) (any, []byte, error) {
	if depth > maxDepth {
		return nil, nil, errCBOR
	}
	major, info, arg, rest, err := cborHead(b)
	if err != nil {
		return nil, nil, err
	}
	switch major {
	case 0:
		if arg > math.MaxInt64 {
			return nil, nil, errCBOR
		}
		return int64(arg), rest, nil
	case 1:
		if arg > math.MaxInt64 {
			return nil, nil, errCBOR
		}
		return -1 - int64(arg), rest, nil
	case 2, 3:
		if arg > uint64(len(rest)) {
			return nil, nil, errCBOR
		}
		raw := rest[:arg]
		if major == 3 {
			if !utf8.Valid(raw) {
				return nil, nil, errCBOR
			}
			return string(raw), rest[arg:], nil
		}
		return append([]byte(nil), raw...), rest[arg:], nil
	case 4:
		if arg > uint64(len(rest)) { // every element takes at least one byte
			return nil, nil, errCBOR
		}
		out := make([]any, 0, arg)
		for i := uint64(0); i < arg; i++ {
			var v any
			v, rest, err = cborItem(rest, depth+1)
			if err != nil {
				return nil, nil, err
			}
			out = append(out, v)
		}
		return out, rest, nil
	case 5:
		if arg > uint64(len(rest))/2 {
			return nil, nil, errCBOR
		}
		out := make(map[any]any, arg)
		for i := uint64(0); i < arg; i++ {
			var k, v any
			k, rest, err = cborItem(rest, depth+1)
			if err != nil {
				return nil, nil, err
			}
			switch k.(type) {
			case int64, string:
			default:
				return nil, nil, errCBOR
			}
			if _, dup := out[k]; dup {
				return nil, nil, errCBOR
			}
			v, rest, err = cborItem(rest, depth+1)
			if err != nil {
				return nil, nil, err
			}
			out[k] = v
		}
		return out, rest, nil
	case 7:
		if info < 24 { // not a float or an extended simple value
			switch info {
			case 20:
				return false, rest, nil
			case 21:
				return true, rest, nil
			case 22:
				return nil, rest, nil
			}
		}
	}
	return nil, nil, errCBOR
}
