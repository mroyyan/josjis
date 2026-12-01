// Package accounts creates panel users. The first administrator is created
// from the command line on the server, never through the web interface, so
// there is no open sign-up page for an attacker to reach.
package accounts

import (
	"context"
	"crypto/rand"
	"fmt"
	"strconv"

	"josjis/internal/auth"
	"josjis/internal/secretbox"
	"josjis/internal/store"
	"josjis/internal/validate"
)

// TOTPContext is the secretbox context for a user's authenticator secret.
func TOTPContext(userID int64) string { return "totp:" + strconv.FormatInt(userID, 10) }

// Created is what the operator must be shown once.
type Created struct {
	ID            int64
	OTPAuthURI    string
	SecretBase32  string
	RecoveryCodes []string
}

// Create adds a user with a password and a mandatory authenticator secret.
func Create(ctx context.Context, db *store.DB, box *secretbox.Box, issuer, username, password string, role store.Role) (*Created, error) {
	if err := validate.PanelUsername(username); err != nil {
		return nil, err
	}
	if err := auth.CheckPassword(password, username); err != nil {
		return nil, err
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		return nil, err
	}
	secret, err := auth.NewTOTPSecret()
	if err != nil {
		return nil, err
	}
	plain, hashes, err := auth.NewRecoveryCodes()
	if err != nil {
		return nil, err
	}

	// The secret is bound to the user id, which is only known after insert, so
	// insert with a placeholder first inside one logical operation and then seal.
	id, err := db.CreateUser(ctx, username, hash, role, []byte{0}, hashes)
	if err != nil {
		return nil, fmt.Errorf("accounts: %w", err)
	}
	sealed, err := box.Seal(secret, TOTPContext(id))
	if err != nil {
		return nil, err
	}
	if err := db.SetTOTPSecret(ctx, id, sealed); err != nil {
		return nil, err
	}
	_, _ = db.AuditAppend(ctx, "system", "user.create", username, "", "ok", "role "+string(role))
	return &Created{ID: id, OTPAuthURI: auth.OTPAuthURI(issuer, username, secret), SecretBase32: auth.EncodeSecret(secret), RecoveryCodes: plain}, nil
}

// TempPassword returns a random one-time password that satisfies the policy.
func TempPassword() (string, error) {
	const alphabet = "abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	b := make([]byte, 20)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return string(b), nil
}

// Reset gives a user a new one-time password, a new authenticator secret and
// new recovery codes. The user must change the password at the next sign-in
// and every session is ended. The values are returned once.
func Reset(ctx context.Context, db *store.DB, box *secretbox.Box, issuer string, u *store.User) (password string, c *Created, err error) {
	password, err = TempPassword()
	if err != nil {
		return "", nil, err
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		return "", nil, err
	}
	secret, err := auth.NewTOTPSecret()
	if err != nil {
		return "", nil, err
	}
	plain, hashes, err := auth.NewRecoveryCodes()
	if err != nil {
		return "", nil, err
	}
	sealed, err := box.Seal(secret, TOTPContext(u.ID))
	if err != nil {
		return "", nil, err
	}
	if err := db.ResetCredentials(ctx, u.ID, hash, sealed, hashes); err != nil {
		return "", nil, err
	}
	return password, &Created{ID: u.ID, OTPAuthURI: auth.OTPAuthURI(issuer, u.Username, secret), SecretBase32: auth.EncodeSecret(secret), RecoveryCodes: plain}, nil
}
