package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"time"
)

type connectionConfig struct {
	Mode            string   `json:"mode"`
	Name            string   `json:"name"`
	Host            string   `json:"host"`
	Port            int      `json:"port"`
	ServerPublicKey string   `json:"serverPublicKey"`
	IPv4Address     string   `json:"ipv4Address"`
	IPv6Address     string   `json:"ipv6Address"`
	DNS             []string `json:"dns"`
}

func tunnelAddresses(slot int) (string, string) {
	if slot == 0 {
		return "", ""
	}
	return fmt.Sprintf("10.77.0.%d/32", slot), fmt.Sprintf("fd77::%x/128", slot)
}

type gateway interface {
	apply(context.Context, device) error
	remove(context.Context, device) error
	config(device) connectionConfig
}

// The simulated gateway has no network side effects. Its config uses a reserved
// domain and is tagged so clients can keep it out of the real tunnel provider.
type simulation struct{}

func (simulation) apply(context.Context, device) error  { return nil }
func (simulation) remove(context.Context, device) error { return nil }

func (simulation) config(d device) connectionConfig {
	v4, v6 := tunnelAddresses(d.Slot)
	return connectionConfig{
		Mode: "simulated", Name: "NPV 本机演示", Host: "vpn.example.invalid", Port: 51820,
		ServerPublicKey: "hSDwCYkwp1R0i33ctD73Wg2/Og0mOBr066SpjqqbTmo=",
		IPv4Address:     v4, IPv6Address: v6, DNS: []string{"10.77.0.1"},
	}
}

type worker struct {
	store   *store
	gateway gateway
	wake    chan struct{}
}

func (w worker) notify() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w worker) process(ctx context.Context) (bool, error) {
	d, err := w.store.job(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	operation, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	status := "active"
	if d.Status == "revoking" {
		status = "revoked"
		if w.gateway.remove(operation, d) != nil {
			status = "revoke_failed"
		}
	} else if w.gateway.apply(operation, d) != nil {
		status = "apply_failed"
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	return true, w.store.finish(ctx, d, status)
}

func (w worker) run(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var lastRestore time.Time
	for ctx.Err() == nil {
		more, err := w.process(ctx)
		if err != nil && ctx.Err() == nil {
			log.Printf("gateway work failed: %v", err)
		}
		if more && err == nil {
			continue
		}
		if g, ok := w.gateway.(*wireGuardGateway); ok && !more && err == nil && (lastRestore.IsZero() || time.Since(lastRestore) >= 10*time.Second) {
			operation, cancel := context.WithTimeout(ctx, 5*time.Second)
			if err := g.restore(operation); err != nil && ctx.Err() == nil {
				log.Printf("WireGuard peer recovery failed: %v", err)
			}
			cancel()
			lastRestore = time.Now()
		}
		select {
		case <-w.wake:
		case <-ticker.C:
		case <-ctx.Done():
		}
	}
}
