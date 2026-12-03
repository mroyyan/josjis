package actions

import (
	"crypto/sha1" // #nosec G505 -- an OpenPGP v4 fingerprint is defined as SHA-1 (RFC 4880, 12.2)
	"encoding/binary"
	"encoding/hex"
	"errors"
	"strings"
)

// pgpPrimaryFingerprints walks a binary (dearmored) OpenPGP key file and
// returns the v4 fingerprint of every primary public key in it, upper case
// without spaces. A built-in repository key is checked with it before it is
// installed: the file must hold exactly the one key whose fingerprint is
// compiled in, so a second key slipped into the file is refused too.
// Subkeys (tag 14) belong to their primary key and are not listed.
func pgpPrimaryFingerprints(b []byte) ([]string, error) {
	var out []string
	for len(b) > 0 {
		h := b[0]
		if h&0x80 == 0 {
			return nil, errors.New("pgp: not a packet")
		}
		var tag int
		var n, hdr int
		if h&0x40 != 0 { // new format
			tag = int(h & 0x3f)
			if len(b) < 2 {
				return nil, errors.New("pgp: short header")
			}
			switch o := int(b[1]); {
			case o < 192:
				n, hdr = o, 2
			case o < 224:
				if len(b) < 3 {
					return nil, errors.New("pgp: short header")
				}
				n, hdr = ((o-192)<<8)+int(b[2])+192, 3
			case o == 255:
				if len(b) < 6 {
					return nil, errors.New("pgp: short header")
				}
				l := binary.BigEndian.Uint32(b[2:6])
				if l > 1<<20 {
					return nil, errors.New("pgp: packet too large")
				}
				n, hdr = int(l), 6
			default:
				return nil, errors.New("pgp: partial lengths are not used in key files")
			}
		} else { // old format
			tag = int(h>>2) & 0x0f
			switch h & 3 {
			case 0:
				if len(b) < 2 {
					return nil, errors.New("pgp: short header")
				}
				n, hdr = int(b[1]), 2
			case 1:
				if len(b) < 3 {
					return nil, errors.New("pgp: short header")
				}
				n, hdr = int(binary.BigEndian.Uint16(b[1:3])), 3
			case 2:
				if len(b) < 5 {
					return nil, errors.New("pgp: short header")
				}
				l := binary.BigEndian.Uint32(b[1:5])
				if l > 1<<20 {
					return nil, errors.New("pgp: packet too large")
				}
				n, hdr = int(l), 5
			default:
				return nil, errors.New("pgp: indeterminate length")
			}
		}
		if n < 0 || hdr+n > len(b) {
			return nil, errors.New("pgp: packet runs past the end")
		}
		body := b[hdr : hdr+n]
		if tag == 6 {
			if len(body) < 1 || body[0] != 4 || n > 0xffff {
				return nil, errors.New("pgp: only version 4 public keys are expected")
			}
			sum := sha1.New() // #nosec G401 -- the fingerprint format, not a security choice made here
			sum.Write([]byte{0x99, byte(n >> 8), byte(n)})
			sum.Write(body)
			out = append(out, strings.ToUpper(hex.EncodeToString(sum.Sum(nil))))
		}
		b = b[hdr+n:]
	}
	return out, nil
}

// pgpKeyIs says whether a key file holds exactly one primary key, with this fingerprint.
func pgpKeyIs(b []byte, fingerprint string) bool {
	fps, err := pgpPrimaryFingerprints(b)
	return err == nil && len(fps) == 1 && fps[0] == strings.ToUpper(strings.ReplaceAll(fingerprint, " ", ""))
}
