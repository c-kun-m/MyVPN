package main

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

const testPassword = "integration test secret"

type client struct {
	t       *testing.T
	handler http.Handler
	token   string
	cookie  *http.Cookie
}

func (c *client) request(method, path string, body any, want int) *httptest.ResponseRecorder {
	c.t.Helper()
	var content []byte
	if body != nil {
		content, _ = json.Marshal(body)
	}
	req := httptest.NewRequest(method, "http://127.0.0.1:8080"+path, bytes.NewReader(content))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://127.0.0.1:8080")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if c.cookie != nil {
		req.AddCookie(c.cookie)
	}
	response := httptest.NewRecorder()
	c.handler.ServeHTTP(response, req)
	if response.Code != want {
		c.t.Fatalf("%s %s = %d, want %d: %s", method, path, response.Code, want, response.Body.String())
	}
	return response
}

func loginUser(t *testing.T, handler http.Handler, email string) *client {
	t.Helper()
	user := &client{t: t, handler: handler}
	input := map[string]string{"email": email, "password": testPassword}
	r := user.request("POST", "/api/v1/login", input, 200)
	var login struct{ Token string }
	if err := json.Unmarshal(r.Body.Bytes(), &login); err != nil || login.Token == "" {
		t.Fatal("missing user session")
	}
	user.token = login.Token
	return user
}

func testKey(t *testing.T) string {
	t.Helper()
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(key.PublicKey().Bytes())
}

func TestApprovalAndRevocation(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "npv.sqlite")
	s, err := openStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.db.Close()
	w := worker{s, simulation{}, make(chan struct{}, 1)}
	handler := newAPI(s, w, "")
	const adminEmail = "operator@example.test"
	if err := s.createAccount(ctx, adminEmail, passwordHash(testPassword), "admin"); err != nil {
		t.Fatal(err)
	}
	admin := &client{t: t, handler: handler}
	response := admin.request("POST", "/api/admin/login", map[string]string{"email": adminEmail, "password": testPassword}, 200)
	cookies := response.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatal("admin session must use a restricted cookie")
	}
	admin.cookie = cookies[0]

	if err := s.createAccount(ctx, "other@example.test", passwordHash(testPassword), "user"); err != nil {
		t.Fatal(err)
	}
	phone := &client{t: t, handler: handler}
	key := testKey(t)
	registration := map[string]string{"email": "phone@example.test", "password": testPassword, "name": "iPhone", "publicKey": key}
	registered := phone.request("POST", "/api/v1/register", registration, 201)
	var signedUp struct {
		Token  string
		Device device
	}
	if err := json.Unmarshal(registered.Body.Bytes(), &signedUp); err != nil || signedUp.Token == "" || signedUp.Device.Status != "pending" {
		t.Fatalf("registration did not wait for approval: %s", registered.Body.String())
	}
	phone.token = signedUp.Token
	other := loginUser(t, handler, "other@example.test")
	phone.request("GET", "/api/admin/dashboard", nil, 401)
	other.cookie = &http.Cookie{Name: adminCookie, Value: other.token}
	other.request("GET", "/api/admin/dashboard", nil, 401)
	report := map[string]string{"name": "iPhone", "publicKey": key}
	phone.request("POST", "/api/v1/devices", report, 200)
	other.request("POST", "/api/v1/devices", report, 409)
	phone.request("POST", "/api/v1/devices", map[string]string{"name": "Bad", "publicKey": "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="}, 400)
	const config = "/api/v1/devices/1/configuration"
	const decision = "/api/admin/devices/1/decision"
	phone.request("GET", config, nil, 409)
	other.request("GET", config, nil, 404)
	phone.request("POST", decision, map[string]string{"action": "approve"}, 401)
	if more, err := w.process(ctx); more || err != nil {
		t.Fatal("pending device reached worker")
	}
	if d, err := s.device(ctx, 1); err != nil || d.Slot != 0 {
		t.Fatal("pending device consumed an address")
	}
	admin.request("POST", decision, map[string]string{"action": "retry"}, 409)
	admin.request("POST", decision, map[string]string{"action": "approve"}, 200)
	admin.request("POST", decision, map[string]string{"action": "approve"}, 409)
	phone.request("GET", config, nil, 409)
	if more, err := w.process(ctx); !more || err != nil {
		t.Fatalf("apply job: %v, %v", more, err)
	}
	result := phone.request("GET", config, nil, 200)
	var returned connectionConfig
	if err := json.Unmarshal(result.Body.Bytes(), &returned); err != nil {
		t.Fatal(err)
	}
	if returned.Mode != "simulated" || returned.Host != "vpn.example.invalid" ||
		returned.IPv4Address != "10.77.0.2/32" || returned.IPv6Address != "fd77::2/128" ||
		!validPublicKey(returned.ServerPublicKey) || bytes.Contains(result.Body.Bytes(), []byte("privateKey")) {
		t.Fatal("invalid or unsafe configuration")
	}
	other.request("GET", config, nil, 404)
	admin.request("POST", decision, map[string]string{"action": "revoke"}, 200)
	phone.request("GET", config, nil, 409)
	// Reopen the database before finishing to exercise the persisted revoke job.
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := openStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.db.Close()
	w.store = reopened
	if more, err := w.process(ctx); !more || err != nil {
		t.Fatalf("revoke job after reopen: %v, %v", more, err)
	}
	handler = newAPI(reopened, w, "")
	admin.handler, phone.handler = handler, handler
	phone.request("GET", config, nil, 409)
	phone.request("POST", "/api/v1/devices", report, 200)
	r := admin.request("GET", "/api/admin/dashboard", nil, 200)
	var snapshot struct {
		Devices []adminDevice
		Audit   []auditEntry
	}
	if err := json.Unmarshal(r.Body.Bytes(), &snapshot); err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Devices) != 1 || snapshot.Devices[0].Status != "revoked" || len(snapshot.Audit) != 5 || snapshot.Audit[0].Action != "revoked" {
		t.Fatalf("missing persisted audit or device status: %+v", snapshot)
	}
	second := map[string]string{"name": "other phone", "publicKey": testKey(t)}
	phone.request("POST", "/api/v1/devices", second, 201)
	admin.request("POST", "/api/admin/devices/2/decision", map[string]string{"action": "reject"}, 200)
	phone.request("POST", "/api/v1/devices", second, 200)
	admin.request("POST", "/api/admin/devices/2/decision", map[string]string{"action": "approve"}, 409)
	if more, err := w.process(ctx); more || err != nil {
		t.Fatal("rejected device reached worker")
	}
	admin.request("POST", "/api/admin/logout", map[string]string{}, 204)
	admin.request("GET", "/api/admin/dashboard", nil, 401)
}

type failingGateway struct{ simulation }

func (failingGateway) apply(context.Context, device) error { return errors.New("simulated failure") }

func TestFailedApplyCanRetry(t *testing.T) {
	ctx := context.Background()
	s, err := openStore(filepath.Join(t.TempDir(), "fail.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.db.Close()
	if err := s.createAccount(ctx, "phone@example.test", passwordHash(testPassword), "user"); err != nil {
		t.Fatal(err)
	}
	a, _, err := s.credentials(ctx, "phone@example.test")
	if err != nil {
		t.Fatal(err)
	}
	d, _, err := s.registerDevice(ctx, a, "Phone", testKey(t), report{})
	if err != nil {
		t.Fatal(err)
	}
	admin := account{Email: "admin@example.test", Role: "admin"}
	d, err = s.decide(ctx, admin, d.ID, "approve")
	if err != nil {
		t.Fatal(err)
	}
	w := worker{store: s, gateway: failingGateway{}}
	if more, err := w.process(ctx); !more || err != nil {
		t.Fatalf("apply failure processing: %v, %v", more, err)
	}
	failed, err := s.device(ctx, d.ID)
	if err != nil || failed.Status != "apply_failed" {
		t.Fatalf("expected apply_failed, got %+v %v", failed, err)
	}
	retry, err := s.decide(ctx, admin, d.ID, "retry")
	if err != nil || retry.Slot != d.Slot {
		t.Fatalf("retry must keep its reservation: %+v %v", retry, err)
	}
	w.gateway = simulation{}
	if more, err := w.process(ctx); !more || err != nil {
		t.Fatalf("retry processing: %v, %v", more, err)
	}
	active, err := s.device(ctx, d.ID)
	if err != nil || active.Status != "active" {
		t.Fatalf("retry did not activate the device: %+v %v", active, err)
	}
}

func TestLocalHostAndOriginEnforcement(t *testing.T) {
	a := newAPI(nil, worker{gateway: simulation{}}, "vpn.example.test")
	for _, test := range []struct {
		url, method, origin string
		want                int
	}{
		{"http://127.0.0.1:8080/api/health", "GET", "", 200},
		{"http://[::1]:8080/api/health", "GET", "", 200},
		{"http://public.example/api/health", "GET", "", 403},
		{"http://vpn.example.test/api/admin/session", "GET", "", 401},
		{"http://vpn.example.test/api/admin/login", "POST", "http://vpn.example.test", 403},
		{"http://localhost:5173/api/admin/login", "POST", "https://other.example", 403},
	} {
		req := httptest.NewRequest(test.method, test.url, nil)
		req.Header.Set("Origin", test.origin)
		res := httptest.NewRecorder()
		a.ServeHTTP(res, req)
		if res.Code != test.want {
			t.Errorf("%s: got %d, want %d", test.url, res.Code, test.want)
		}
	}
}

func TestAdminMetadataAndProxy(t *testing.T) {
	ctx := context.Background()
	s, err := openStore(filepath.Join(t.TempDir(), "data.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.db.Close()
	if err = s.createAccount(ctx, "admin@example.test", passwordHash(testPassword), "admin"); err != nil {
		t.Fatal(err)
	}
	h := newAPI(s, worker{store: s, gateway: simulation{}}, "vpn.example.test")
	post := func(path string, fields map[string]string, want int) *httptest.ResponseRecorder {
		body, _ := json.Marshal(fields)
		r := httptest.NewRequest("POST", "http://vpn.example.test/api/"+path, bytes.NewReader(body))
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("X-NPV-Client-IP", "2001:db8::4")
		r.Header.Set("Origin", "https://vpn.example.test")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s: got %d", path, w.Code)
		}
		return w
	}
	key := testKey(t)
	input := map[string]string{"email": "phone@example.test", "password": testPassword, "publicKey": key, "name": "test", "model": "iPhone15,4", "osVersion": "26", "appVersion": "1", "sourceIp": "1.2.3.4"}
	post("v1/register", input, 400)
	delete(input, "sourceIp")
	res := post("v1/register", input, 201)
	if bytes.Contains(res.Body.Bytes(), []byte("sourceIp")) {
		t.Fatal("leaked metadata")
	}
	post("admin/login", map[string]string{"email": input["email"], "password": testPassword}, 401)
	cookie := post("admin/login", map[string]string{"email": "admin@example.test", "password": testPassword}, 200).Result().Cookies()[0]
	if !cookie.Secure || !cookie.HttpOnly {
		t.Fatal("insecure cookie")
	}
	admin := client{t: t, handler: h, cookie: cookie}
	r := admin.request("GET", "/api/admin/dashboard", nil, 200)
	var view struct {
		Devices []adminDevice
		Users   []adminUser
	}
	if err = json.Unmarshal(r.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	d, u := view.Devices[0], view.Users[0]
	if d.Model != input["model"] || d.OSVersion != "26" || d.AppVersion != "1" || d.Key != key || d.SourceIP != "2001:db8::4" || d.ReportedAt == 0 || u.LoginIP != d.SourceIP || u.LoggedInAt == 0 {
		t.Fatal("missing administrator metadata")
	}
}
func TestMigrationPreservesApprovedOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data.sqlite")
	s, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.db.Exec(`INSERT INTO users VALUES(1,'legacy',x'00','user',0);
 INSERT INTO devices VALUES (1,1,'a','a',2,'active',0,0),(2,1,'b','b',3,'provisioning',0,0),(3,1,'c','c',4,'apply_failed',0,0);
 INSERT INTO audit(actor,device_id,action,at) VALUES('admin',3,'approve',1)`)
	if err != nil {
		t.Fatal(err)
	}
	s.db.Close()
	s, err = openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.db.Close()
	for i, status := range []string{"active", "pending", "apply_failed"} {
		d, err := s.device(context.Background(), int64(i+1))
		if err != nil || d.Status != status || d.Slot != []int{2, 0, 4}[i] {
			t.Fatal("bad migration", d, err)
		}
	}
}

func TestSeparateAdminSession(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data.sqlite")
	s, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.db.Close()
	const email = "owner@example.test"
	if err = s.createAccount(context.Background(), email, passwordHash(testPassword), "user"); err != nil {
		t.Fatal(err)
	}
	h := newAPI(s, worker{store: s, gateway: simulation{}}, "")
	phone := loginUser(t, h, email)
	if err = run([]string{"grant-admin", "--db", path, "--email", email}); err != nil {
		t.Fatal(err)
	}
	phone.cookie = &http.Cookie{Name: adminCookie, Value: phone.token}
	phone.request("GET", "/api/admin/dashboard", nil, 401)
	a := client{t: t, handler: h}
	a.cookie = a.request("POST", "/api/admin/login", map[string]string{"email": email, "password": testPassword}, 200).Result().Cookies()[0]
	a.request("GET", "/api/admin/dashboard", nil, 200)
	a.token = a.cookie.Value
	a.request("GET", "/api/v1/devices", nil, 401)
	if err = run([]string{"revoke-admin", "--db", path, "--email", email}); err != nil {
		t.Fatal(err)
	}
	a.request("GET", "/api/admin/dashboard", nil, 401)
}

func TestProxyAddressTrust(t *testing.T) {
	a := api{publicHost: "vpn.example.test"}
	for _, tc := range []struct{ host, remote, want string }{
		{"vpn.example.test", "127.0.0.1:8080", "2001:db8::4"},
		{"vpn.example.test", "192.0.2.9:8080", "192.0.2.9"},
		{"localhost", "127.0.0.1:8080", "127.0.0.1"},
	} {
		r := httptest.NewRequest("GET", "http://"+tc.host+"/api/v1/devices", nil)
		r.RemoteAddr = tc.remote
		r.Header.Set("X-NPV-Client-IP", "2001:db8::4")
		r.Header.Set("X-Forwarded-For", "192.0.2.100")
		if ip := a.clientIP(r); ip != tc.want {
			t.Errorf("got %q, want %q", ip, tc.want)
		}
	}
}
