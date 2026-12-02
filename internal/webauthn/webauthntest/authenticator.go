// Package webauthntest is a software authenticator for tests. It builds the
// same bytes a browser hands to the server (clientDataJSON, attestation
// objects, authenticator data, signatures) so the verification code can be
// exercised without a real device. Nothing outside tests imports it.
package webauthntest

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"sort"
)

const (
	FlagUP = 0x01
	FlagUV = 0x04
	FlagBE = 0x08
	FlagBS = 0x10
	FlagAT = 0x40
)

// Authenticator holds one credential.
type Authenticator struct {
	Alg     int
	CredID  []byte
	Counter uint32 // value reported by the next sign-in is Counter+1 unless Static
	Static  bool   // report Counter as it is (for example 0 for a device that never counts)
	key     crypto.Signer
}

// New makes an authenticator with a fresh key. alg is -7 (ES256) or -8 (EdDSA).
func New(alg int) *Authenticator {
	a := &Authenticator{Alg: alg, CredID: make([]byte, 32)}
	_, _ = rand.Read(a.CredID)
	var err error
	switch alg {
	case -7:
		a.key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case -8:
		_, a.key, err = ed25519.GenerateKey(rand.Reader)
	default:
		panic("webauthntest: unsupported algorithm")
	}
	if err != nil {
		panic(err)
	}
	return a
}

// Params describes one ceremony as the browser would report it.
type Params struct {
	RPID      string
	Origin    string
	Challenge []byte
	Flags     byte   // 0 means user present and verified
	Type      string // overrides "webauthn.create" / "webauthn.get"
	CrossOrig bool
	// Format overrides the attestation format ("none").
	Format string
	// CorruptSignature flips a bit in the signature.
	CorruptSignature bool
	// Key replaces the signing key (a different authenticator signs).
	Key crypto.Signer
}

func (p Params) flags() byte {
	if p.Flags == 0 {
		return FlagUP | FlagUV
	}
	return p.Flags
}

func (p Params) clientData(typ string) []byte {
	if p.Type != "" {
		typ = p.Type
	}
	m := map[string]any{"type": typ, "challenge": base64.RawURLEncoding.EncodeToString(p.Challenge), "origin": p.Origin}
	if p.CrossOrig {
		m["crossOrigin"] = true
	}
	b, _ := json.Marshal(m)
	return b
}

// Register answers a create() call.
func (a *Authenticator) Register(p Params) (clientDataJSON, attestationObject []byte) {
	h := sha256.Sum256([]byte(p.RPID))
	ad := append([]byte(nil), h[:]...)
	ad = append(ad, p.flags()|FlagAT)
	ad = binary.BigEndian.AppendUint32(ad, a.Counter)
	ad = append(ad, make([]byte, 16)...) // aaguid
	ad = binary.BigEndian.AppendUint16(ad, uint16(len(a.CredID)))
	ad = append(ad, a.CredID...)
	ad = append(ad, a.cose()...)
	f := p.Format
	if f == "" {
		f = "none"
	}
	obj := cMap(
		kv{"fmt", cText(f)},
		kv{"attStmt", cMap()},
		kv{"authData", cBytes(ad)},
	)
	return p.clientData("webauthn.create"), obj
}

// Assert answers a get() call.
func (a *Authenticator) Assert(p Params) (clientDataJSON, authenticatorData, signature []byte) {
	if !a.Static {
		a.Counter++
	}
	h := sha256.Sum256([]byte(p.RPID))
	ad := append([]byte(nil), h[:]...)
	ad = append(ad, p.flags())
	ad = binary.BigEndian.AppendUint32(ad, a.Counter)
	cd := p.clientData("webauthn.get")
	ch := sha256.Sum256(cd)
	signed := append(append([]byte(nil), ad...), ch[:]...)
	key := a.key
	if p.Key != nil {
		key = p.Key
	}
	var sig []byte
	var err error
	if a.Alg == -7 {
		d := sha256.Sum256(signed)
		sig, err = key.Sign(rand.Reader, d[:], crypto.SHA256)
	} else {
		sig, err = key.Sign(rand.Reader, signed, crypto.Hash(0))
	}
	if err != nil {
		panic(err)
	}
	if p.CorruptSignature {
		sig[len(sig)-1] ^= 1
	}
	return cd, ad, sig
}

// Signer exposes the private key, so a test can have "another device" sign.
func (a *Authenticator) Signer() crypto.Signer { return a.key }

func (a *Authenticator) cose() []byte {
	if a.Alg == -7 {
		pub := a.key.Public().(*ecdsa.PublicKey)
		x, y := pub.X.FillBytes(make([]byte, 32)), pub.Y.FillBytes(make([]byte, 32))
		return cMap(kv{1, cInt(2)}, kv{3, cInt(-7)}, kv{-1, cInt(1)}, kv{-2, cBytes(x)}, kv{-3, cBytes(y)})
	}
	pub := a.key.Public().(ed25519.PublicKey)
	return cMap(kv{1, cInt(1)}, kv{3, cInt(-8)}, kv{-1, cInt(6)}, kv{-2, cBytes(pub)})
}

// ---- a tiny CBOR writer ----------------------------------------------------

type kv struct {
	k any // string or int
	v []byte
}

func head(major byte, n uint64) []byte {
	switch {
	case n < 24:
		return []byte{major<<5 | byte(n)}
	case n < 256:
		return []byte{major<<5 | 24, byte(n)}
	case n < 65536:
		return []byte{major<<5 | 25, byte(n >> 8), byte(n)}
	}
	return binary.BigEndian.AppendUint32([]byte{major<<5 | 26}, uint32(n))
}

func cInt(n int64) []byte {
	if n >= 0 {
		return head(0, uint64(n))
	}
	return head(1, uint64(-1-n))
}
func cBytes(b []byte) []byte { return append(head(2, uint64(len(b))), b...) }
func cText(s string) []byte  { return append(head(3, uint64(len(s))), s...) }

func cMap(items ...kv) []byte {
	out := head(5, uint64(len(items)))
	enc := make([][2][]byte, 0, len(items))
	for _, it := range items {
		var k []byte
		switch x := it.k.(type) {
		case string:
			k = cText(x)
		case int:
			k = cInt(int64(x))
		}
		enc = append(enc, [2][]byte{k, it.v})
	}
	sort.SliceStable(enc, func(i, j int) bool { return string(enc[i][0]) < string(enc[j][0]) })
	for _, e := range enc {
		out = append(append(out, e[0]...), e[1]...)
	}
	return out
}
