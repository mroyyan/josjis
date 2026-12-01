package wire

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	in := Request{ID: "a1", Action: "system.info", Actor: Actor{User: "owner", Role: "admin", IP: "127.0.0.1"}, ReauthAt: 5}
	if err := WriteFrame(&buf, in); err != nil {
		t.Fatal(err)
	}
	var out Request
	if err := ReadFrame(&buf, &out); err != nil {
		t.Fatal(err)
	}
	if out.ID != in.ID || out.Actor != in.Actor || out.ReauthAt != 5 {
		t.Fatalf("%+v", out)
	}
}

func frame(s string) *bytes.Reader {
	b := make([]byte, 4+len(s))
	binary.BigEndian.PutUint32(b, uint32(len(s)))
	copy(b[4:], s)
	return bytes.NewReader(b)
}

func TestReadRejectsBadFrames(t *testing.T) {
	var r Request
	huge := make([]byte, 4)
	binary.BigEndian.PutUint32(huge, 1<<31)
	cases := map[string]io.Reader{
		"huge claim":    bytes.NewReader(huge),
		"just too big":  bytes.NewReader(append([]byte{0, 1, 0, 1}, make([]byte, 10)...)),
		"zero":          bytes.NewReader([]byte{0, 0, 0, 0}),
		"unknown field": frame(`{"id":"a","bogus":1}`),
		"trailing":      frame(`{"id":"a"} {}`),
		"not json":      frame(`nope`),
		"wrong type":    frame(`{"id":1}`),
	}
	for name, rd := range cases {
		if err := ReadFrame(rd, &r); err == nil {
			t.Errorf("%s: must be rejected", name)
		}
	}
}

func TestHugeClaimDoesNotAllocate(t *testing.T) {
	huge := make([]byte, 4)
	binary.BigEndian.PutUint32(huge, 0xFFFFFFFF)
	var r Request
	err := ReadFrame(bytes.NewReader(huge), &r)
	if !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("got %v", err)
	}
}

func TestTruncatedBodyIsAnError(t *testing.T) {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, 100)
	var r Request
	if err := ReadFrame(bytes.NewReader(append(b, []byte("short")...)), &r); err == nil {
		t.Fatal("a truncated frame must fail")
	}
}

func TestWriteRefusesOversizedMessages(t *testing.T) {
	var buf bytes.Buffer
	err := WriteFrame(&buf, Request{ID: strings.Repeat("a", MaxFrame)})
	if !errors.Is(err, ErrFrameTooLarge) || buf.Len() != 0 {
		t.Fatalf("err=%v written=%d", err, buf.Len())
	}
}
