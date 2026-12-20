package lndclient

import (
	"context"
	"crypto/tls"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
	"lightningos-light/internal/config"
	"lightningos-light/lnrpc"
)

type configStateFixture struct {
	lnrpc.UnimplementedStateServer
	state atomic.Int32
}

func (f *configStateFixture) GetState(context.Context, *lnrpc.GetStateRequest) (*lnrpc.GetStateResponse, error) {
	return &lnrpc.GetStateResponse{State: lnrpc.WalletState(f.state.Load())}, nil
}

type configInfoFixture struct {
	lnrpc.UnimplementedLightningServer
	fail         atomic.Bool
	missingUntil atomic.Int32
	calls        atomic.Int32
}

func (f *configInfoFixture) GetInfo(context.Context, *lnrpc.GetInfoRequest) (*lnrpc.GetInfoResponse, error) {
	if f.calls.Add(1) <= f.missingUntil.Load() {
		return nil, status.Error(codes.Unknown, "unable to sync PoV of the wallet with current best block in the main chain: -5: Block not found")
	}
	if f.fail.Load() {
		return nil, status.Error(codes.Unavailable, "fixture is not ready")
	}
	return &lnrpc.GetInfoResponse{}, nil
}

func newInfoTestClient(t *testing.T) (*Client, *configStateFixture, *configInfoFixture) {
	t.Helper()
	tlsFixture := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(tlsFixture.Close)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	state := &configStateFixture{}
	info := &configInfoFixture{}
	server := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{Certificates: tlsFixture.TLS.Certificates, MinVersion: tls.VersionTLS12})))
	lnrpc.RegisterStateServer(server, state)
	lnrpc.RegisterLightningServer(server, info)
	go server.Serve(listener)
	t.Cleanup(server.Stop)
	dir := t.TempDir()
	cert, mac := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "test.macaroon")
	if err := os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsFixture.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mac, []byte("fixture-not-a-real-macaroon"), 0600); err != nil {
		t.Fatal(err)
	}
	client := New(&config.Config{LND: config.LNDConfig{GRPCHost: listener.Addr().String(), TLSCertPath: cert, AdminMacaroonPath: mac}}, nil)
	t.Cleanup(func() { client.Close() })
	return client, state, info
}

func TestRuntimeInfoTransientBlock(t *testing.T) {
	client, _, server := newInfoTestClient(t)
	server.missingUntil.Store(2)
	got, err := client.RuntimeInfo(context.Background(), true)
	if err != nil || !got.Known || got.Stale || server.calls.Load() != 3 {
		t.Fatalf("recovery: %+v err=%v calls=%d", got, err, server.calls.Load())
	}
	client.storeRuntimeInfo(&lnrpc.GetInfoResponse{BlockHeight: 42})
	server.missingUntil.Store(10)
	got, err = client.RuntimeInfo(context.Background(), true)
	if err == nil || !got.Stale || got.BlockHeight != 42 || server.calls.Load() != 6 {
		t.Fatalf("exhaustion: %+v err=%v calls=%d", got, err, server.calls.Load())
	}
	got, err = client.RuntimeInfo(context.Background(), false)
	if err != nil || !got.Stale || got.BlockHeight != 42 || server.calls.Load() != 6 {
		t.Fatalf("backoff: %+v err=%v calls=%d", got, err, server.calls.Load())
	}
}

func TestConfigReadinessBypassesHealthyCaches(t *testing.T) {
	client, state, info := newInfoTestClient(t)
	client.storeRuntimeInfo(&lnrpc.GetInfoResponse{Alias: "cached", SyncedToChain: true, SyncedToGraph: true})
	state.state.Store(int32(lnrpc.WalletState_LOCKED))
	if got, err := client.ProbeConfigState(context.Background()); err != nil || got != "locked" {
		t.Fatalf("stale cached health accepted: %q %v", got, err)
	}
	state.state.Store(int32(lnrpc.WalletState_SERVER_ACTIVE))
	info.fail.Store(true)
	if _, err := client.ProbeConfigState(context.Background()); err == nil {
		t.Fatal("active state without a successful fresh GetInfo accepted")
	}
	info.fail.Store(false)
	if got, err := client.ProbeConfigState(context.Background()); err != nil || got != "active" || info.calls.Load() != 2 {
		t.Fatalf("fresh readiness not checked: %q %v", got, err)
	}
}

type retryInfoClient struct {
	lnrpc.LightningClient
	fixture configInfoFixture
	calls   []time.Time
}

func (c *retryInfoClient) GetInfo(ctx context.Context, req *lnrpc.GetInfoRequest, _ ...grpc.CallOption) (*lnrpc.GetInfoResponse, error) {
	c.calls = append(c.calls, time.Now())
	return c.fixture.GetInfo(ctx, req)
}

func TestGetInfoRetryDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := &retryInfoClient{}
		client.fixture.missingUntil.Store(3)
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		start := time.Now()
		_, err := GetInfoWithRetry(ctx, client)
		if !errors.Is(err, context.DeadlineExceeded) || len(client.calls) != 2 || client.calls[1].Sub(start) != 500*time.Millisecond || time.Since(start) != time.Second {
			t.Fatalf("deadline: err=%v calls=%v elapsed=%s", err, client.calls, time.Since(start))
		}
	})
}

func TestGetInfoRetryDelays(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := &retryInfoClient{}
		client.fixture.missingUntil.Store(2)
		_, err := GetInfoWithRetry(context.Background(), client)
		if err != nil || len(client.calls) != 3 || client.calls[1].Sub(client.calls[0]) != 500*time.Millisecond || client.calls[2].Sub(client.calls[1]) != 1500*time.Millisecond {
			t.Fatalf("err=%v calls=%v", err, client.calls)
		}
	})
}
