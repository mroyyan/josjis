// Package accounts creates panel users. The first administrator is created
// from the command line on the server, never through the web interface, so
// there is no open sign-up page for an attacker to reach.
package accounts

import (
	"context"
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
