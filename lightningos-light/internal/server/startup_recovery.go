package server

import (
	"context"
	"log"
	"sync"
	"sync/atomic"
	"time"
)

type automationStartup struct {
	notifications, rebalance, autofee startupTask
}

type startupTask struct {
	once    sync.Once
	pending atomic.Bool
}

// Keep the normal startup order on a healthy database. Only failed tasks
// move to a background retry loop. Never run a second copy after success.
func (t *startupTask) launch(ctx context.Context, logger *log.Logger, name string, start func(context.Context) error) {
	t.once.Do(func() {
		t.pending.Store(true)
		if ctx.Err() != nil {
			return
		}
		err := start(ctx)
		if err == nil {
			t.pending.Store(false)
			return
		}
		go func() {
			for delay := 2 * time.Second; ; delay = min(2*delay, time.Minute) {
				// Never print a raw connection error: it can contain a DSN.
				logger.Printf("%s: startup incomplete (%T); retrying in %s", name, err, delay)
				select {
				case <-ctx.Done():
					return
				case <-time.After(delay):
				}
				if ctx.Err() != nil {
					return
				}
				err = start(ctx)
				if err == nil {
					t.pending.Store(false)
					logger.Printf("%s: background workers recovered", name)
					return
				}
			}
		}()
	})
}

func (s *Server) startupIssues() []healthIssue {
	var issues []healthIssue
	add := func(name string, unavailable bool) {
		if unavailable {
			issues = append(issues, healthIssue{Component: name, Level: "WARN", Message: "Background workers not started"})
		}
	}
	add("notifications", s.notifier == nil || s.startup.notifications.pending.Load())
	add("rebalance", s.rebalance == nil || s.startup.rebalance.pending.Load())
	add("autofee", s.autofee == nil || s.startup.autofee.pending.Load())
	return issues
}
