package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // RFC 6238 authenticator apps use HMAC-SHA1.
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const (
	totpDigits = 6
	totpPeriod = 30
	// SecretSize is 160 bits, as recommended by RFC 4226.
	SecretSize = 20
)

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewTOTPSecret returns a new random shared secret.
func NewTOTPSecret() ([]byte, error) {
	s := make([]byte, SecretSize)
	if _, err := rand.Read(s); err != nil {
		return nil, err
	}
	return s, nil
}

// EncodeSecret renders a secret as base32 for authenticator apps.
func EncodeSecret(secret []byte) string { return b32.EncodeToString(secret) }

// OTPAuthURI builds the provisioning URI that is shown as a QR code.
func OTPAuthURI(issuer, account string, secret []byte) string {
	v := url.Values{}
	v.Set("secret", EncodeSecret(secret))
	v.Set("issuer", issuer)
	v.Set("algorithm", "SHA1")
	v.Set("digits", fmt.Sprint(totpDigits))
	v.Set("period", fmt.Sprint(totpPeriod))
	return "otpauth://totp/" + url.PathEscape(issuer) + ":" + url.PathEscape(account) + "?" + v.Encode()
}

func hotp(secret []byte, counter uint64) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], counter)
	mac := hmac.New(sha1.New, secret)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	bin := (uint32(sum[off])&0x7f)<<24 | uint32(sum[off+1])<<16 | uint32(sum[off+2])<<8 | uint32(sum[off+3])
	return fmt.Sprintf("%0*d", totpDigits, bin%1000000)
}

// TOTPCode returns the code for a moment in time.
func TOTPCode(secret []byte, at time.Time) string {
	return hotp(secret, uint64(at.Unix()/totpPeriod))
}

// VerifyTOTP checks a user supplied code. It accepts the current step and one
// step either side to tolerate clock drift. lastUsedStep is the step of the
// last accepted code for this user: a code at or before it is refused, which
// stops an observed code from being replayed. On success the matching step is
// returned and must be stored by the caller.
func VerifyTOTP(secret []byte, code string, now time.Time, lastUsedStep int64) (step int64, ok bool) {
	code = strings.ReplaceAll(code, " ", "")
	if len(code) != totpDigits {
		return 0, false
	}
	for _, r := range code {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	cur := now.Unix() / totpPeriod
	matched := int64(-1)
	// Always evaluate all three candidates so timing does not depend on which one matched.
	for _, d := range []int64{-1, 0, 1} {
		s := cur + d
		if s < 0 {
			continue
		}
		want := hotp(secret, uint64(s))
		if subtle.ConstantTimeCompare([]byte(want), []byte(code)) == 1 {
			matched = s
		}
	}
	if matched < 0 || matched <= lastUsedStep {
		return 0, false
	}
	return matched, true
}

// Recovery codes -----------------------------------------------------------

const recoveryCodeCount = 10

// NewRecoveryCodes returns plaintext codes (shown once) and their hashes
// (stored). Codes carry 80 bits of entropy, formatted XXXX-XXXX-XXXX-XXXX.
func NewRecoveryCodes() (plain []string, hashes []string, err error) {
	for i := 0; i < recoveryCodeCount; i++ {
		raw := make([]byte, 10)
		if _, err := rand.Read(raw); err != nil {
			return nil, nil, err
		}
		s := b32.EncodeToString(raw) // 16 characters
		code := s[0:4] + "-" + s[4:8] + "-" + s[8:12] + "-" + s[12:16]
		plain = append(plain, code)
		hashes = append(hashes, HashRecoveryCode(code))
	}
	return plain, hashes, nil
}

// HashRecoveryCode normalises and hashes a recovery code.
func HashRecoveryCode(code string) string {
	n := strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(code))
	sum := sha256.Sum256([]byte("josjis/recovery/v1/" + n))
	return hex.EncodeToString(sum[:])
}
