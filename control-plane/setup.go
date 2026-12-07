package main

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/http"
	"time"
)

// A pending root has no usable login hash. Reissuing a code is possible only
// while setup is unfinished. Never reset a configured administrator on upgrade.
func (s *store) initRoot(ctx context.Context, code string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now()
	_, err = tx.ExecContext(ctx, "INSERT OR IGNORE INTO users(email,password,role,created_at) VALUES('root',x'','admin',?)", now.Unix())
	if err != nil {
		return err
	}
	var id int64
	err = tx.QueryRowContext(ctx, "SELECT id FROM users WHERE email='root' AND role='admin' AND length(password)=0").Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("root is already configured")
	}
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT OR REPLACE INTO initial_admin(user_id,code_hash,expires_at) VALUES(?,?,?)", id, passwordHash(code), now.Add(24*time.Hour).Unix())
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *store) completeRoot(ctx context.Context, code, password string) error {
	var id int64
	var hash []byte
	err := s.db.QueryRowContext(ctx, "SELECT user_id,code_hash FROM initial_admin WHERE expires_at>?", time.Now().Unix()).Scan(&id, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		return errConflict
	}
	if err != nil {
		return err
	}
	if !passwordMatches(code, hash) {
		return errConflict
	}
	next := passwordHash(password)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Match the original challenge again to prevent replay or concurrent replacement.
	result, err := tx.ExecContext(ctx, "DELETE FROM initial_admin WHERE user_id=? AND code_hash=? AND expires_at>?", id, hash, time.Now().Unix())
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return errConflict
	}
	result, err = tx.ExecContext(ctx, "UPDATE users SET password=? WHERE id=? AND email='root' AND role='admin' AND length(password)=0", next, id)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return errConflict
	}
	return tx.Commit()
}

func (a *api) setupRoot(w http.ResponseWriter, r *http.Request) {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	if !localHost(r.Host) || a.public(r) || !net.ParseIP(host).IsLoopback() || r.Header.Get("X-NPV-Client-IP") != "" {
		fail(w, 404, "not_found")
		return
	}
	var input struct{ Code, Password string }
	if !readJSON(w, r, &input) {
		return
	}
	if !validPassword(input.Password) || input.Password == input.Code || len(input.Code) < 6 || len(input.Code) > 128 {
		fail(w, 400, "invalid_setup_password")
		return
	}
	if !a.limit.acquire(a.clientIP(r)) {
		fail(w, 429, "rate_limited")
		return
	}
	defer a.limit.release()
	err := a.store.completeRoot(r.Context(), input.Code, input.Password)
	if errors.Is(err, errConflict) {
		fail(w, 403, "setup_unavailable")
		return
	}
	if err != nil {
		internal(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
