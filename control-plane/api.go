package main

import (
	"crypto/ecdh"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
	"unicode"
)

const adminCookie = "npv_admin"

type api struct {
	store      *store
	work       worker
	limit      *authLimit
	publicHost string
}

func newAPI(s *store, w worker, publicHost string) http.Handler {
	a := &api{s, w, newAuthLimit(), publicHost}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 200, map[string]string{"status": "ok", "mode": a.work.gateway.config(device{}).Mode})
	})
	mux.HandleFunc("POST /api/v1/register", a.register)
	mux.HandleFunc("POST /api/v1/login", a.login("user"))
	mux.HandleFunc("POST /api/v1/logout", a.require("user", a.logout))
	mux.HandleFunc("GET /api/v1/devices", a.require("user", a.devices))
	mux.HandleFunc("POST /api/v1/devices", a.require("user", a.requestDevice))
	mux.HandleFunc("GET /api/v1/devices/{id}/configuration", a.require("user", a.configuration))
	mux.HandleFunc("POST /api/admin/setup", a.setupRoot)
	mux.HandleFunc("POST /api/admin/login", a.login("admin"))
	mux.HandleFunc("POST /api/admin/logout", a.require("admin", a.logout))
	mux.HandleFunc("GET /api/admin/session", a.require("admin", func(w http.ResponseWriter, _ *http.Request, who account) {
		writeJSON(w, 200, who)
	}))
	mux.HandleFunc("GET /api/admin/dashboard", a.require("admin", a.dashboard))
	mux.HandleFunc("POST /api/admin/devices/{id}/decision", a.require("admin", a.decision))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		isPublicAPI := a.public(r) && (strings.HasPrefix(r.URL.Path, "/api/v1/") || strings.HasPrefix(r.URL.Path, "/api/admin/"))
		if !localHost(r.Host) && !isPublicAPI {
			fail(w, 403, "host_denied")
			return
		}
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/admin/") &&
			(isPublicAPI || r.Header.Get("Origin") != "http://"+r.Host) && r.Header.Get("Origin") != "https://"+r.Host {
			fail(w, 403, "origin_denied")
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (a *api) public(r *http.Request) bool {
	return a.publicHost != "" && strings.EqualFold(r.Host, a.publicHost)
}

func (a *api) clientIP(r *http.Request) string {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	ip := net.ParseIP(host)
	// Only the loopback reverse proxy may supply the external address.
	if a.public(r) && ip.IsLoopback() {
		ip = net.ParseIP(r.Header.Get("X-NPV-Client-IP"))
	}
	if ip == nil {
		return ""
	}
	return ip.String()
}

type phoneInfo struct {
	Model      string `json:"model"`
	OSVersion  string `json:"osVersion"`
	AppVersion string `json:"appVersion"`
}

func (i phoneInfo) valid() bool {
	for _, v := range []string{i.Model, i.OSVersion, i.AppVersion} {
		if len(v) > 80 || strings.ContainsFunc(v, func(r rune) bool { return !unicode.IsPrint(r) }) {
			return false
		}
	}
	return true
}

type report struct {
	phoneInfo
	SourceIP   string `json:"sourceIp"`
	ReportedAt int64  `json:"reportedAt"`
}

func localHost(host string) bool {
	if value, _, err := net.SplitHostPort(host); err == nil {
		host = value
	}
	host = strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")
	ip := net.ParseIP(host)
	return strings.EqualFold(host, "localhost") || ip != nil && ip.IsLoopback()
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		log.Printf("writing response failed: %v", err)
	}
}

func fail(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"error": code})
}

func internal(w http.ResponseWriter, err error) {
	log.Printf("request failed: %v", err)
	fail(w, 500, "internal_error")
}

func readJSON(w http.ResponseWriter, r *http.Request, value any) bool {
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if media != "application/json" {
		fail(w, 415, "json_required")
		return false
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	decoder.DisallowUnknownFields()
	if decoder.Decode(value) != nil || decoder.Decode(new(any)) != io.EOF {
		fail(w, 400, "invalid_json")
		return false
	}
	return true
}

func (a *api) register(w http.ResponseWriter, r *http.Request) {
	var payload struct {
		Email, Password, Name, PublicKey string
		phoneInfo
	}
	if !readJSON(w, r, &payload) {
		return
	}
	name, ok := deviceName(payload.Name, payload.PublicKey)
	if !ok || !payload.valid() {
		fail(w, 400, "invalid_device")
		return
	}
	email, ok := a.checkCredentials(w, r, payload.Email, payload.Password, "user")
	if !ok {
		return
	}
	defer a.limit.release()
	who, d, err := a.store.registerAccountAndDevice(r.Context(), email, passwordHash(payload.Password), name, payload.PublicKey, report{phoneInfo: payload.phoneInfo, SourceIP: a.clientIP(r)})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	token, err := a.store.newSession(r.Context(), who, a.clientIP(r))
	if err != nil {
		internal(w, err)
		return
	}
	writeJSON(w, 201, map[string]any{"account": who, "token": token, "device": d, "expiresIn": int(sessionDuration.Seconds())})
}

func (a *api) readCredentials(w http.ResponseWriter, r *http.Request, role string) (string, string, bool) {
	var payload struct{ Email, Password string }
	if !readJSON(w, r, &payload) {
		return "", "", false
	}
	email, ok := a.checkCredentials(w, r, payload.Email, payload.Password, role)
	return email, payload.Password, ok
}

func (a *api) checkCredentials(w http.ResponseWriter, r *http.Request, input, password, role string) (string, bool) {
	email, ok := validEmail(input)
	if role == "admin" && strings.EqualFold(strings.TrimSpace(input), "root") {
		email, ok = "root", true
	}
	if !ok || !validPassword(password) {
		fail(w, 400, "invalid_credentials_format")
		return "", false
	}
	if !a.limit.acquire(a.clientIP(r)) {
		w.Header().Set("Retry-After", "60")
		fail(w, 429, "rate_limited")
		return "", false
	}
	return email, true
}

func setAdminCookie(w http.ResponseWriter, token string, maxAge int, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name: adminCookie, Value: token, Path: "/api/admin", MaxAge: maxAge,
		HttpOnly: true, Secure: secure, SameSite: http.SameSiteStrictMode,
	})
}

func (a *api) login(role string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		email, password, ok := a.readCredentials(w, r, role)
		if !ok {
			return
		}
		defer a.limit.release()
		who, token, err := a.store.login(r.Context(), email, password, role, a.clientIP(r))
		if errors.Is(err, sql.ErrNoRows) {
			fail(w, 401, "invalid_login")
		} else if err != nil {
			internal(w, err)
		} else if role == "admin" {
			setAdminCookie(w, token, int(sessionDuration.Seconds()), r.TLS != nil || a.public(r))
			writeJSON(w, 200, who)
		} else {
			writeJSON(w, 200, map[string]any{"account": who, "token": token, "expiresIn": int(sessionDuration.Seconds())})
		}
	}
}

func sessionToken(r *http.Request, role string) string {
	if role == "admin" {
		if cookie, err := r.Cookie(adminCookie); err == nil {
			return cookie.Value
		}
		return ""
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return ""
	}
	return token
}

type authenticated func(http.ResponseWriter, *http.Request, account)

func (a *api) require(role string, next authenticated) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		who, err := a.store.session(r.Context(), sessionToken(r, role), role)
		if errors.Is(err, sql.ErrNoRows) {
			fail(w, 401, "login_required")
		} else if err != nil {
			internal(w, err)
		} else if who.Role != role {
			fail(w, 403, "forbidden")
		} else {
			next(w, r, who)
		}
	}
}

func (a *api) logout(w http.ResponseWriter, r *http.Request, who account) {
	var payload struct{}
	if !readJSON(w, r, &payload) {
		return
	}
	if _, err := a.store.db.ExecContext(r.Context(), "DELETE FROM sessions WHERE token_hash=?", tokenDigest(sessionToken(r, who.Role), who.Role)); err != nil {
		internal(w, err)
		return
	}
	if who.Role == "admin" {
		setAdminCookie(w, "", -1, r.TLS != nil || a.public(r))
	}
	w.WriteHeader(http.StatusNoContent)
}

func validPublicKey(value string) bool {
	raw, err := base64.StdEncoding.Strict().DecodeString(value)
	if err != nil || len(raw) != 32 || base64.StdEncoding.EncodeToString(raw) != value || raw[31]&128 != 0 {
		return false
	}
	curve := ecdh.X25519()
	p, err := curve.NewPublicKey(raw)
	if err != nil {
		return false
	}
	// X25519 rejects low-order public keys during ECDH.
	probe, err := curve.NewPrivateKey(make([]byte, 32))
	if err != nil {
		return false
	}
	_, err = probe.ECDH(p)
	return err == nil
}

func deviceName(name, key string) (string, bool) {
	name = strings.TrimSpace(name)
	return name, name != "" && len(name) <= 128 && !strings.ContainsFunc(name, unicode.IsControl) && validPublicKey(key)
}

func (a *api) devices(w http.ResponseWriter, r *http.Request, who account) {
	devices, err := a.store.devices(r.Context(), who.ID)
	if err != nil {
		internal(w, err)
		return
	}
	writeJSON(w, 200, devices)
}

func (a *api) requestDevice(w http.ResponseWriter, r *http.Request, who account) {
	var payload struct {
		Name, PublicKey string
		phoneInfo
	}
	if !readJSON(w, r, &payload) {
		return
	}
	name, valid := deviceName(payload.Name, payload.PublicKey)
	if !valid || !payload.valid() {
		fail(w, 400, "invalid_device")
		return
	}
	d, created, err := a.store.registerDevice(r.Context(), who, name, payload.PublicKey, report{phoneInfo: payload.phoneInfo, SourceIP: a.clientIP(r)})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	status := 200
	if created {
		status = 201
	}
	writeJSON(w, status, d)
}

func pathID(r *http.Request) int64 {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id
}

func (a *api) configuration(w http.ResponseWriter, r *http.Request, who account) {
	d, err := a.store.device(r.Context(), pathID(r))
	if err == nil && d.UserID != who.ID {
		err = sql.ErrNoRows
	}
	if err != nil {
		writeStoreError(w, err)
	} else if d.Status != "active" || d.Slot == 0 {
		fail(w, 409, "device_not_active")
	} else {
		writeJSON(w, 200, a.work.gateway.config(d))
	}
}

func (a *api) decision(w http.ResponseWriter, r *http.Request, who account) {
	var payload struct{ Action string }
	if !readJSON(w, r, &payload) {
		return
	}
	switch payload.Action {
	case "approve", "reject", "revoke", "retry":
	default:
		fail(w, 400, "invalid_action")
		return
	}
	d, err := a.store.decide(r.Context(), who, pathID(r), payload.Action)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	a.work.notify()
	writeJSON(w, 200, describeDevice(d))
}

func writeStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		fail(w, 404, "not_found")
	case errors.Is(err, errConflict):
		fail(w, 409, "conflict")
	case errors.Is(err, errCapacity):
		fail(w, 409, "capacity_reached")
	default:
		internal(w, err)
	}
}

type adminDevice struct {
	report
	Key        string `json:"publicKey"`
	EndpointIP string `json:"endpointIp"`
	device
	Fingerprint string `json:"fingerprint"`
	IPv4        string `json:"ipv4,omitempty"`
	IPv6        string `json:"ipv6,omitempty"`
}

func describeDevice(d device) adminDevice {
	raw, _ := base64.StdEncoding.DecodeString(d.PublicKey)
	sum := sha256.Sum256(raw)
	v4, v6 := tunnelAddresses(d.Slot)
	return adminDevice{device: d, Key: d.PublicKey, Fingerprint: hex.EncodeToString(sum[:]), IPv4: v4, IPv6: v6}
}
