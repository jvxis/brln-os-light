package server

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"lightningos-light/internal/config"
	"lightningos-light/internal/lndclient"
)

// Opt in with the PostgreSQL bin directory, never a DSN. Only operates on a
// new, password-protected temporary cluster; no real LND or Manager secrets.
func TestStartupPostgresRecovery(t *testing.T) {
	bin := os.Getenv("LOS_TEST_PG_BIN")
	if bin == "" {
		t.Skip("set LOS_TEST_PG_BIN for isolated PostgreSQL test")
	}
	if !filepath.IsAbs(bin) {
		t.Fatal("expected absolute PostgreSQL bin path")
	}
	dir := t.TempDir()
	data := filepath.Join(dir, "pg")
	password := rand.Text()
	pwFile := filepath.Join(dir, "test-password")
	if err := os.WriteFile(pwFile, []byte(password+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	init := exec.Command(filepath.Join(bin, "initdb"), "-D", data, "-U", "los_test", "--auth=scram-sha-256", "--pwfile="+pwFile, "--locale=C", "-E", "UTF8")
	if out, err := init.CombinedOutput(); err != nil {
		t.Fatalf("initdb: %v %s", err, out)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	control := func(args ...string) {
		cmd := exec.Command(filepath.Join(bin, "pg_ctl"), append([]string{"-D", data, "-w", "-t", "15"}, args...)...)
		// A Windows postmaster inherits pg_ctl's output handles. Do not
		// wait for a pipe EOF that only arrives after server shutdown.
		if err := cmd.Run(); err != nil {
			t.Fatalf("pg_ctl %s: %v", args[0], err)
		}
	}
	start := func() {
		opts := fmt.Sprintf("-h 127.0.0.1 -p %d", port)
		if runtime.GOOS != "windows" {
			opts += " -c unix_socket_directories=''"
		}
		control("start", "-l", filepath.Join(dir, "pg.log"), "-o", opts)
	}
	stop := func() { control("stop", "-m", "fast") }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	t.Setenv("NOTIFICATIONS_PG_DSN", fmt.Sprintf("postgres://los_test:%s@127.0.0.1:%d/postgres?sslmode=disable", password, port))
	logger := log.New(io.Discard, "", 0)
	cfg := &config.Config{}
	cfg.LND.GRPCHost = "127.0.0.1:1"
	s := &Server{logger: logger, lnd: lndclient.New(cfg, logger)}
	if !postgresRestartError(probeNotificationsDSN(os.Getenv("NOTIFICATIONS_PG_DSN"))) {
		t.Fatal("expected connection refused before startup")
	}
	s.initNotifications()
	pool := s.db
	if pool == nil || s.notifier == nil {
		t.Fatal("no pool for reconnect")
	}
	defer pool.Close()
	s.initRebalance()
	s.initAutofee()
	s.startup.notifications.launch(ctx, logger, "notifications", s.notifier.start)
	s.startup.rebalance.launch(ctx, logger, "rebalance", s.rebalance.start)
	s.startup.autofee.launch(ctx, logger, "autofee", s.startAutofee)
	if len(s.startupIssues()) != 3 {
		t.Fatal("expected three pending services")
	}
	if svc, _ := s.autofeeService(); svc != nil {
		t.Fatal("handler bypassed startup")
	}
	start()
	running := true
	defer func() {
		if running {
			stop()
		}
	}()
	deadline := time.Now().Add(22 * time.Second)
	for len(s.startupIssues()) > 0 {
		if time.Now().After(deadline) {
			t.Fatalf("not recovered: %v", s.startupIssues())
		}
		time.Sleep(100 * time.Millisecond)
	}
	defer close(s.notifier.stop)
	defer close(s.rebalance.stop)
	defer close(s.autofee.stop)
	if !s.notifier.started || !s.rebalance.started || !s.autofee.started {
		t.Fatal("missing workers")
	}
	if err := s.notifier.setCursor(ctx, "test_recovery", "42"); err != nil {
		t.Fatal("cursor write failed")
	}
	stop()
	running = false
	if pool.Ping(ctx) == nil {
		t.Fatal("expected database outage")
	}
	start()
	running = true
	if v, err := s.notifier.getCursor(ctx, "test_recovery"); err != nil || v != "42" {
		t.Fatal("cursor not preserved")
	}
	if _, err := s.autofee.GetConfig(ctx); err != nil {
		t.Fatal("autofee config unavailable")
	}
}
