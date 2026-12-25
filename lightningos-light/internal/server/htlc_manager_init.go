package server

import (
  "context"
  "fmt"
  "time"

  "github.com/jackc/pgx/v5/pgxpool"
)

const htlcManagerInitRetryCooldown = 10 * time.Second

func (s *Server) initHTLCManager() {
  s.htlcManagerMu.Lock()
  defer s.htlcManagerMu.Unlock()

  if s.htlcManager != nil && s.htlcManagerErr == "" {
    return
  }
  if !s.htlcManagerInitAt.IsZero() && time.Since(s.htlcManagerInitAt) < htlcManagerInitRetryCooldown {
    return
  }
  s.htlcManagerInitAt = time.Now()

  dsn, err := ResolveNotificationsDSN(s.logger)
  if err != nil {
    s.htlcManagerErr = fmt.Sprintf("htlc manager unavailable: %v", err)
    s.logger.Printf("%s", s.htlcManagerErr)
    return
  }

  pool := s.db
  if pool == nil {
    ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
    defer cancel()
    pool, err = pgxpool.New(ctx, dsn)
    if err != nil {
      s.htlcManagerErr = fmt.Sprintf("htlc manager unavailable: failed to connect to postgres: %v", err)
      s.logger.Printf("%s", s.htlcManagerErr)
      return
    }
    s.db = pool
  }

  svc := NewHtlcManager(pool, s.lnd, s.logger)
  ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
  defer cancel()
	if err := svc.EnsureSchema(ctx); err != nil {
		s.htlcManagerErr = fmt.Sprintf("htlc manager unavailable: failed to init schema: %v", err)
		s.logger.Printf("%s", s.htlcManagerErr)
		return
	}
	if s.rebalance != nil {
		svc.SetUnmetDemandSink(s.rebalance.NoteUnmetDemand)
	}
	svc.Start()

	s.htlcManager = svc
	s.htlcManagerErr = ""
}

func (s *Server) htlcManagerService() (*HtlcManager, string) {
  s.initHTLCManager()
  return s.htlcManager, s.htlcManagerErr
}

// serverHTLCFailedProvider resolves the HTLC manager when it is asked, not
// when its consumer is built. The manager needs PostgreSQL to start, so after
// a startup outage it does not exist yet while AutoFee and the channel
// ranking are already constructed: a pointer captured then stays nil for the
// life of the process, and AutoFee panicked on its first run after recovery.
type serverHTLCFailedProvider struct{ s *Server }

func (p serverHTLCFailedProvider) Failed(limit int) []htlcManagerFailedEntry {
	if p.s == nil {
		return nil
	}
	svc, _ := p.s.htlcManagerService()
	return svc.Failed(limit)
}
