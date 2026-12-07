package main

import (
	"context"
	"net/http"
	"time"
)

type auditEntry struct {
	ID     int64  `json:"id"`
	Actor  string `json:"actor"`
	Device string `json:"device"`
	Action string `json:"action"`
	At     int64  `json:"at"`
}

func (s *store) audit(ctx context.Context) ([]auditEntry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT a.id,a.actor,d.name,a.action,a.at FROM audit a
		JOIN devices d ON a.device_id=d.id ORDER BY a.id DESC LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []auditEntry{}
	for rows.Next() {
		var e auditEntry
		if err := rows.Scan(&e.ID, &e.Actor, &e.Device, &e.Action, &e.At); err != nil {
			return nil, err
		}
		result = append(result, e)
	}
	return result, rows.Err()
}

type adminUser struct {
	LoginIP    string `json:"loginIp"`
	LoggedInAt int64  `json:"loggedInAt"`
	account
	CreatedAt int64 `json:"createdAt"`
	Devices   int   `json:"devices"`
}

func (s *store) users(ctx context.Context) ([]adminUser, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT u.id,u.email,u.role,u.created_at,COUNT(d.id),COALESCE(l.source_ip,''),COALESCE(l.logged_in_at,0) FROM users u LEFT JOIN account_logins l ON l.user_id=u.id
		LEFT JOIN devices d ON d.user_id=u.id AND d.status='active'
		WHERE u.role='user' GROUP BY u.id ORDER BY u.id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []adminUser{}
	for rows.Next() {
		var u adminUser
		if err := rows.Scan(&u.ID, &u.Email, &u.Role, &u.CreatedAt, &u.Devices, &u.LoginIP, &u.LoggedInAt); err != nil {
			return nil, err
		}
		result = append(result, u)
	}
	return result, rows.Err()
}

func (a *api) dashboard(w http.ResponseWriter, r *http.Request, _ account) {
	ctx := r.Context()
	devices, err := a.store.devices(ctx, 0)
	if err != nil {
		internal(w, err)
		return
	}
	users, err := a.store.users(ctx)
	if err != nil {
		internal(w, err)
		return
	}
	audit, err := a.store.audit(ctx)
	if err != nil {
		internal(w, err)
		return
	}
	reports, err := a.store.reports(ctx)
	if err != nil {
		internal(w, err)
		return
	}
	var endpoints map[string]string
	if g, ok := a.work.gateway.(*wireGuardGateway); ok {
		lookup, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		endpoints = g.endpoints(lookup)
	}
	details := make([]adminDevice, 0, len(devices))
	for _, d := range devices {
		detail := describeDevice(d)
		detail.report = reports[d.ID]
		detail.EndpointIP = endpoints[d.PublicKey]
		details = append(details, detail)
	}
	writeJSON(w, 200, map[string]any{
		"mode": a.work.gateway.config(device{}).Mode, "devices": details, "users": users, "audit": audit,
	})
}

func (s *store) reports(ctx context.Context) (map[int64]report, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT device_id,model,os_version,app_version,source_ip,reported_at FROM device_details")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[int64]report{}
	for rows.Next() {
		var id int64
		var info report
		if err = rows.Scan(&id, &info.Model, &info.OSVersion, &info.AppVersion, &info.SourceIP, &info.ReportedAt); err != nil {
			return nil, err
		}
		result[id] = info
	}
	return result, rows.Err()
}
