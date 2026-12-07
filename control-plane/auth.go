package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"net"
	"net/mail"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"
)

const sessionDuration = 8 * time.Hour

func validEmail(value string) (string, bool) {
	value = strings.ToLower(strings.TrimSpace(value))
	address, err := mail.ParseAddress(value)
	return value, len(value) <= 254 && err == nil && address.Address == value
}

func validPassword(value string) bool { return len(value) >= 12 && len(value) <= 128 }

func passwordHash(password string) []byte {
	salt := make([]byte, 16)
	rand.Read(salt)
	digest := argon2.IDKey([]byte(password), salt, 2, 19*1024, 1, 32)
	return append(salt, digest...)
}

func passwordMatches(password string, stored []byte) bool {
	present := len(stored) == 48
	if !present {
		// Perform the same work for an unknown account.
		stored = make([]byte, 48)
	}
	digest := argon2.IDKey([]byte(password), stored[:16], 2, 19*1024, 1, 32)
	return subtle.ConstantTimeCompare(digest, stored[16:]) == 1 && present
}

// Keep existing phone sessions valid. A phone token must never work as an
// administrator cookie, even when both logins use the same account.
func tokenDigest(value, role string) []byte {
	if role == "admin" {
		value = "admin:" + value
	}
	digest := sha256.Sum256([]byte(value))
	return digest[:]
}

func (s *store) newSession(ctx context.Context, a account, ip string) (string, error) {
	random := make([]byte, 32)
	rand.Read(random)
	token := base64.RawURLEncoding.EncodeToString(random)
	now := time.Now()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at<=?", now.Unix()); err != nil {
		return "", err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO sessions(token_hash,user_id,expires_at) VALUES(?,?,?)", tokenDigest(token, a.Role), a.ID, now.Add(sessionDuration).Unix()); err != nil {
		return "", err
	}
	if a.Role == "user" {
		if _, err = tx.ExecContext(ctx, `INSERT INTO account_logins(user_id,source_ip,logged_in_at) VALUES(?,?,?)
 ON CONFLICT(user_id) DO UPDATE SET source_ip=excluded.source_ip,logged_in_at=excluded.logged_in_at`, a.ID, ip, now.Unix()); err != nil {
			return "", err
		}
	}
	return token, tx.Commit()
}

func (s *store) session(ctx context.Context, token, role string) (account, error) {
	if len(token) != 43 {
		return account{}, sql.ErrNoRows
	}
	var a account
	err := s.db.QueryRowContext(ctx, `SELECT u.id,u.email,u.role FROM sessions s JOIN users u ON u.id=s.user_id
		WHERE s.token_hash=? AND s.expires_at>?`, tokenDigest(token, role), time.Now().Unix()).Scan(&a.ID, &a.Email, &a.Role)
	if err != nil {
		return account{}, err
	}
	return s.forRole(ctx, a, role)
}

func (s *store) forRole(ctx context.Context, a account, role string) (account, error) {
	if a.Role == role {
		return a, nil
	}
	if role != "admin" || a.Role != "user" {
		return account{}, sql.ErrNoRows
	}
	var id int64
	if err := s.db.QueryRowContext(ctx, "SELECT user_id FROM admin_grants WHERE user_id=?", a.ID).Scan(&id); err != nil {
		return account{}, err
	}
	a.Role = "admin"
	return a, nil
}

type rateWindow struct {
	count int
	until time.Time
}

type authLimit struct {
	mu        sync.Mutex
	addresses map[string]rateWindow
	workers   chan struct{}
}

func newAuthLimit() *authLimit {
	return &authLimit{addresses: make(map[string]rateWindow), workers: make(chan struct{}, 2)}
}

// Limit both request rate and concurrent memory-hard password operations.
func (l *authLimit) acquire(remote string) bool {
	select {
	case l.workers <- struct{}{}:
	default:
		return false
	}
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	for key, window := range l.addresses {
		if now.After(window.until) {
			delete(l.addresses, key)
		}
	}
	window, found := l.addresses[host]
	if window.count >= 18 || (!found && len(l.addresses) >= 1024) {
		l.release()
		return false
	}
	if !found {
		window.until = now.Add(time.Minute)
	}
	window.count++
	l.addresses[host] = window
	return true
}

func (l *authLimit) release() { <-l.workers }

func (s *store) login(ctx context.Context, email, password, role, ip string) (account, string, error) {
	a, hash, err := s.credentials(ctx, email)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return account{}, "", err
	}
	if !passwordMatches(password, hash) {
		return account{}, "", sql.ErrNoRows
	}
	a, err = s.forRole(ctx, a, role)
	if err != nil {
		return account{}, "", err
	}
	token, err := s.newSession(ctx, a, ip)
	return a, token, err
}
