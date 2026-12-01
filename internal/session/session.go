// Package session issues and checks login sessions.
//
// A browser holds a random 256 bit token. The database only ever stores the
// SHA-256 of that token, so a leaked database cannot be used to log in.
package session

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"time"

	"josjis/internal/store"
)

type Kind string

const (
	// KindPending is issued after the password step, before the second factor.
	KindPending Kind = "pending"
	// KindFull is issued after the second factor succeeds.
	KindFull Kind = "full"
)

const tokenLen = 43 // 32 bytes in unpadded base64url

var ErrInvalid = errors.New("session: invalid or expired")

type Session struct {
	ID        string // hash of the token
	UserID    int64
	Kind      Kind
	CSRF      string
	CreatedAt int64
	LastSeen  int64
	ExpiresAt int64
	IP        string
	ReauthAt  int64 // unix time of the last second factor confirmation
}

type Manager struct {
	DB       *store.DB
	Idle     time.Duration // sliding idle timeout for full sessions
	Absolute time.Duration // hard limit for full sessions
	Pending  time.Duration // lifetime of the password-only step
}

func NewManager(db *store.DB) *Manager {
	return &Manager{DB: db, Idle: 30 * time.Minute, Absolute: 12 * time.Hour, Pending: 5 * time.Minute}
}

func random(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte("josjis/session/v1/" + token))
	return hex.EncodeToString(sum[:])
}

func uaHash(ua string) string {
	if len(ua) > 512 {
		ua = ua[:512]
	}
	sum := sha256.Sum256([]byte(ua))
	return hex.EncodeToString(sum[:8])
}

// Create stores a new session and returns the secret token for the cookie.
func (m *Manager) Create(ctx context.Context, userID int64, kind Kind, ip, userAgent string) (string, *Session, error) {
	token, err := random(32)
	if err != nil {
		return "", nil, err
	}
	csrf, err := random(32)
	if err != nil {
		return "", nil, err
	}
	now := m.DB.Now()
	life := m.Absolute
	if kind == KindPending {
		life = m.Pending
	}
	s := &Session{
		ID: hashToken(token), UserID: userID, Kind: kind, CSRF: csrf,
		CreatedAt: now.Unix(), LastSeen: now.Unix(), ExpiresAt: now.Add(life).Unix(), IP: ip,
	}
	err = m.DB.InsertSession(ctx, store.SessionRow{
		ID: s.ID, UserID: userID, Kind: string(kind), CSRF: csrf, CreatedAt: s.CreatedAt,
		LastSeen: s.LastSeen, ExpiresAt: s.ExpiresAt, IP: ip, UAHash: uaHash(userAgent),
	})
	if err != nil {
		return "", nil, err
	}
	return token, s, nil
}

// Lookup validates a token from a cookie. Any failure returns ErrInvalid and
// never says why. A full session is refreshed, up to its absolute limit.
func (m *Manager) Lookup(ctx context.Context, token, userAgent string) (*Session, error) {
	if len(token) != tokenLen {
		return nil, ErrInvalid
	}
	if _, err := base64.RawURLEncoding.DecodeString(token); err != nil {
		return nil, ErrInvalid
	}
	row, err := m.DB.SessionByID(ctx, hashToken(token))
	if err != nil {
		return nil, ErrInvalid
	}
	now := m.DB.Now().Unix()
	if now >= row.ExpiresAt {
		_ = m.DB.DeleteSession(ctx, row.ID)
		return nil, ErrInvalid
	}
	if Kind(row.Kind) == KindFull && now-row.LastSeen >= int64(m.Idle.Seconds()) {
		_ = m.DB.DeleteSession(ctx, row.ID)
		return nil, ErrInvalid
	}
	if subtle.ConstantTimeCompare([]byte(row.UAHash), []byte(uaHash(userAgent))) != 1 {
		// A token presented by a different browser is treated as stolen.
		_ = m.DB.DeleteSession(ctx, row.ID)
		return nil, ErrInvalid
	}
	if Kind(row.Kind) == KindFull && now-row.LastSeen >= 30 {
		_ = m.DB.TouchSession(ctx, row.ID, now)
		row.LastSeen = now
	}
	return &Session{
		ID: row.ID, UserID: row.UserID, Kind: Kind(row.Kind), CSRF: row.CSRF,
		CreatedAt: row.CreatedAt, LastSeen: row.LastSeen, ExpiresAt: row.ExpiresAt, IP: row.IP,
		ReauthAt: row.ReauthAt,
	}, nil
}

func (m *Manager) Revoke(ctx context.Context, token string) error {
	if len(token) != tokenLen {
		return nil
	}
	return m.DB.DeleteSession(ctx, hashToken(token))
}

// RevokeID removes a session by its stored id.
func (m *Manager) RevokeID(ctx context.Context, id string) error {
	return m.DB.DeleteSession(ctx, id)
}

// RevokeUser removes every session of a user, for example after a password change.
func (m *Manager) RevokeUser(ctx context.Context, userID int64) error {
	return m.DB.DeleteUserSessions(ctx, userID)
}

func (m *Manager) Cleanup(ctx context.Context) (int64, error) {
	return m.DB.DeleteExpiredSessions(ctx, m.DB.Now().Unix())
}
