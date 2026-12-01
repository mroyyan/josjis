// Package auth implements password hashing, one time passwords and recovery
// codes. It has no knowledge of HTTP or the database.
package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

// Argon2id parameters follow the OWASP minimum (19 MiB, 2 passes, 1 lane).
// They are deliberately small enough for a 256 MB server.
const (
	argonMemoryKiB = 19456
	argonTime      = 2
	argonThreads   = 1
	argonKeyLen    = 32
	argonSaltLen   = 16

	maxMemoryKiB = 1 << 18 // 256 MiB: refuse hashes asking for more
	maxTime      = 10
	maxThreads   = 8

	MinPasswordRunes = 12
	MaxPasswordBytes = 128
)

var (
	ErrWeakPassword = errors.New("password does not meet the policy")
	ErrBadHash      = errors.New("auth: malformed password hash")
)

// commonPasswords is a tiny blocklist for the worst offenders. The real
// defence is length plus rate limiting plus a second factor.
var commonPasswords = map[string]bool{
	"password1234": true, "passwordpassword": true, "123456789012": true, "1234567890123": true,
	"qwertyuiop12": true, "qwertyuiopasdf": true, "iloveyou1234": true, "administrator": true,
	"letmein12345": true, "welcome12345": true, "changeme1234": true, "correcthorsebatterystaple": true,
}

// CheckPassword enforces the password policy.
func CheckPassword(password, username string) error {
	if !utf8.ValidString(password) {
		return fmt.Errorf("%w: not valid UTF-8", ErrWeakPassword)
	}
	if len(password) > MaxPasswordBytes {
		return fmt.Errorf("%w: longer than %d bytes", ErrWeakPassword, MaxPasswordBytes)
	}
	if utf8.RuneCountInString(password) < MinPasswordRunes {
		return fmt.Errorf("%w: shorter than %d characters", ErrWeakPassword, MinPasswordRunes)
	}
	lower := strings.ToLower(password)
	if commonPasswords[lower] {
		return fmt.Errorf("%w: too common", ErrWeakPassword)
	}
	if username != "" && strings.Contains(lower, strings.ToLower(username)) {
		return fmt.Errorf("%w: must not contain the username", ErrWeakPassword)
	}
	first, _ := utf8.DecodeRuneInString(password)
	same := true
	for _, r := range password {
		if r != first {
			same = false
			break
		}
	}
	if same {
		return fmt.Errorf("%w: one repeated character", ErrWeakPassword)
	}
	return nil
}

// HashPassword returns a PHC formatted argon2id hash with a random salt.
func HashPassword(password string) (string, error) {
	if len(password) > MaxPasswordBytes {
		return "", ErrWeakPassword
	}
	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemoryKiB, argonThreads, argonKeyLen)
	return encode(argonMemoryKiB, argonTime, argonThreads, salt, key), nil
}

// VerifyPassword checks a password against an encoded hash in constant time.
// needsRehash is true when the stored parameters are weaker than current ones.
func VerifyPassword(password, encoded string) (ok bool, needsRehash bool, err error) {
	if len(password) > MaxPasswordBytes {
		// Never feed an unbounded value into the KDF.
		return false, false, nil
	}
	m, t, p, salt, want, err := decode(encoded)
	if err != nil {
		return false, false, err
	}
	got := argon2.IDKey([]byte(password), salt, t, m, p, uint32(len(want)))
	if subtle.ConstantTimeCompare(got, want) != 1 {
		return false, false, nil
	}
	return true, m < argonMemoryKiB || t < argonTime || p < argonThreads, nil
}

// DummyHash returns a valid hash used to burn the same CPU time when a login
// names a user that does not exist, so response time does not reveal accounts.
func DummyHash() string {
	h, err := HashPassword("josjis-dummy-password-for-timing")
	if err != nil {
		panic(err)
	}
	return h
}

func encode(m, t uint32, p uint8, salt, key []byte) string {
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, m, t, p, b64.EncodeToString(salt), b64.EncodeToString(key))
}

func decode(encoded string) (m, t uint32, p uint8, salt, key []byte, err error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return 0, 0, 0, nil, nil, ErrBadHash
	}
	if parts[2] != "v="+strconv.Itoa(argon2.Version) {
		return 0, 0, 0, nil, nil, ErrBadHash
	}
	params := strings.Split(parts[3], ",")
	if len(params) != 3 {
		return 0, 0, 0, nil, nil, ErrBadHash
	}
	mm, e1 := parseParam(params[0], "m=")
	tt, e2 := parseParam(params[1], "t=")
	pp, e3 := parseParam(params[2], "p=")
	if e1 != nil || e2 != nil || e3 != nil {
		return 0, 0, 0, nil, nil, ErrBadHash
	}
	if mm < 8 || mm > maxMemoryKiB || tt < 1 || tt > maxTime || pp < 1 || pp > maxThreads {
		return 0, 0, 0, nil, nil, ErrBadHash
	}
	b64 := base64.RawStdEncoding
	salt, err = b64.DecodeString(parts[4])
	if err != nil || len(salt) < 8 || len(salt) > 64 {
		return 0, 0, 0, nil, nil, ErrBadHash
	}
	key, err = b64.DecodeString(parts[5])
	if err != nil || len(key) < 16 || len(key) > 64 {
		return 0, 0, 0, nil, nil, ErrBadHash
	}
	return uint32(mm), uint32(tt), uint8(pp), salt, key, nil
}

func parseParam(s, prefix string) (uint64, error) {
	if !strings.HasPrefix(s, prefix) {
		return 0, ErrBadHash
	}
	return strconv.ParseUint(s[len(prefix):], 10, 32)
}
