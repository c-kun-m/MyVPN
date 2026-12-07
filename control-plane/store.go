package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE IF NOT EXISTS users (
	id INTEGER PRIMARY KEY, email TEXT NOT NULL UNIQUE,
	password BLOB NOT NULL, role TEXT NOT NULL CHECK (role IN ('user','admin')),
	created_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS sessions (
	token_hash BLOB PRIMARY KEY, user_id INTEGER NOT NULL REFERENCES users(id),
	expires_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS session_expiry ON sessions(expires_at);
CREATE TABLE IF NOT EXISTS devices (
	id INTEGER PRIMARY KEY, user_id INTEGER NOT NULL REFERENCES users(id),
	name TEXT NOT NULL, public_key TEXT NOT NULL UNIQUE,
	address_slot INTEGER UNIQUE CHECK (address_slot BETWEEN 2 AND 254),
	status TEXT NOT NULL CHECK (status IN ('pending','provisioning','active','apply_failed','rejected','revoking','revoke_failed','revoked')),
	created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS device_owner ON devices(user_id, id);
CREATE TABLE IF NOT EXISTS initial_admin (
 user_id INTEGER PRIMARY KEY REFERENCES users(id), code_hash BLOB NOT NULL, expires_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS admin_grants (
 user_id INTEGER PRIMARY KEY REFERENCES users(id)
);
CREATE TABLE IF NOT EXISTS account_logins (
 user_id INTEGER PRIMARY KEY REFERENCES users(id), source_ip TEXT NOT NULL, logged_in_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS device_details (
 device_id INTEGER PRIMARY KEY REFERENCES devices(id), model TEXT NOT NULL, os_version TEXT NOT NULL,
 app_version TEXT NOT NULL, source_ip TEXT NOT NULL, reported_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS audit (
	id INTEGER PRIMARY KEY, actor TEXT NOT NULL,
	device_id INTEGER NOT NULL REFERENCES devices(id),
	action TEXT NOT NULL, at INTEGER NOT NULL
);
-- Keep already active peers. Unfinished automatic enrollments need a decision.
UPDATE devices SET status='pending', address_slot=NULL, updated_at=unixepoch()
 WHERE status IN ('provisioning','apply_failed') AND NOT EXISTS
 (SELECT 1 FROM audit WHERE device_id=devices.id AND action='approve');
`

var (
	errConflict = errors.New("resource conflict")
	errCapacity = errors.New("address capacity reached")
)

type store struct{ db *sql.DB }

func openStore(path string) (*store, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(filepath.Dir(absolute), 0o700); err != nil {
		return nil, err
	}
	handle, err := os.OpenFile(absolute, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err = handle.Close(); err != nil {
		return nil, err
	}
	urlPath := filepath.ToSlash(absolute)
	if urlPath[0] != '/' {
		urlPath = "/" + urlPath
	}
	source := url.URL{Scheme: "file", Path: urlPath, RawQuery: "_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"}
	db, err := sql.Open("sqlite", source.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	return &store{db}, nil
}

type account struct {
	ID    int64  `json:"id"`
	Email string `json:"email"`
	Role  string `json:"role"`
}

func (s *store) createAccount(ctx context.Context, email string, hash []byte, role string) error {
	result, err := s.db.ExecContext(ctx, "INSERT INTO users(email,password,role,created_at) VALUES(?,?,?,?) ON CONFLICT(email) DO NOTHING", email, hash, role, time.Now().Unix())
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return errConflict
	}
	return nil
}

func (s *store) credentials(ctx context.Context, email string) (account, []byte, error) {
	var a account
	var hash []byte
	err := s.db.QueryRowContext(ctx, "SELECT id,email,role,password FROM users WHERE email=?", email).Scan(&a.ID, &a.Email, &a.Role, &hash)
	return a, hash, err
}

type device struct {
	ID        int64  `json:"id"`
	UserID    int64  `json:"-"`
	Owner     string `json:"owner,omitempty"`
	Name      string `json:"name"`
	PublicKey string `json:"-"`
	Slot      int    `json:"-"`
	Status    string `json:"status"`
	CreatedAt int64  `json:"createdAt"`
	UpdatedAt int64  `json:"updatedAt"`
}

const selectDevices = `SELECT d.id,d.user_id,u.email,d.name,d.public_key,COALESCE(d.address_slot,0),d.status,d.created_at,d.updated_at
	FROM devices d JOIN users u ON u.id=d.user_id `

type scanner interface{ Scan(...any) error }

func scanDevice(row scanner) (device, error) {
	var d device
	err := row.Scan(&d.ID, &d.UserID, &d.Owner, &d.Name, &d.PublicKey, &d.Slot, &d.Status, &d.CreatedAt, &d.UpdatedAt)
	return d, err
}

func (s *store) device(ctx context.Context, id int64) (device, error) {
	return scanDevice(s.db.QueryRowContext(ctx, selectDevices+"WHERE d.id=?", id))
}

func (s *store) devices(ctx context.Context, owner int64) ([]device, error) {
	rows, err := s.db.QueryContext(ctx, selectDevices+"WHERE (?=0 OR d.user_id=?) ORDER BY d.id DESC", owner, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []device{}
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, d)
	}
	return result, rows.Err()
}

func (s *store) registerAccountAndDevice(ctx context.Context, email string, hash []byte, name, key string, info report) (account, device, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return account{}, device{}, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, "INSERT INTO users(email,password,role,created_at) VALUES(?,?,'user',?) ON CONFLICT(email) DO NOTHING", email, hash, time.Now().Unix())
	if err != nil {
		return account{}, device{}, err
	}
	if n, err := result.RowsAffected(); err != nil {
		return account{}, device{}, err
	} else if n != 1 {
		return account{}, device{}, errConflict
	}
	id, err := result.LastInsertId()
	if err != nil {
		return account{}, device{}, err
	}
	a := account{id, email, "user"}
	d, _, err := enrollDevice(ctx, tx, a, name, key, info)
	if err != nil {
		return account{}, device{}, err
	}
	return a, d, tx.Commit()
}

func (s *store) registerDevice(ctx context.Context, owner account, name, key string, info report) (device, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return device{}, false, err
	}
	defer tx.Rollback()
	d, created, err := enrollDevice(ctx, tx, owner, name, key, info)
	if err != nil {
		return device{}, false, err
	}
	return d, created, tx.Commit()
}

func allocateSlot(ctx context.Context, tx *sql.Tx) (int, error) {
	var slot int
	err := tx.QueryRowContext(ctx, `
		WITH RECURSIVE slots(n) AS (SELECT 2 UNION ALL SELECT n+1 FROM slots WHERE n<254)
		SELECT n FROM slots WHERE NOT EXISTS (SELECT 1 FROM devices WHERE address_slot=n) ORDER BY n LIMIT 1`).Scan(&slot)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, errCapacity
	}
	return slot, err
}

func enrollDevice(ctx context.Context, tx *sql.Tx, owner account, name, key string, info report) (device, bool, error) {
	now := time.Now().Unix()
	var id, userID int64
	err := tx.QueryRowContext(ctx, "SELECT id,user_id FROM devices WHERE public_key=?", key).Scan(&id, &userID)
	created := errors.Is(err, sql.ErrNoRows)
	if created {
		var count int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM devices WHERE user_id=? AND status NOT IN ('rejected','revoked')", owner.ID).Scan(&count); err != nil {
			return device{}, false, err
		}
		if count >= 4 {
			return device{}, false, errCapacity
		}
		result, err := tx.ExecContext(ctx, "INSERT INTO devices(user_id,name,public_key,status,created_at,updated_at) VALUES(?,?,?,'pending',?,?)", owner.ID, name, key, now, now)
		if err != nil {
			return device{}, false, err
		}
		id, err = result.LastInsertId()
		if err != nil {
			return device{}, false, err
		}
		if err = auditEvent(ctx, tx, owner.Email, id, "requested"); err != nil {
			return device{}, false, err
		}
	} else if err != nil {
		return device{}, false, err
	} else if userID != owner.ID {
		return device{}, false, errConflict
	}
	// Keep the name and key that the administrator reviews stable across retries.
	_, err = tx.ExecContext(ctx, `INSERT INTO device_details(device_id,model,os_version,app_version,source_ip,reported_at)
 VALUES(?,?,?,?,?,?) ON CONFLICT(device_id) DO UPDATE SET model=excluded.model,os_version=excluded.os_version,
 app_version=excluded.app_version,source_ip=excluded.source_ip,reported_at=excluded.reported_at`, id, info.Model, info.OSVersion, info.AppVersion, info.SourceIP, now)
	if err != nil {
		return device{}, false, err
	}
	d, err := scanDevice(tx.QueryRowContext(ctx, selectDevices+"WHERE d.id=?", id))
	return d, created, err
}

func nextStatus(current, action string) string {
	switch {
	case current == "pending" && action == "approve":
		return "provisioning"
	case current == "pending" && action == "reject":
		return "rejected"
	case current == "apply_failed" && action == "retry":
		return "provisioning"
	case (current == "active" || current == "apply_failed") && action == "revoke", current == "revoke_failed" && action == "retry":
		return "revoking"
	default:
		return ""
	}
}

func (s *store) decide(ctx context.Context, actor account, id int64, action string) (device, error) {
	if actor.Role != "admin" {
		return device{}, errConflict
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return device{}, err
	}
	defer tx.Rollback()
	d, err := scanDevice(tx.QueryRowContext(ctx, selectDevices+"WHERE d.id=?", id))
	if err != nil {
		return device{}, err
	}
	status := nextStatus(d.Status, action)
	if status == "" {
		return device{}, errConflict
	}
	if action == "approve" {
		d.Slot, err = allocateSlot(ctx, tx)
		if err != nil {
			return device{}, err
		}
	}
	d.Status, d.UpdatedAt = status, time.Now().Unix()
	if _, err := tx.ExecContext(ctx, "UPDATE devices SET status=?,address_slot=NULLIF(?,0),updated_at=? WHERE id=?", status, d.Slot, d.UpdatedAt, id); err != nil {
		return device{}, err
	}
	if err := auditEvent(ctx, tx, actor.Email, id, action); err != nil {
		return device{}, err
	}
	return d, tx.Commit()
}

func (s *store) job(ctx context.Context) (device, error) {
	return scanDevice(s.db.QueryRowContext(ctx, selectDevices+"WHERE d.status IN ('provisioning','revoking') ORDER BY CASE d.status WHEN 'revoking' THEN 0 ELSE 1 END,d.id LIMIT 1"))
}

func (s *store) activePeers(ctx context.Context) ([]peer, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT public_key,address_slot FROM devices WHERE status='active' ORDER BY address_slot")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	peers := []peer{}
	for rows.Next() {
		var p peer
		if err := rows.Scan(&p.PublicKey, &p.Slot); err != nil {
			return nil, err
		}
		peers = append(peers, p)
	}
	return peers, rows.Err()
}

func (s *store) finish(ctx context.Context, d device, status string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	r, err := tx.ExecContext(ctx, "UPDATE devices SET status=?, address_slot=CASE WHEN ?='revoked' THEN NULL ELSE address_slot END,updated_at=? WHERE id=? AND status=?", status, status, time.Now().Unix(), d.ID, d.Status)
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil || n != 1 {
		return fmt.Errorf("unexpected device state for job %d: affected=%d (%v)", d.ID, n, err)
	}
	if err := auditEvent(ctx, tx, "gateway", d.ID, status); err != nil {
		return err
	}
	return tx.Commit()
}

func auditEvent(ctx context.Context, tx *sql.Tx, actor string, id int64, action string) error {
	_, err := tx.ExecContext(ctx, "INSERT INTO audit(actor,device_id,action,at) VALUES(?,?,?,?)", actor, id, action, time.Now().Unix())
	return err
}
