package auth

import "golang.org/x/crypto/argon2"

// argon2IDKey lets tests build hashes with deliberately weak parameters.
func argon2IDKey(password string, salt []byte, t, m uint32, p uint8) []byte {
	return argon2.IDKey([]byte(password), salt, t, m, p, 32)
}
