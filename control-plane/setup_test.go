package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalRootSetup(t *testing.T) {
	s, err := openStore(filepath.Join(t.TempDir(), "test.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.db.Close()
	ctx := context.Background()
	if err = s.initRoot(ctx, "temporary-code"); err != nil {
		t.Fatal(err)
	}
	h := newAPI(s, worker{store: s, gateway: simulation{}}, "vpn.example.test")
	check := func(host, remote, origin, code, password string, want int) {
		t.Helper()
		r := httptest.NewRequest("POST", "http://"+host+"/api/admin/setup", strings.NewReader(`{"code":"`+code+`","password":"`+password+`"}`))
		r.RemoteAddr = remote
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("setup got %d want %d", w.Code, want)
		}
	}
	const host = "127.0.0.1:15173"
	const local = "127.0.0.1:1234"
	const origin = "http://" + host
	const code = "temporary-code"
	a := client{t: t, handler: h}
	login := map[string]string{"email": "root", "password": code}
	a.request("POST", "/api/admin/login", login, 401)
	check("vpn.example.test", local, "https://vpn.example.test", code, testPassword, 404)
	check(host, "192.0.2.1:12", origin, code, testPassword, 404)
	check(host, local, "https://other.example", code, testPassword, 403)
	check(host, local, origin, code, "short", 400)
	check(host, local, origin, code, code, 400)
	check(host, local, origin, "wrong-code", testPassword, 403)
	if _, err = s.db.Exec("UPDATE initial_admin SET expires_at=0"); err != nil {
		t.Fatal(err)
	}
	check(host, local, origin, code, testPassword, 403)
	if err = s.initRoot(ctx, "654321"); err != nil {
		t.Fatal(err)
	}
	check(host, local, origin, code, testPassword, 403)
	check(host, local, origin, "654321", testPassword, 204)
	check(host, local, origin, "654321", "replacement-password", 403)
	if err = s.initRoot(ctx, code); err == nil {
		t.Fatal("reinitialized configured root")
	}
	login["password"] = testPassword
	a.cookie = a.request("POST", "/api/admin/login", login, 200).Result().Cookies()[0]
	a.request("GET", "/api/admin/dashboard", nil, http.StatusOK)
	a.request("POST", "/api/v1/login", login, 400)
}
