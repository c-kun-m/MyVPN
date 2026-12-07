package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/term"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		log.Fatal(err)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: npv-control serve | create-admin --email you@example.com")
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	database := flags.String("db", "data/npv.sqlite", "SQLite path")
	listen := flags.String("listen", "127.0.0.1:8080", "HTTP loopback address")
	emailFlag := flags.String("email", "", "administrator email")
	publicHost := flags.String("public-host", "", "DNS name or public IPv4 address for the device API")
	keyFile := flags.String("server-public-key-file", "", "WireGuard public key file")
	socket := flags.String("gateway-socket", "", "local WireGuard gateway socket")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	switch args[0] {
	case "gateway":
		return serveGateway(*socket)
	case "grant-admin", "revoke-admin":
		email, ok := validEmail(*emailFlag)
		if !ok {
			return errors.New("provide a valid --email")
		}
		s, err := openStore(*database)
		if err != nil {
			return err
		}
		defer s.db.Close()
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		var id int64
		if err = tx.QueryRow("SELECT id FROM users WHERE role='user' AND email=?", email).Scan(&id); err != nil {
			return errors.New("existing mobile account required")
		}
		if args[0] == "grant-admin" {
			_, err = tx.Exec("INSERT OR IGNORE INTO admin_grants(user_id) VALUES(?)", id)
		} else {
			_, err = tx.Exec("DELETE FROM admin_grants WHERE user_id=?", id)
			if err == nil {
				_, err = tx.Exec("DELETE FROM sessions WHERE user_id=?", id)
			}
		}
		if err != nil {
			return err
		}
		return tx.Commit()
	case "init-root":
		fmt.Fprint(os.Stderr, "One-time local setup code (6–128 bytes): ")
		code, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return err
		}
		defer clear(code)
		if len(code) < 6 || len(code) > 128 {
			return errors.New("invalid setup code length")
		}
		s, err := openStore(*database)
		if err != nil {
			return err
		}
		defer s.db.Close()
		if err = s.initRoot(context.Background(), string(code)); err != nil {
			return err
		}
		fmt.Println("Local root setup enabled for 24 hours. Open the loopback management page with ?setup=1.")
		return nil
	case "create-admin":
		email, ok := validEmail(*emailFlag)
		if !ok {
			return errors.New("provide a valid --email")
		}
		fmt.Fprint(os.Stderr, "Administrator password (12–128 bytes): ")
		password, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return err
		}
		defer clear(password)
		if !validPassword(string(password)) {
			return errors.New("password is outside the allowed length")
		}
		s, err := openStore(*database)
		if err != nil {
			return err
		}
		defer s.db.Close()
		if err := s.createAccount(context.Background(), email, passwordHash(string(password)), "admin"); err != nil {
			return err
		}
		fmt.Println("Administrator created.")
		return nil
	case "serve":
		host, _, err := net.SplitHostPort(*listen)
		if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() {
			return errors.New("the API requires a numeric loopback --listen address")
		}
		s, err := openStore(*database)
		if err != nil {
			return err
		}
		defer s.db.Close()
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		var g gateway = simulation{}
		if *publicHost != "" || *keyFile != "" || *socket != "" {
			g, err = newWireGuardGateway(s, *publicHost, *keyFile, *socket)
			if err != nil {
				return err
			}
		}
		w := worker{s, g, make(chan struct{}, 1)}
		done := make(chan struct{})
		go func() {
			defer close(done)
			w.run(ctx)
		}()
		server := &http.Server{
			Addr: *listen, Handler: newAPI(s, w, *publicHost), ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout: 12 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 45 * time.Second,
		}
		shutdownDone := make(chan struct{})
		go func() {
			defer close(shutdownDone)
			<-ctx.Done()
			shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			server.Shutdown(shutdown)
		}()
		log.Printf("NPV %s API listening on http://%s", g.config(device{}).Mode, *listen)
		err = server.ListenAndServe()
		stop()
		<-shutdownDone
		<-done
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	default:
		return errors.New("unknown command: use serve, gateway, init-root, create-admin, grant-admin or revoke-admin")
	}
}
