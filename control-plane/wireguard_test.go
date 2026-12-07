package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Emulates only the wg argument and output contract, never operating on the host.
type fakeWG struct {
	peers  map[string][]string
	ignore bool
	writes int
}

func (f *fakeWG) run(_ context.Context, args ...string) ([]byte, error) {
	if slices.Equal(args, []string{"show", "npv0", "allowed-ips"}) {
		var output strings.Builder
		for key, ips := range f.peers {
			output.WriteString(key + "\t" + strings.Join(ips, " ") + "\n")
		}
		return []byte(output.String()), nil
	}
	if len(args) < 5 || args[0] != "set" || args[1] != "npv0" {
		return nil, errors.New("unexpected wg command")
	}
	f.writes++
	if f.ignore {
		return nil, nil
	}
	for remaining := args[2:]; len(remaining) > 0; {
		if len(remaining) < 3 || remaining[0] != "peer" {
			return nil, errors.New("invalid peer operation")
		}
		key, action := remaining[1], remaining[2]
		remaining = remaining[3:]
		switch {
		case action == "remove":
			delete(f.peers, key)
		case action == "allowed-ips" && len(remaining) >= 1:
			f.peers[key] = strings.Split(remaining[0], ",")
			remaining = remaining[1:]
		default:
			return nil, errors.New("invalid action")
		}
	}
	return nil, nil
}

func TestPublicHost(t *testing.T) {
	for _, host := range []string{"vpn.example.test", "203.0.113.42"} {
		if !validPublicHost(host) {
			t.Errorf("rejected %q", host)
		}
	}
	for _, host := range []string{"127.0.0.1", "10.0.0.1", "169.254.169.254", "0.0.0.0", "1.2.3.999", "::ffff:203.0.113.42", "https://vpn.example.test", "vpn.example.test:443"} {
		if validPublicHost(host) {
			t.Errorf("accepted %q", host)
		}
	}
}

func TestLiveGatewayReconcilesAndRestoresPeers(t *testing.T) {
	ctx := context.Background()
	s, err := openStore(filepath.Join(t.TempDir(), "live.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.db.Close()
	owner, enrolled, err := s.registerAccountAndDevice(ctx, "phone@example.test", passwordHash(testPassword), "iPhone", testKey(t), report{})
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeWG{peers: make(map[string][]string)}
	server := httptest.NewServer(gatewayHandler(fake.run))
	defer server.Close()
	target, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", target.Host)
		},
	}
	defer transport.CloseIdleConnections()
	remote := &wireGuardGateway{store: s, client: &http.Client{Transport: transport}, host: "vpn.example.test", key: testKey(t)}
	w := worker{store: s, gateway: remote}
	admin := account{Email: "admin@example.test", Role: "admin"}
	if _, err = s.decide(ctx, admin, enrolled.ID, "approve"); err != nil {
		t.Fatal(err)
	}
	fake.ignore = true
	if more, err := w.process(ctx); err != nil || !more {
		t.Fatalf("job failed: %v", err)
	}
	failed, err := s.device(ctx, enrolled.ID)
	if err != nil || failed.Status != "apply_failed" {
		t.Fatalf("missing WireGuard readback must fail registration: %v %v", failed, err)
	}
	if _, _, err := s.registerDevice(ctx, owner, enrolled.Name, enrolled.PublicKey, report{}); err != nil {
		t.Fatal(err)
	}
	if more, err := w.process(ctx); more || err != nil {
		t.Fatal("phone bypassed admin retry")
	}
	if _, err = s.decide(ctx, admin, enrolled.ID, "retry"); err != nil {
		t.Fatal(err)
	}
	fake.ignore = false
	if more, err := w.process(ctx); err != nil || !more {
		t.Fatalf("retry failed: %v", err)
	}
	expected := []string{"10.77.0.2/32", "fd77::2/128"}
	if !slices.Equal(fake.peers[enrolled.PublicKey], expected) {
		t.Fatal("public key and addresses not applied")
	}
	if err := remote.restore(ctx); err != nil || fake.writes != 2 {
		t.Fatalf("unchanged config should not rewrite peers: writes=%d err=%v", fake.writes, err)
	}
	clear(fake.peers)
	if err := remote.restore(ctx); err != nil || !slices.Equal(fake.peers[enrolled.PublicKey], expected) {
		t.Fatalf("failed to restore active peer: %v", err)
	}
	if _, err := s.decide(ctx, admin, enrolled.ID, "revoke"); err != nil {
		t.Fatal(err)
	}
	if more, err := w.process(ctx); err != nil || !more {
		t.Fatalf("revoke failed: %v", err)
	}
	if err := remote.restore(ctx); err != nil || len(fake.peers) != 0 {
		t.Fatalf("revoked peer returned after recovery: %v", err)
	}
}

func TestGatewayRejectsInvalidPeerList(t *testing.T) {
	key := testKey(t)
	handler := gatewayHandler(func(context.Context, ...string) ([]byte, error) {
		t.Fatal("invalid data reached the wg utility")
		return nil, nil
	})
	for _, peers := range [][]peer{
		nil, {{PublicKey: key, Slot: 1}}, {{PublicKey: key, Slot: 2}, {PublicKey: testKey(t), Slot: 2}},
		{{PublicKey: key, Slot: 2}, {PublicKey: key, Slot: 3}},
	} {
		body, err := json.Marshal(peers)
		if err != nil {
			t.Fatal(err)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest("PUT", "/peers", bytes.NewReader(body)))
		if response.Code != 400 {
			t.Errorf("invalid peers returned %d", response.Code)
		}
	}
}

func TestEndpointAddressesOnly(t *testing.T) {
	h := gatewayHandler(func(_ context.Context, args ...string) ([]byte, error) {
		if !slices.Equal(args, []string{"show", "npv0", "endpoints"}) {
			t.Fatal("unexpected query", args)
		}
		return []byte("a\t198.51.100.1:5000\nb\t[2001:db8::1]:1234\nc\t(none)\nd\thostname:2\n"), nil
	})
	r := httptest.NewRecorder()
	h.ServeHTTP(r, httptest.NewRequest("GET", "/endpoints", nil))
	var got map[string]string
	if err := json.Unmarshal(r.Body.Bytes(), &got); err != nil || len(got) != 2 || got["a"] != "198.51.100.1" || got["b"] != "2001:db8::1" {
		t.Fatal("unexpected endpoint addresses", got, err)
	}
}
