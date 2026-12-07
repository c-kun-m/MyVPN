package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"
)

const wireGuardInterface = "npv0"

type peer struct {
	PublicKey string `json:"publicKey"`
	Slot      int    `json:"slot"`
}

type wireGuardGateway struct {
	store  *store
	client *http.Client
	host   string
	key    string
}

func newWireGuardGateway(s *store, host, keyFile, socket string) (*wireGuardGateway, error) {
	if !validPublicHost(host) {
		return nil, errors.New("provide a DNS name or public IPv4 address with --public-host")
	}
	if keyFile == "" || socket == "" {
		return nil, errors.New("live mode requires --server-public-key-file and --gateway-socket")
	}
	raw, err := os.ReadFile(keyFile)
	if err != nil {
		return nil, err
	}
	key := strings.TrimSpace(string(raw))
	if !validPublicKey(key) {
		return nil, errors.New("server public key is invalid")
	}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}
	return &wireGuardGateway{s, &http.Client{Transport: transport, Timeout: 5 * time.Second}, host, key}, nil
}

func validPublicHost(host string) bool {
	if ip := net.ParseIP(host); ip != nil {
		return ip.To4() != nil && ip.String() == host && ip.IsGlobalUnicast() && !ip.IsPrivate()
	}
	if len(host) > 253 || !strings.Contains(host, ".") || strings.Trim(host, "0123456789.") == "" || host != strings.ToLower(host) {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
				return false
			}
		}
	}
	return true
}

func (g *wireGuardGateway) config(d device) connectionConfig {
	v4, v6 := tunnelAddresses(d.Slot)
	return connectionConfig{Mode: "wireguard", Name: "NPV", Host: g.host, Port: 51820, ServerPublicKey: g.key,
		IPv4Address: v4, IPv6Address: v6, DNS: []string{"1.1.1.1", "1.0.0.1"}}
}

func (g *wireGuardGateway) apply(ctx context.Context, d device) error {
	return g.sync(ctx, &peer{d.PublicKey, d.Slot})
}

func (g *wireGuardGateway) remove(ctx context.Context, _ device) error { return g.restore(ctx) }
func (g *wireGuardGateway) restore(ctx context.Context) error          { return g.sync(ctx, nil) }

func (g *wireGuardGateway) sync(ctx context.Context, addition *peer) error {
	peers, err := g.store.activePeers(ctx)
	if err != nil {
		return err
	}
	if addition != nil {
		peers = append(peers, *addition)
	}
	body, err := json.Marshal(peers)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "PUT", "http://npv-gateway/peers", bytes.NewReader(body))
	if err != nil {
		return err
	}
	resp, err := g.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("gateway refused peer update (%d)", resp.StatusCode)
	}
	return nil
}

type wgCommand func(context.Context, ...string) ([]byte, error)

func readPeers(ctx context.Context, command wgCommand) (map[string][]string, error) {
	raw, err := command(ctx, "show", wireGuardInterface, "allowed-ips")
	if err != nil {
		return nil, err
	}
	peers := make(map[string][]string)
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		fields := strings.FieldsFunc(line, func(r rune) bool {
			return r == ',' || r == ' ' || r == '\t' || r == '\r'
		})
		if len(fields) == 0 {
			continue
		}
		if len(fields) < 2 || !validPublicKey(fields[0]) {
			return nil, errors.New("unexpected WireGuard output")
		}
		sort.Strings(fields[1:])
		peers[fields[0]] = fields[1:]
	}
	return peers, nil
}

func desiredPeers(input []peer) (map[string][]string, error) {
	if input == nil || len(input) > 253 {
		return nil, errors.New("invalid peer list")
	}
	result := make(map[string][]string, len(input))
	slots := make(map[int]bool, len(input))
	for _, p := range input {
		if p.Slot < 2 || p.Slot > 254 || slots[p.Slot] || result[p.PublicKey] != nil || !validPublicKey(p.PublicKey) {
			return nil, errors.New("invalid or duplicate peer")
		}
		v4, v6 := tunnelAddresses(p.Slot)
		result[p.PublicKey] = []string{v4, v6}
		slots[p.Slot] = true
	}
	return result, nil
}

func reconcile(ctx context.Context, command wgCommand, wanted map[string][]string) error {
	current, err := readPeers(ctx, command)
	if err != nil {
		return err
	}
	args := []string{"set", wireGuardInterface}
	for key := range current {
		if wanted[key] == nil {
			args = append(args, "peer", key, "remove")
		}
	}
	for key, addresses := range wanted {
		if !slices.Equal(current[key], addresses) {
			args = append(args, "peer", key, "allowed-ips", strings.Join(addresses, ","))
		}
	}
	if len(args) == 2 {
		return nil
	}
	if _, err := command(ctx, args...); err != nil {
		return err
	}
	current, err = readPeers(ctx, command)
	if err != nil {
		return err
	}
	if len(current) != len(wanted) {
		return errors.New("peer count does not match")
	}
	for key, addresses := range wanted {
		if !slices.Equal(current[key], addresses) {
			return errors.New("addresses were not applied")
		}
	}
	return nil
}

// Read only endpoint addresses on demand. Do not retrieve private keys or traffic counters.
func (g *wireGuardGateway) endpoints(ctx context.Context) map[string]string {
	req, err := http.NewRequestWithContext(ctx, "GET", "http://npv-gateway/endpoints", nil)
	if err != nil {
		return nil
	}
	resp, err := g.client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	var ips map[string]string
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 65536)).Decode(&ips) != nil {
		return nil
	}
	return ips
}

func gatewayHandler(command wgCommand) http.Handler {
	queue := make(chan struct{}, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /endpoints", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		defer cancel()
		raw, err := command(ctx, "show", wireGuardInterface, "endpoints")
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		ips := map[string]string{}
		for _, line := range strings.Split(string(raw), "\n") {
			fields := strings.Fields(line)
			if len(fields) != 2 {
				continue
			}
			host, _, err := net.SplitHostPort(fields[1])
			if ip := net.ParseIP(host); err == nil && ip != nil {
				ips[fields[0]] = ip.String()
			}
		}
		writeJSON(w, 200, ips)
	})
	mux.HandleFunc("PUT /peers", func(w http.ResponseWriter, r *http.Request) {
		var input []peer
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		wanted, err := desiredPeers(input)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		select {
		case queue <- struct{}{}:
			defer func() { <-queue }()
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
		defer cancel()
		if err := reconcile(ctx, command, wanted); err != nil {
			log.Printf("WireGuard peer update failed: %v", err)
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}

func serveGateway(socket string) error {
	if runtime.GOOS != "linux" || socket == "" {
		return errors.New("gateway requires Linux and --gateway-socket")
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	defer listener.Close()
	if err = os.Chmod(socket, 0o660); err != nil {
		return err
	}
	command := func(ctx context.Context, args ...string) ([]byte, error) {
		return exec.CommandContext(ctx, "/usr/bin/wg", args...).Output()
	}
	server := http.Server{Handler: gatewayHandler(command), ReadHeaderTimeout: 3 * time.Second,
		ReadTimeout: 5 * time.Second, WriteTimeout: 6 * time.Second, IdleTimeout: 15 * time.Second}
	return server.Serve(listener)
}
