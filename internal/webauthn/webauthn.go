// Package webauthn verifies WebAuthn (passkey) registrations and sign-ins.
//
// It is deliberately small. It supports what the panel asks for and refuses
// the rest:
//
//   - attestation "none" only (the panel never asks who made the authenticator);
//   - public keys of type ES256 (COSE -7, P-256) and EdDSA (COSE -8, Ed25519);
//   - user verification is required by the caller's Expect, and the user
//     presence flag always is;
//   - the origin and the relying party id are given by the caller from the
//     panel's configuration, never read from the request being checked.
//
// Everything is standard library. The package has no state of its own except
// the ceremony table in ceremony.go.
package webauthn

import (
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
)

// COSE algorithm identifiers.
const (
	AlgES256 = -7
	AlgEdDSA = -8
)

// Flags of the authenticator data.
const (
	FlagUP = 0x01 // user present
	FlagUV = 0x04 // user verified
	FlagBE = 0x08 // backup eligible
	FlagBS = 0x10 // backed up
	FlagAT = 0x40 // attested credential data follows
	FlagED = 0x80 // extension data follows
)

// Verification errors. A handler answers all of them the same way; the
// distinct values exist for tests and the audit detail.
var (
	ErrMalformed   = errors.New("webauthn: malformed data")
	ErrType        = errors.New("webauthn: wrong ceremony type")
	ErrChallenge   = errors.New("webauthn: challenge mismatch")
	ErrOrigin      = errors.New("webauthn: origin mismatch")
	ErrRPID        = errors.New("webauthn: relying party id mismatch")
	ErrUserPresent = errors.New("webauthn: user presence missing")
	ErrUserVerify  = errors.New("webauthn: user verification missing")
	ErrAttestation = errors.New("webauthn: only attestation none is accepted")
	ErrAlgorithm   = errors.New("webauthn: unsupported key algorithm")
	ErrSignature   = errors.New("webauthn: bad signature")
	ErrCounter     = errors.New("webauthn: sign counter did not increase")
)

// Expect is what a ceremony must prove. All of it comes from the server.
type Expect struct {
	RPID      string
	Origin    string // exact, for example https://panel.example.com:8888
	Challenge []byte
	// RequireUV demands the user verified flag (PIN, biometric).
	RequireUV bool
}

// Credential is a registered public key.
type Credential struct {
	ID        []byte
	PublicKey []byte // PKIX DER
	Alg       int
	SignCount uint32
	// BackupEligible is true for a synced passkey (it may exist on several devices).
	BackupEligible bool
}

type clientData struct {
	Type        string `json:"type"`
	Challenge   string `json:"challenge"`
	Origin      string `json:"origin"`
	CrossOrigin bool   `json:"crossOrigin"`
	TopOrigin   string `json:"topOrigin"`
}

func parseClientData(raw []byte) (*clientData, error) {
	if len(raw) == 0 || len(raw) > 4096 {
		return nil, ErrMalformed
	}
	var c clientData
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, ErrMalformed
	}
	return &c, nil
}

// ChallengeOf returns the challenge inside clientDataJSON so the caller can
// find the ceremony it belongs to. It proves nothing by itself.
func ChallengeOf(clientDataJSON []byte) ([]byte, error) {
	c, err := parseClientData(clientDataJSON)
	if err != nil {
		return nil, err
	}
	ch, err := base64.RawURLEncoding.DecodeString(c.Challenge)
	if err != nil || len(ch) == 0 {
		return nil, ErrMalformed
	}
	return ch, nil
}

func checkClientData(raw []byte, typ string, e Expect) error {
	c, err := parseClientData(raw)
	if err != nil {
		return err
	}
	if c.Type != typ {
		return ErrType
	}
	ch, err := base64.RawURLEncoding.DecodeString(c.Challenge)
	if err != nil || len(e.Challenge) == 0 || subtle.ConstantTimeCompare(ch, e.Challenge) != 1 {
		return ErrChallenge
	}
	// The origin string is compared as a whole; a prefix, another port or a
	// look-alike host never matches. A frame on another site is refused too.
	if e.Origin == "" || c.Origin != e.Origin || c.CrossOrigin || c.TopOrigin != "" {
		return ErrOrigin
	}
	return nil
}

// authData is the fixed part of the authenticator data.
type authData struct {
	rpIDHash [32]byte
	flags    byte
	counter  uint32
	rest     []byte
}

func parseAuthData(b []byte) (*authData, error) {
	if len(b) < 37 {
		return nil, ErrMalformed
	}
	a := &authData{flags: b[32], counter: binary.BigEndian.Uint32(b[33:37]), rest: b[37:]}
	copy(a.rpIDHash[:], b[:32])
	return a, nil
}

func (a *authData) check(e Expect) error {
	want := sha256.Sum256([]byte(e.RPID))
	if e.RPID == "" || subtle.ConstantTimeCompare(a.rpIDHash[:], want[:]) != 1 {
		return ErrRPID
	}
	if a.flags&FlagUP == 0 {
		return ErrUserPresent
	}
	if e.RequireUV && a.flags&FlagUV == 0 {
		return ErrUserVerify
	}
	// A credential that claims to be backed up must also be eligible for it.
	if a.flags&FlagBS != 0 && a.flags&FlagBE == 0 {
		return ErrMalformed
	}
	return nil
}

// ParseAttestation verifies a registration response and returns the new
// credential. Credential id uniqueness is the caller's job (a database
// constraint), as is the number of credentials per user.
func ParseAttestation(clientDataJSON, attestationObject []byte, e Expect) (*Credential, error) {
	if err := checkClientData(clientDataJSON, "webauthn.create", e); err != nil {
		return nil, err
	}
	v, rest, err := cborDecode(attestationObject)
	if err != nil || len(rest) != 0 {
		return nil, ErrMalformed
	}
	obj, ok := v.(map[any]any)
	if !ok {
		return nil, ErrMalformed
	}
	if f, _ := obj["fmt"].(string); f != "none" {
		return nil, ErrAttestation
	}
	if st, ok := obj["attStmt"].(map[any]any); !ok || len(st) != 0 {
		return nil, ErrAttestation
	}
	raw, ok := obj["authData"].([]byte)
	if !ok {
		return nil, ErrMalformed
	}
	ad, err := parseAuthData(raw)
	if err != nil {
		return nil, err
	}
	if err := ad.check(e); err != nil {
		return nil, err
	}
	if ad.flags&FlagAT == 0 || len(ad.rest) < 18 {
		return nil, ErrMalformed
	}
	// aaguid (16 bytes, ignored: attestation is none), id length, id, key.
	idLen := int(binary.BigEndian.Uint16(ad.rest[16:18]))
	if idLen < 1 || idLen > 1023 || len(ad.rest) < 18+idLen {
		return nil, ErrMalformed
	}
	id := append([]byte(nil), ad.rest[18:18+idLen]...)
	keyItem, tail, err := cborDecode(ad.rest[18+idLen:])
	if err != nil {
		return nil, ErrMalformed
	}
	if len(tail) != 0 {
		// Only extension data may follow the key, and only if it is announced.
		if ad.flags&FlagED == 0 {
			return nil, ErrMalformed
		}
		if _, t2, err := cborDecode(tail); err != nil || len(t2) != 0 {
			return nil, ErrMalformed
		}
	} else if ad.flags&FlagED != 0 {
		return nil, ErrMalformed
	}
	der, alg, err := coseToPKIX(keyItem)
	if err != nil {
		return nil, err
	}
	return &Credential{ID: id, PublicKey: der, Alg: alg, SignCount: ad.counter, BackupEligible: ad.flags&FlagBE != 0}, nil
}

func coseToPKIX(v any) ([]byte, int, error) {
	m, ok := v.(map[any]any)
	if !ok {
		return nil, 0, ErrMalformed
	}
	kty, _ := m[int64(1)].(int64)
	alg, _ := m[int64(3)].(int64)
	crv, _ := m[int64(-1)].(int64)
	x, _ := m[int64(-2)].([]byte)
	switch {
	case kty == 2 && alg == AlgES256 && crv == 1:
		y, _ := m[int64(-3)].([]byte)
		if len(x) != 32 || len(y) != 32 {
			return nil, 0, ErrMalformed
		}
		pt := append(append([]byte{4}, x...), y...)
		if _, err := ecdh.P256().NewPublicKey(pt); err != nil { // the point must be on the curve
			return nil, 0, ErrMalformed
		}
		pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), pt)
		if err != nil {
			return nil, 0, ErrMalformed
		}
		der, err := x509.MarshalPKIXPublicKey(pub)
		if err != nil {
			return nil, 0, ErrMalformed
		}
		return der, AlgES256, nil
	case kty == 1 && alg == AlgEdDSA && crv == 6:
		if len(x) != ed25519.PublicKeySize {
			return nil, 0, ErrMalformed
		}
		der, err := x509.MarshalPKIXPublicKey(ed25519.PublicKey(append([]byte(nil), x...)))
		if err != nil {
			return nil, 0, ErrMalformed
		}
		return der, AlgEdDSA, nil
	}
	return nil, 0, ErrAlgorithm
}

// Assertion is what a successful sign-in proved.
type Assertion struct {
	SignCount      uint32
	BackupEligible bool
}

// VerifyAssertion checks a sign-in response against the stored public key. It
// does not look at the sign counter; the caller passes the result to
// CheckCounter together with the stored value.
func VerifyAssertion(publicKey []byte, alg int, clientDataJSON, authenticatorData, signature []byte, e Expect) (*Assertion, error) {
	if err := checkClientData(clientDataJSON, "webauthn.get", e); err != nil {
		return nil, err
	}
	ad, err := parseAuthData(authenticatorData)
	if err != nil {
		return nil, err
	}
	if err := ad.check(e); err != nil {
		return nil, err
	}
	if ad.flags&FlagAT != 0 {
		return nil, ErrMalformed
	}
	if len(ad.rest) != 0 {
		if ad.flags&FlagED == 0 {
			return nil, ErrMalformed
		}
		if _, t, err := cborDecode(ad.rest); err != nil || len(t) != 0 {
			return nil, ErrMalformed
		}
	} else if ad.flags&FlagED != 0 {
		return nil, ErrMalformed
	}
	key, err := x509.ParsePKIXPublicKey(publicKey)
	if err != nil {
		return nil, ErrMalformed
	}
	hash := sha256.Sum256(clientDataJSON)
	signed := append(append([]byte(nil), authenticatorData...), hash[:]...)
	switch k := key.(type) {
	case *ecdsa.PublicKey:
		if alg != AlgES256 || k.Curve != elliptic.P256() {
			return nil, ErrAlgorithm
		}
		d := sha256.Sum256(signed)
		if !ecdsa.VerifyASN1(k, d[:], signature) {
			return nil, ErrSignature
		}
	case ed25519.PublicKey:
		if alg != AlgEdDSA {
			return nil, ErrAlgorithm
		}
		if !ed25519.Verify(k, signed, signature) {
			return nil, ErrSignature
		}
	default:
		return nil, ErrAlgorithm
	}
	return &Assertion{SignCount: ad.counter, BackupEligible: ad.flags&FlagBE != 0}, nil
}

// CheckCounter applies the sign counter rule. An authenticator that never
// counts reports 0 every time, which is accepted. Otherwise the counter must
// grow: a value that is not higher means the credential may have been copied.
func CheckCounter(stored, got uint32) error {
	_, err := CheckCounterFor(stored, got, false)
	return err
}

// CheckCounterFor is CheckCounter with the exception for synced credentials: several synced
// authenticators misreport the counter (a stale or lower value from another device), so for a synced
// credential a counter that does not rise is accepted and reported through the first result, which
// the caller should write to the audit log. For a credential that is not synced the rule is strict.
func CheckCounterFor(stored, got uint32, synced bool) (anomaly bool, err error) {
	err = checkCounterStrict(stored, got)
	if err != nil && synced {
		return true, nil
	}
	return false, err
}

func checkCounterStrict(stored, got uint32) error {
	if stored == 0 && got == 0 {
		return nil
	}
	if got <= stored {
		return fmt.Errorf("%w (stored %d, got %d)", ErrCounter, stored, got)
	}
	return nil
}
