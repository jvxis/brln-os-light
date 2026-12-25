package server

import (
	"context"
	"errors"
	"io"
	"log"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestStartupPostgresRestartIsNotInvalidCredentials(t *testing.T) {
	for _, code := range []string{"57P01", "57P02", "57P03"} {
		if !postgresRestartError(&pgconn.PgError{Code: code}) {
			t.Errorf("missed restart %s", code)
		}
	}
	if postgresRestartError(&pgconn.PgError{Code: "28P01"}) {
		t.Fatal("invalid password should still use normal credential recovery")
	}
}

func TestStartupFailedSchemaDoesNotLatch(t *testing.T) {
	logger := log.New(io.Discard, "", 0)
	n := NewNotifier(nil, nil, logger)
	r := NewRebalanceService(nil, nil, logger)
	for range 2 {
		n.Start()
		r.Start()
		if n.started || r.started {
			t.Errorf("failed startup reported as running: notifications=%v rebalance=%v", n.started, r.started)
		}
	}
}

func TestStartupRetriesOnceWithoutRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var task startupTask
		var calls atomic.Int32
		logger := log.New(io.Discard, "", 0)
		start := func(context.Context) error {
			if calls.Add(1) < 4 {
				return errors.New("offline")
			}
			return nil
		}
		var wg sync.WaitGroup
		for range 10 {
			wg.Go(func() { task.launch(t.Context(), logger, "test", start) })
		}
		wg.Wait()
		synctest.Wait()
		for i, d := range []time.Duration{2, 4, 8} {
			if !task.pending.Load() || calls.Load() != int32(i+1) {
				t.Fatalf("unexpected attempt %d", calls.Load())
			}
			time.Sleep(d * time.Second)
			synctest.Wait()
		}
		task.launch(t.Context(), logger, "test", start)
		time.Sleep(2 * time.Minute)
		if task.pending.Load() || calls.Load() != 4 {
			t.Fatal("recovery missing or duplicated")
		}
	})
}

func TestStartupCancelStopsRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		var task startupTask
		var calls atomic.Int32
		task.launch(ctx, log.New(io.Discard, "", 0), "test", func(context.Context) error { calls.Add(1); return errors.New("offline") })
		cancel()
		time.Sleep(time.Minute)
		synctest.Wait()
		if calls.Load() != 1 {
			t.Fatal("retried after shutdown")
		}
	})
}

// After a startup outage the HTLC manager does not exist while its consumers
// are already built. Asking for failures must be empty, never a panic.
func TestHTLCFailedProviderWithoutManagerIsEmpty(t *testing.T) {
	var manager *HtlcManager
	var provider htlcFailedProvider = manager
	if got := provider.Failed(10); len(got) != 0 {
		t.Fatalf("nil manager must report no failures: %d", len(got))
	}
	if got := (serverHTLCFailedProvider{}).Failed(10); len(got) != 0 {
		t.Fatalf("provider without server must report no failures: %d", len(got))
	}
}
